package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

const lineLimit = 32 << 20

var (
	errStopped = errors.New("provider host stopped")
	errReply   = errors.New("invalid provider reply")
	errRequest = errors.New("provider request failed")
)

type childHost struct {
	account   string
	expired   atomic.Bool
	process   *os.Process
	done      chan struct{}
	linesDone chan struct{}
	nextID    atomic.Uint64
	active    atomic.Pointer[request]
	lines     chan []byte
	credit    chan struct{}
}

type request struct {
	host        *childHost
	id          uint64
	ctx         context.Context
	replies     chan reply
	finished    chan struct{}
	once        sync.Once
	pending     atomic.Int64
	outstanding atomic.Int64
	stream      bool
	headed      bool
}

type reply struct {
	ID       uint64
	Event    string
	Provider string
	Account  string
	Said     string
	Status   int
	Headers  map[string]string
	Data     []byte
	Result   json.RawMessage
	Error    json.RawMessage
}

type diagnostics struct {
	out  io.Writer
	line []byte
}

func (d *diagnostics) Write(data []byte) (int, error) {
	const limit = 16 << 10
	for rest := data; len(rest) > 0; {
		part, next, more := bytes.Cut(rest, []byte{'\n'})
		d.line = append(d.line, part[:min(len(part), limit-len(d.line))]...)
		if more {
			d.flush()
		}
		rest = next
	}
	return len(data), nil
}

func (d *diagnostics) flush() {
	if len(d.line) > 0 {
		_, _ = fmt.Fprintln(d.out, protocol.RedactLog(string(d.line)))
		d.line = d.line[:0]
	}
}

func startHost(cmd *exec.Cmd, account string) (*childHost, error) {
	return launchHost(cmd, account, false)
}

func launchHost(cmd *exec.Cmd, account string, offline bool) (*childHost, error) {
	if cmd.Stdout != nil || cmd.Stdin != nil {
		return nil, errStopped
	}
	stderr, ok := cmd.Stderr.(*diagnostics)
	if !ok {
		cmd.Stderr = nil
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, err
	}
	if err := startProcess(cmd, offline); err != nil {
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	h := &childHost{
		account:   account,
		process:   cmd.Process,
		linesDone: make(chan struct{}),
		done:      make(chan struct{}),
		lines:     make(chan []byte, 2),
		credit:    make(chan struct{}, 1),
	}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		h.write(in)
	}()
	go func() {
		h.scan(out)
		_ = h.process.Kill()
		_ = cmd.Wait()
		if stderr != nil {
			stderr.flush()
		}
		close(h.linesDone)
		<-writerDone
		close(h.done)
	}()
	return h, nil
}

func (h *childHost) TakeExpiry() bool { return h.expired.Swap(false) }

func (h *childHost) Done() <-chan struct{} { return h.done }

func (h *childHost) Close() error {
	if err := h.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errStopped
	}
	<-h.done
	return nil
}

type message[T any] struct {
	ID     uint64 `json:"id,omitempty"`
	Method string `json:"method"`
	Params T      `json:"params"`
}

type commandParams struct {
	ID uint64 `json:"id"`
	N  int64  `json:"n,omitempty"`
}

func control(method string, id uint64, n int64) []byte {
	data, _ := json.Marshal(message[commandParams]{Method: method, Params: commandParams{id, n}})
	return append(data, '\n')
}

func (h *childHost) write(in io.Writer) {
	for {
		select {
		case <-h.linesDone:
			return
		case line := <-h.lines:
			if _, err := in.Write(line); err != nil {
				_ = h.process.Kill()
				return
			}
		case <-h.credit:
			r := h.active.Load()
			if r == nil {
				continue
			}
			n := r.pending.Swap(0)
			if n == 0 {
				continue
			}
			r.outstanding.Add(-n)
			if _, err := in.Write(control("credit", r.id, n)); err != nil {
				_ = h.process.Kill()
				return
			}
		}
	}
}

func (h *childHost) scan(out io.Reader) {
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 64<<10), lineLimit+1)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' || !json.Valid(line) {
			continue
		}
		var m reply
		if err := json.Unmarshal(line, &m); err != nil {
			return
		}
		if m.ID == 0 {
			if m.Event == "signIn" && m.Said == "expired" && h.account != "" && m.Provider == h.account && m.Account == h.account {
				h.expired.Store(true)
			}
			continue
		}
		if r := h.active.Load(); r != nil && m.ID == r.id && !r.accept(m) {
			return
		}
	}
}

func (r *request) accept(m reply) bool {
	if m.Event != "" && (m.Error != nil || m.Result != nil) {
		return false
	}
	switch m.Event {
	case "":
		r.finish(false)
	case "head":
		if !r.stream || r.headed || m.Status < 100 || m.Status > 599 {
			return false
		}
		r.headed = true
	case "chunk":
		if m.Headers != nil || !r.headed || len(m.Data) == 0 || len(m.Data) > maxFrame {
			return false
		}
		if r.outstanding.Add(int64(len(m.Data)+overhead)) > window {
			return false
		}
	default:
		return false
	}
	select {
	case r.replies <- m:
		return true
	default:
		return false
	}
}

