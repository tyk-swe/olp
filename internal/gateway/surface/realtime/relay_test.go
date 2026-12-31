package realtime

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/routing"
)

type fakeUpstreamPeer struct {
	reads  chan readEvent
	writes chan []byte
}

type readEvent struct {
	kind websocket.MessageType
	data []byte
	err  error
}

func newFakeUpstreamPeer() *fakeUpstreamPeer {
	return &fakeUpstreamPeer{reads: make(chan readEvent, 4), writes: make(chan []byte, 4)}
}

func (p *fakeUpstreamPeer) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case ev := <-p.reads:
		return ev.kind, ev.data, ev.err
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (p *fakeUpstreamPeer) Write(ctx context.Context, _ websocket.MessageType, data []byte) error {
	select {
	case p.writes <- append([]byte(nil), data...):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (*fakeUpstreamPeer) Ping(context.Context) error               { return nil }
func (*fakeUpstreamPeer) Close(websocket.StatusCode, string) error { return nil }
func (*fakeUpstreamPeer) CloseNow() error                          { return nil }

func newStrictRealtimeRun(secret string) *kernel.Run {
	x := &kernel.Run{}
	x.Plan.Leg.Route = &routing.Route{Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}
	if secret != "" {
		x.Accounting.SensitiveRef().Add(secret)
	}
	return x
}

func TestRealtimeStrictPendingPromotesNormalAnd1005To1011(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		upstreamCode   websocket.StatusCode
		wantIncomplete bool
	}{
		{"normal 1000", websocket.StatusNormalClosure, true},
		{"going away 1001", websocket.StatusGoingAway, true},
		{"no status 1005", websocket.StatusNoStatusRcvd, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			upstream := newFakeUpstreamPeer()
			relayErrCh := make(chan error, 1)
			s := surface{kernel: Dependencies{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
			x := newStrictRealtimeRun("")

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept WebSocket: %v", err)
					return
				}
				defer func() { _ = client.CloseNow() }()
				_, err = s.relayRealtime(ctx, x, nil, client, upstream, "tok", "key")
				relayErrCh <- err
			}))
			defer server.Close()

			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.CloseNow() }()

			// Trigger a pending response in strict mode.
			if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create"}`)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-upstream.writes:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			upstream.reads <- readEvent{err: websocket.CloseError{Code: tc.upstreamCode}}
			_, _, err = client.Read(ctx)
			var ce websocket.CloseError
			if !errors.As(err, &ce) {
				t.Fatalf("client read err = %v, want CloseError", err)
			}
			if ce.Code != websocket.StatusInternalError {
				t.Fatalf("client close code = %d, want %d", ce.Code, websocket.StatusInternalError)
			}

			select {
			case relayErr := <-relayErrCh:
				if relayErr == nil {
					t.Fatalf("expected non-nil relay error for pending response close %d", tc.upstreamCode)
				}
				if tc.wantIncomplete && !errors.Is(relayErr, errRealtimeResponseIncomplete) {
					t.Fatalf("relay err = %v, want %v", relayErr, errRealtimeResponseIncomplete)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestRealtimeForwardsUpstreamCloseCodeAndRedactedReason(t *testing.T) {
	t.Parallel()
	codes := []websocket.StatusCode{
		websocket.StatusProtocolError,
		websocket.StatusPolicyViolation,
		websocket.StatusInternalError,
		4000,
	}
	for _, code := range codes {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			upstream := newFakeUpstreamPeer()
			done := make(chan error, 1)
			s := surface{kernel: Dependencies{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
			x := newStrictRealtimeRun("sk-realtime-secret")

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept WebSocket: %v", err)
					return
				}
				defer func() { _ = client.CloseNow() }()
				_, err = s.relayRealtime(ctx, x, nil, client, upstream, "tok", "key")
				done <- err
			}))
			defer server.Close()

			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.CloseNow() }()

			upstream.reads <- readEvent{err: websocket.CloseError{Code: code, Reason: "upstream failed for sk-realtime-secret"}}
			_, _, err = client.Read(ctx)
			var ce websocket.CloseError
			if !errors.As(err, &ce) {
				t.Fatalf("client read err = %v, want CloseError", err)
			}
			if ce.Code != code {
				t.Fatalf("client close code = %d, want %d", ce.Code, code)
			}
			if ce.Reason != "upstream failed for [REDACTED]" {
				t.Fatalf("client close reason = %q, want %q", ce.Reason, "upstream failed for [REDACTED]")
			}
			select {
			case relayErr := <-done:
				if relayErr == nil {
					t.Fatalf("expected non-nil relay error for upstream close %d", code)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestRealtimeResolveCloseNormalizesReservedCodes(t *testing.T) {
	t.Parallel()
	st := &relayState{x: newStrictRealtimeRun("")}
	for _, reserved := range []websocket.StatusCode{
		websocket.StatusNoStatusRcvd,
		websocket.StatusAbnormalClosure,
		websocket.StatusTLSHandshake,
	} {
		code, _ := st.resolveClose(duplex.Result{FirstErr: websocket.CloseError{Code: reserved}})
		if code != websocket.StatusInternalError {
			t.Fatalf("resolveClose(%d) = %d, want %d", reserved, code, websocket.StatusInternalError)
		}
	}
}

func TestRealtimeStrictNormalCloseAfterCancelledTurnWithoutUsage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	upstream := newFakeUpstreamPeer()
	type relayOutcome struct {
		res relayResult
		err error
	}
	outcomeCh := make(chan relayOutcome, 1)
	s := surface{kernel: Dependencies{
		Entry: &kernel.Admission{Now: time.Now},
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	x := newStrictRealtimeRun("")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept WebSocket: %v", err)
			return
		}
		defer func() { _ = client.CloseNow() }()
		res, err := s.relayRealtime(ctx, x, nil, client, upstream, "tok", "key")
		outcomeCh <- relayOutcome{res: res, err: err}
	}))
	defer server.Close()

	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseNow() }()

	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-upstream.writes:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	upstream.reads <- readEvent{
		kind: websocket.MessageText,
		data: []byte(`{"type":"response.created","response":{"id":"resp_cancel"}}`),
	}
	upstream.reads <- readEvent{
		kind: websocket.MessageText,
		data: []byte(`{"type":"response.done","response":{"id":"resp_cancel","status":"cancelled"}}`),
	}
	upstream.reads <- readEvent{err: websocket.CloseError{Code: websocket.StatusNormalClosure}}

	for range 2 {
		if _, _, err := client.Read(ctx); err != nil {
			t.Fatalf("client read provider frame: %v", err)
		}
	}

	_, _, err = client.Read(ctx)
	var ce websocket.CloseError
	if !errors.As(err, &ce) {
		t.Fatalf("client read err = %v, want CloseError", err)
	}
	if ce.Code != websocket.StatusNormalClosure {
		t.Fatalf("client close code = %d, want %d", ce.Code, websocket.StatusNormalClosure)
	}

	select {
	case outcome := <-outcomeCh:
		if outcome.err != nil {
			t.Fatalf("relay err = %v, want nil", outcome.err)
		}
		if !outcome.res.complete {
			t.Fatal("relay result complete = false, want true")
		}
		if outcome.res.usage != nil {
			t.Fatalf("relay result usage = %+v, want nil", outcome.res.usage)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestRealtimeStrictNormalCloseAfterRejectedResponseCreate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		clientFrame string
		errorFrame  string
	}{
		{
			name:        "named response.create",
			clientFrame: `{"type":"response.create","event_id":"evt_reject_1"}`,
			errorFrame:  `{"type":"error","error":{"code":"conversation_already_has_active_response","event_id":"evt_reject_1"}}`,
		},
		{
			name:        "unnamed response.create",
			clientFrame: `{"type":"response.create"}`,
			errorFrame:  `{"type":"error","error":{"code":"invalid_request_error"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			upstream := newFakeUpstreamPeer()
			type relayOutcome struct {
				res relayResult
				err error
			}
			outcomeCh := make(chan relayOutcome, 1)
			s := surface{kernel: Dependencies{
				Entry: &kernel.Admission{Now: time.Now},
				Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			}}
			x := newStrictRealtimeRun("")

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept WebSocket: %v", err)
					return
				}
				defer func() { _ = client.CloseNow() }()
				res, err := s.relayRealtime(ctx, x, nil, client, upstream, "tok", "key")
				outcomeCh <- relayOutcome{res: res, err: err}
			}))
			defer server.Close()

			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.CloseNow() }()

			if err := client.Write(ctx, websocket.MessageText, []byte(tc.clientFrame)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-upstream.writes:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			upstream.reads <- readEvent{
				kind: websocket.MessageText,
				data: []byte(tc.errorFrame),
			}
			upstream.reads <- readEvent{err: websocket.CloseError{Code: websocket.StatusNormalClosure}}

			if _, _, err := client.Read(ctx); err != nil {
				t.Fatalf("client read error frame: %v", err)
			}

			_, _, err = client.Read(ctx)
			var ce websocket.CloseError
			if !errors.As(err, &ce) {
				t.Fatalf("client read err = %v, want CloseError", err)
			}
			if ce.Code != websocket.StatusNormalClosure {
				t.Fatalf("client close code = %d, want %d", ce.Code, websocket.StatusNormalClosure)
			}

			select {
			case outcome := <-outcomeCh:
				if outcome.err != nil {
					t.Fatalf("relay err = %v, want nil", outcome.err)
				}
				if !outcome.res.complete {
					t.Fatal("relay result complete = false, want true")
				}
				if outcome.res.usage != nil {
					t.Fatalf("relay result usage = %+v, want nil", outcome.res.usage)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}
