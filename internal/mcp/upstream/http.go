package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/mcp/messages"
)

const (
	deleteTeardownTimeout = 500 * time.Millisecond
	maxDrainBytes         = 64 << 10
)

type httpConnection struct {
	client                   *http.Client
	endpoint, token, session string
	shared                   bool
	teardown                 *deletePool
	closeOnce                sync.Once
	listChanged              atomic.Bool
}

type deleteTask struct {
	client   *http.Client
	endpoint string
	token    string
	session  string
	protocol string
}

type deletePool struct {
	mu         sync.Mutex
	closed     bool
	active     int
	maxWorkers int
	maxQueue   int
	buf        []deleteTask
	head       int
	count      int
	idle       chan struct{}
	baseCtx    context.Context
	cancel     context.CancelFunc
	dropped    atomic.Uint64
	log        *slog.Logger
}

func newDeletePool(maxWorkers, maxQueue int, log *slog.Logger) *deletePool {
	if maxWorkers <= 0 {
		maxWorkers = defaultDeleteWorkers
	}
	if maxQueue <= 0 {
		maxQueue = defaultDeleteQueueSize
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	return &deletePool{
		maxWorkers: maxWorkers,
		maxQueue:   maxQueue,
		baseCtx:    baseCtx,
		cancel:     cancel,
		log:        log,
	}
}

func (p *deletePool) enqueue(task deleteTask) bool {
	p.mu.Lock()
	if p.closed || p.count >= p.maxQueue {
		p.mu.Unlock()
		dropped := p.dropped.Add(1)
		if p.log != nil {
			p.log.Debug("dropping upstream MCP session DELETE; teardown queue unavailable",
				"endpoint", task.endpoint,
				"dropped", dropped,
			)
		}
		return false
	}
	if p.buf == nil {
		p.buf = make([]deleteTask, p.maxQueue)
	}
	tail := (p.head + p.count) % p.maxQueue
	p.buf[tail] = task
	p.count++
	if p.active < p.maxWorkers {
		p.active++
		go p.worker()
	}
	p.mu.Unlock()
	return true
}

func (p *deletePool) worker() {
	for {
		p.mu.Lock()
		if p.count == 0 {
			p.active--
			if p.active == 0 && p.idle != nil {
				close(p.idle)
				p.idle = nil
			}
			p.mu.Unlock()
			return
		}
		task := p.buf[p.head]
		p.buf[p.head] = deleteTask{}
		p.head = (p.head + 1) % p.maxQueue
		p.count--
		p.mu.Unlock()

		sendDelete(p.baseCtx, task)
	}
}

func (p *deletePool) drain(ctx context.Context) error {
	for {
		p.mu.Lock()
		if p.active == 0 && p.count == 0 {
			p.mu.Unlock()
			return nil
		}
		if p.idle == nil {
			p.idle = make(chan struct{})
		}
		ch := p.idle
		p.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (p *deletePool) close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()

	err := p.drain(ctx)
	if err != nil {
		p.mu.Lock()
		for p.count > 0 {
			p.buf[p.head] = deleteTask{}
			p.head = (p.head + 1) % p.maxQueue
			p.count--
		}
		p.mu.Unlock()
		p.cancel()
		_ = p.drain(context.Background())
		return err
	}
	p.cancel()
	return nil
}

func drainBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
}

func applyAuthAndSessionHeaders(h http.Header, token, session, protocol string) {
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		h.Set("Mcp-Session-Id", session)
	}
	if protocol != "" {
		h.Set("MCP-Protocol-Version", protocol)
	}
}

