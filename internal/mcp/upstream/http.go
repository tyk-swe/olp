package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/mcp/messages"
)

type httpConnection struct {
	client                   *http.Client
	endpoint, token, session string
	listChanged              atomic.Bool
}

func (c *httpConnection) changed() bool { return c.listChanged.Load() }

func (c *httpConnection) replyServerRequest(ctx context.Context, protocol string, msg messages.Message) error {
	body, err := json.Marshal(serverRequestEnvelope(msg.ID, msg.Method))
	if err != nil {
		return ErrTransport
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return ErrTransport
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	c.applyHeaders(req.Header, protocol)
	resp, err := c.client.Do(req)
	if err != nil {
		return ErrTransport
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNoContent {
		return ErrTransport
	}
	return nil
}

func (c *httpConnection) applyHeaders(h http.Header, protocol string) {
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
	if c.session != "" {
		h.Set("Mcp-Session-Id", c.session)
	}
	if protocol != "" {
		h.Set("MCP-Protocol-Version", protocol)
	}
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
	defer func() { _ = resp.Body.Close() }()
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
	serverRequests := 0
	for {
		frame, err := decoder.Next()
		if err != nil || reader.N == 0 {
			return nil, ErrTransport
		}
		data := []byte(frame.Data)
		msg, code := messages.Parse(data, oif.Limits{MaxBytes: 1 << 20, MaxDepth: 64, MaxNodes: 1 << 16})
		if code != 0 {
			continue
		}
		switch msg.Kind {
		case messages.Response:
			if string(msg.ID) == strconv.Itoa(id) {
				return data, nil
			}
		case messages.Notification:
			if msg.Method == "notifications/tools/list_changed" {
				c.listChanged.Store(true)
			}
		case messages.RequestMessage:
			serverRequests++
			if serverRequests > maxServerRequestsPerExchange {
				return nil, ErrTransport
			}
			if err := c.replyServerRequest(ctx, protocol, msg); err != nil {
				return nil, ErrTransport
			}
		}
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
	if c.client != nil {
		defer c.client.CloseIdleConnections()
	}
	if c.session == "" {
		return
	}
	closeContext, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	r, err := http.NewRequestWithContext(closeContext, http.MethodDelete, c.endpoint, nil)
	if err != nil {
		return
	}
	c.applyHeaders(r.Header, protocol)
	if response, err := c.client.Do(r); err == nil {
		_ = response.Body.Close()
	}
}