func (r *request) finish(abort bool) {
	r.once.Do(func() {
		if abort {
			select {
			case r.host.lines <- control("abort", r.id, 0):
			default:
				_ = r.host.process.Kill()
			}
		}
		r.host.active.CompareAndSwap(r, nil)
		close(r.finished)
	})
}

func (r *request) watch() {
	select {
	case <-r.finished:
	case <-r.host.done:
		r.finish(false)
	case <-r.ctx.Done():
		r.finish(true)
	}
}

func begin[T any](h *childHost, ctx context.Context, method string, params T, stream bool) (*request, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-h.done:
		return nil, errStopped
	default:
	}
	id := h.nextID.Add(1)
	data, err := json.Marshal(message[T]{id, method, params})
	if err != nil || len(data) > lineLimit {
		return nil, errors.New("invalid provider request")
	}
	r := &request{
		host: h, id: id, ctx: ctx, stream: stream,
		replies:  make(chan reply, window/overhead+2),
		finished: make(chan struct{}),
	}
	if prev := h.active.Load(); prev != nil {
		prev.finish(true)
	}
	h.active.Store(r)
	select {
	case h.lines <- append(data, '\n'):
		go r.watch()
		return r, nil
	case <-ctx.Done():
		r.finish(false)
		return nil, ctx.Err()
	case <-h.done:
		r.finish(false)
		return nil, errStopped
	}
}

func (r *request) next(closed <-chan struct{}) (reply, error) {
	select {
	case <-closed:
		return reply{}, io.ErrClosedPipe
	case <-r.ctx.Done():
		return reply{}, r.ctx.Err()
	case m := <-r.replies:
		return m, m.failure()
	case <-r.host.done:
		select {
		case m := <-r.replies:
			return m, m.failure()
		default:
			return reply{}, errStopped
		}
	}
}

func (m reply) failure() error {
	if m.Error != nil {
		return errRequest
	}
	if m.Event == "" && m.Result == nil {
		return errReply
	}
	return nil
}

func (h *childHost) Call(ctx context.Context, method string, params any, result any) error {
	r, err := begin(h, ctx, method, params, false)
	if err != nil {
		return err
	}
	defer r.finish(true)
	m, err := r.next(nil)
	if err != nil {
		return err
	}
	if result != nil && json.Unmarshal(m.Result, result) != nil {
		return errReply
	}
	return nil
}

const (
	window   = 512 << 10
	overhead = 2048
	maxFrame = 64 << 10
)

type FetchRequest struct {
	Provider string            `json:"provider"`
	Account  string            `json:"account,omitempty"`
	Model    string            `json:"model"`
	NPM      string            `json:"npm"`
	URL      string            `json:"url"`
	Session  string            `json:"session,omitempty"`
	Headers  map[string]string `json:"headers"`
	Body     []byte            `json:"body,omitempty"`
}

func (h *childHost) Fetch(ctx context.Context, in FetchRequest) (*http.Response, error) {
	if h.expired.Load() {
		return nil, errRequest
	}
	params := struct {
		FetchRequest
		Method string `json:"method"`
		Window int    `json:"window"`
	}{in, http.MethodPost, window}
	r, err := begin(h, ctx, "fetch", params, true)
	if err != nil {
		return nil, err
	}
	head, err := r.next(nil)
	if err != nil {
		r.finish(true)
		return nil, err
	}
	if head.Event != "head" {
		r.finish(true)
		return nil, errReply
	}
	headers := make(http.Header, len(head.Headers))
	for key, value := range head.Headers {
		headers.Set(key, value)
	}
	headers.Del("Content-Length")
	headers.Del("Content-Encoding")
	return &http.Response{
		StatusCode:    head.Status,
		Status:        fmt.Sprintf("%d %s", head.Status, http.StatusText(head.Status)),
		Header:        headers,
		ContentLength: -1,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Body:          &body{r: r, closed: make(chan struct{})},
	}, nil
}

type body struct {
	r      *request
	closed chan struct{}
	once   sync.Once
	frame  []byte
	err    error
}

func (b *body) Close() error {
	b.once.Do(func() {
		close(b.closed)
		b.r.finish(true)
	})
	return nil
}

func (b *body) Read(p []byte) (int, error) {
	select {
	case <-b.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	if err := b.r.ctx.Err(); err != nil {
		return 0, err
	}
	if b.err != nil || len(p) == 0 {
		return 0, b.err
	}
	if len(b.frame) == 0 {
		m, err := b.r.next(b.closed)
		if err != nil {
			b.err = err
			return 0, err
		}
		if m.Event == "" {
			b.err = io.EOF
			return 0, io.EOF
		}
		if b.frame != nil {
			b.r.credit(overhead)
		}
		b.frame = m.Data
	}
	n := copy(p, b.frame)
	b.frame = b.frame[n:]
	b.r.credit(n)
	return n, nil
}

func (r *request) credit(n int) {
	r.pending.Add(int64(n))
	select {
	case r.host.credit <- struct{}{}:
	default:
	}
}
