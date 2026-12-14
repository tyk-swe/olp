package link

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

const subprotocol = "olp.code.runner.v1"

func protocols() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return p
}

type tunnel struct {
	net.Conn
	done     <-chan struct{}
	shutdown func()
}

func newTunnel(ctx context.Context, ws *websocket.Conn) *tunnel {
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = ws.CloseNow() })
	return &tunnel{Conn: conn, done: done, shutdown: sync.OnceFunc(func() {
		stop()
		_ = ws.CloseNow()
		_ = conn.Close()
		close(done)
	})}
}

func (c *tunnel) Close() error {
	c.shutdown()
	return nil
}

type Peer struct {
	socket *websocket.Conn
	client *http.ClientConn
	done   <-chan struct{}
}

func offersProtocol(header http.Header) bool {
	for _, value := range header.Values("Sec-WebSocket-Protocol") {
		for name := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(name) == subprotocol {
				return true
			}
		}
	}
	return false
}

func Accept(ctx context.Context, w http.ResponseWriter, r *http.Request) (*Peer, error) {
	if len(r.Header.Values("Origin")) != 0 {
		http.Error(w, "origin forbidden", http.StatusForbidden)
		return nil, errors.New("runner origin forbidden")
	}
	if !offersProtocol(r.Header) {
		http.Error(w, "runner protocol required", http.StatusBadRequest)
		return nil, errors.New("runner protocol required")
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{subprotocol}})
	if err != nil {
		return nil, errors.New("runner upgrade failed")
	}
	conn := newTunnel(ctx, ws)
	transport := &http.Transport{
		Protocols:          protocols(),
		DisableCompression: true,
		DialContext:        func(context.Context, string, string) (net.Conn, error) { return conn, nil },
	}
	client, err := transport.NewClientConn(ctx, "http", "runner:80")
	if err != nil {
		_ = conn.Close()
		return nil, errors.New("runner HTTP/2 setup failed")
	}
	return &Peer{socket: ws, client: client, done: conn.done}, nil
}

func (p *Peer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := p.client.RoundTrip(req)
	if err != nil {
		return nil, failure(req.Context(), "runner request failed")
	}
	if resp.Body != http.NoBody {
		resp.Body = responseBody{ReadCloser: resp.Body, ctx: req.Context()}
	}
	return resp, nil
}

type responseBody struct {
	io.ReadCloser
	ctx context.Context
}

func (b responseBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	if err == nil || err == io.EOF {
		return n, err
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return n, io.ErrUnexpectedEOF
	}
	return n, failure(b.ctx, "runner response interrupted")
}

func (p *Peer) Done() <-chan struct{} { return p.done }

func (p *Peer) Close() error { return p.client.Close() }

func (p *Peer) Ping(ctx context.Context) error {
	if err := p.socket.Ping(ctx); err != nil {
		return failure(ctx, "runner ping failed")
	}
	return nil
}

func failure(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(message)
}