func sendDelete(ctx context.Context, task deleteTask) {
	if task.client == nil || task.session == "" {
		return
	}
	closeContext, cancel := context.WithTimeout(ctx, deleteTeardownTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(closeContext, http.MethodDelete, task.endpoint, nil)
	if err != nil {
		return
	}
	applyAuthAndSessionHeaders(r.Header, task.token, task.session, task.protocol)
	if response, err := task.client.Do(r); err == nil {
		drainBody(response.Body)
		_ = response.Body.Close()
	}
}

func (c *httpConnection) changed() bool { return c.listChanged.Load() }
func (c *httpConnection) observeNotification(raw []byte) {
	note, code := messages.Parse(raw, oif.Limits{MaxBytes: 1 << 20, MaxDepth: 64, MaxNodes: 1 << 16})
	if code == 0 && note.Kind == messages.Notification && note.Method == "notifications/tools/list_changed" {
		c.listChanged.Store(true)
	}
}

func (c *httpConnection) applyHeaders(h http.Header, protocol string) {
	applyAuthAndSessionHeaders(h, c.token, c.session, protocol)
}

func (c *httpConnection) exchange(ctx context.Context, protocol string, id int, method string, params json.RawMessage) (json.RawMessage, error) {
	requestID := func() json.RawMessage {
		if id == 0 {
			return nil
		}
		return json.RawMessage(strconv.Itoa(id))
	}()
	body, err := json.Marshal(messages.Request{JSONRPC: "2.0", ID: requestID, Method: method, Params: params})
	if err != nil {
		return nil, ErrTransport
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, ErrTransport
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	c.applyHeaders(req.Header, protocol)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, ErrTransport
	}
	defer func() {
		drainBody(resp.Body)
		_ = resp.Body.Close()
	}()
	if id == 0 {
		if resp.StatusCode != 202 && resp.StatusCode != 204 && resp.StatusCode != 200 {
			return nil, ErrTransport
		}
		return nil, nil
	}
	if resp.StatusCode != 200 {
		return nil, decodeNonOKError(resp, id)
	}
	if method == "initialize" {
		c.session = resp.Header.Get("Mcp-Session-Id")
		if len(c.session) > 256 || strings.ContainsAny(c.session, "\r\n\x00") {
			return nil, ErrTransport
		}
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, ErrTransport
	}
	reader := &io.LimitedReader{R: resp.Body, N: (1 << 20) + 1}
	if media == "application/json" {
		raw, err := io.ReadAll(reader)
		if err != nil || len(raw) > 1<<20 {
			return nil, ErrTransport
		}
		return raw, nil
	}
	if media != "text/event-stream" {
		return nil, ErrTransport
	}
	decoder := sse.NewDecoder(reader, sseEventLimit(method))
	for {
		frame, err := decoder.Next()
		if err != nil || reader.N == 0 {
			return nil, ErrTransport
		}
		data := []byte(frame.Data)
		if _, matched := matchingReply(data, id); matched {
			return data, nil
		}
		c.observeNotification(data)
	}
}
func decodeNonOKError(resp *http.Response, id int) error {
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return ErrTransport
	}
	reader := &io.LimitedReader{R: resp.Body, N: (1 << 20) + 1}
	raw, err := io.ReadAll(reader)
	if err != nil || len(raw) > 1<<20 {
		return ErrTransport
	}
	reply, ok := matchingReply(raw, id)
	if !ok || len(reply.Error) == 0 {
		return ErrTransport
	}
	return decodeRPCError(reply.Error)
}

func sseEventLimit(method string) int {
	switch method {
	case "tools/call", "tools/list",
		"resources/list", "resources/templates/list", "resources/read",
		"prompts/list", "prompts/get":
		return 1 << 20
	default:
		return 128 << 10
	}
}

func (c *httpConnection) close(ctx context.Context, protocol string) {
	c.closeOnce.Do(func() {
		if !c.shared && c.client != nil {
			defer c.client.CloseIdleConnections()
		}
		if c.session == "" {
			return
		}
		task := deleteTask{
			client:   c.client,
			endpoint: c.endpoint,
			token:    c.token,
			session:  c.session,
			protocol: protocol,
		}
		if c.teardown != nil {
			c.teardown.enqueue(task)
			return
		}
		sendDelete(ctx, task)
	})
}
