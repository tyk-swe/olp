package host

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
)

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

func (h *Host) Fetch(ctx context.Context, in FetchRequest) (*http.Response, error) {
	if h.expired.Load() {
		return nil, errFailed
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
