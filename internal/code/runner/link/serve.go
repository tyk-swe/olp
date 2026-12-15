package link

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func parseEndpoint(raw, secure, local string, internal bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	invalid := errors.New("expected an HTTPS server URL or loopback HTTP URL")
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") {
		return nil, invalid
	}
	loopback := strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != secure && !(u.Scheme == local && (internal || loopback)) {
		return nil, invalid
	}
	return u, nil
}

func Endpoint(server string) (string, error) {
	return endpoint(server, false)
}

func InternalEndpoint(server string) (string, error) {
	return endpoint(server, true)
}

func endpoint(server string, internal bool) (string, error) {
	u, err := parseEndpoint(server, "https", "http", internal)
	if err != nil {
		return "", err
	}
	u.Scheme = "ws" + strings.TrimPrefix(u.Scheme, "http")
	return u.JoinPath(protocol.ConnectPath).String(), nil
}

func Serve(ctx context.Context, endpoint string, token string, handler http.Handler) error {
	return serve(ctx, endpoint, token, handler, false)
}

func ServeInternal(ctx context.Context, endpoint, token string, handler http.Handler) error {
	return serve(ctx, endpoint, token, handler, true)
}

func serve(ctx context.Context, endpoint, token string, handler http.Handler, internal bool) error {
	if _, err := parseEndpoint(endpoint, "wss", "ws", internal); err != nil || token == "" || handler == nil {
		return errors.New("invalid runner link configuration")
	}
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ws, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient:   client,
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + token}},
		Subprotocols: []string{subprotocol},
	})
	if err != nil {
		return failure(ctx, "runner dial failed")
	}
	if ws.Subprotocol() != subprotocol {
		_ = ws.CloseNow()
		return errors.New("runner protocol required")
	}
	server := &http.Server{
		Protocols: protocols(),
		Handler:   handler,
		ErrorLog:  log.New(io.Discard, "", 0),
	}
	listener := &singleListener{tunnel: newTunnel(ctx, ws)}
	_ = server.Serve(listener)
	return failure(ctx, "runner disconnected")
}

type singleListener struct {
	*tunnel
	accepted atomic.Bool
}

func (l *singleListener) Addr() net.Addr { return l.LocalAddr() }

func (l *singleListener) Accept() (net.Conn, error) {
	if !l.accepted.Swap(true) {
		return l.tunnel, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
