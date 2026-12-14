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
)

func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return false
	}
	return u.Scheme == "wss" || u.Scheme == "ws" && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())
}

func Serve(ctx context.Context, endpoint string, token string, handler http.Handler) error {
	if !validEndpoint(endpoint) || token == "" || handler == nil {
		return errors.New("invalid runner link configuration")
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ws, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient:   client,
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + token}},
		Subprotocols: []string{protocol},
	})
	if err != nil {
		return failure(ctx, "runner dial failed")
	}
	if ws.Subprotocol() != protocol {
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
