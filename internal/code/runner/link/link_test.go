package link_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/code/runner/link"
)

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for link")
	}
	var zero T
	return zero
}

func pair(t *testing.T, handler http.HandlerFunc) (*link.Peer, context.CancelFunc, <-chan error) {
	t.Helper()
	gateway, stop := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(stop)
	peers := make(chan *link.Peer, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		peer, err := link.Accept(gateway, w, r)
		if err != nil {
			t.Error(err)
			return
		}
		peers <- peer
	}))
	t.Cleanup(server.Close)
	runner, cancel := context.WithCancel(gateway)
	finished := make(chan error, 1)
	go func() {
		defer close(finished)
		finished <- link.Serve(runner, "ws"+strings.TrimPrefix(server.URL, "http"), "test-token", handler)
	}()
	t.Cleanup(func() { cancel(); _ = receive(t, finished) })
	select {
	case err := <-finished:
		t.Fatalf("serve failed during setup %v", err)
	case peer := <-peers:
		t.Cleanup(func() { _ = peer.Close(); receive(t, peer.Done()) })
		return peer, cancel, finished
	case <-gateway.Done():
		t.Fatal(gateway.Err())
	}
	return nil, nil, nil
}

func request(t *testing.T, ctx context.Context, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://runner/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestStreamingAndCancellation(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	canceled := make(chan struct{}, 2)
	peer, _, _ := pair(t, func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Host != "runner" {
			t.Errorf("unexpected request %s %s", r.Proto, r.Host)
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/stream", http.StatusTemporaryRedirect)
			return
		}
		calls.Add(1)
		_, _ = io.WriteString(w, "first")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		<-r.Context().Done()
		canceled <- struct{}{}
	})
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	stream, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := peer.RoundTrip(request(t, stream, "stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "first" {
		t.Fatalf("first chunk %q, %v", buf, err)
	}
	if err := peer.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	receive(t, canceled)
	if _, err := resp.Body.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("stream read after cancel %v", err)
	}
	redirect, err := peer.RoundTrip(request(t, ctx, "redirect"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = redirect.Body.Close() }()
	if redirect.StatusCode != http.StatusTemporaryRedirect || calls.Load() != 1 {
		t.Fatalf("status %d, stream calls %d", redirect.StatusCode, calls.Load())
	}
}

func TestRunnerDisconnect(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	started := make(chan struct{}, 2)
	peer, cancel, finished := pair(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		started <- struct{}{}
		<-r.Context().Done()
	})
	result := make(chan error, 1)
	req := request(t, t.Context(), "pending")
	go func() {
		resp, err := peer.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		result <- err
	}()
	receive(t, started)
	cancel()
	if err := receive(t, finished); !errors.Is(err, context.Canceled) {
		t.Fatalf("serve returned %v", err)
	}
	receive(t, peer.Done())
	if receive(t, result) == nil || calls.Load() != 1 {
		t.Fatalf("expected one interrupted request, saw %d calls", calls.Load())
	}
	if resp, err := peer.RoundTrip(request(t, t.Context(), "again")); err == nil {
		_ = resp.Body.Close()
		t.Fatal("closed peer accepted request")
	}
}

func TestGatewayDisconnect(t *testing.T) {
	t.Parallel()
	peer, _, finished := pair(t, func(http.ResponseWriter, *http.Request) {})
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	receive(t, peer.Done())
	if err := receive(t, finished); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("serve returned %v", err)
	}
}

func TestHandshake(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := link.Accept(t.Context(), w, r)
		if err == nil {
			_ = peer.Close()
		}
	}))
	defer server.Close()
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http")
	for _, opts := range []*websocket.DialOptions{
		{Subprotocols: []string{"olp.code.runner.v1"}, HTTPHeader: http.Header{"Origin": {server.URL}}},
		{Subprotocols: []string{"wrong"}},
	} {
		ws, resp, err := websocket.Dial(t.Context(), endpoint, opts)
		if err == nil {
			_ = ws.CloseNow()
			t.Fatal("unexpected upgrade")
		}
		if resp == nil || resp.StatusCode < 400 {
			t.Fatalf("unexpected handshake %v", err)
		}
	}
}

func TestDialRestrictions(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/other")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "private body")
	}))
	defer server.Close()
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http")
	for _, address := range []string{server.URL, endpoint + "?", endpoint + "?token=secret", strings.Replace(endpoint, "//", "//secret@", 1), endpoint} {
		err := link.Serve(t.Context(), address, "secret", http.NotFoundHandler())
		if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private body") {
			t.Fatal("expected redacted dial error")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d handshake attempts", calls.Load())
	}
}

func TestInternalEndpoint(t *testing.T) {
	t.Parallel()
	const server = "http://control:8080"
	endpoint, err := link.InternalEndpoint(server)
	if err != nil || endpoint != "ws://control:8080/code-runners/v1/connect" {
		t.Fatalf("%q %v", endpoint, err)
	}
	if _, err := link.Endpoint(server); err == nil {
		t.Fatal("paired endpoint accepted plain HTTP")
	}
	for _, bad := range []string{"ftp://control", "http://user@control", "http://control?key=value", "http://control/#fragment"} {
		if _, err := link.InternalEndpoint(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}
