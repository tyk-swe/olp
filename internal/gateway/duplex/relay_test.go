package duplex

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type fakePeer struct {
	reads         chan readResult
	writes        chan []byte
	blockClose    bool
	closedNormal  atomic.Bool
	closedNow     atomic.Bool
	closeCode     atomic.Int32
	writeBlockCtx bool
}

type readResult struct {
	kind websocket.MessageType
	data []byte
	err  error
}

func newFakePeer() *fakePeer {
	return &fakePeer{reads: make(chan readResult, 4), writes: make(chan []byte, 4)}
}

func (p *fakePeer) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case msg := <-p.reads:
		return msg.kind, msg.data, msg.err
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (p *fakePeer) Write(ctx context.Context, _ websocket.MessageType, data []byte) error {
	if p.writeBlockCtx {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case p.writes <- append([]byte(nil), data...):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *fakePeer) Ping(context.Context) error { return nil }

func (p *fakePeer) Close(code websocket.StatusCode, _ string) error {
	p.closeCode.Store(int32(code))
	p.closedNormal.Store(true)
	if p.blockClose {
		select {}
	}
	return nil
}

func (p *fakePeer) CloseNow() error {
	p.closedNow.Store(true)
	return nil
}

func TestRunUsesCloseNowOnAbnormalFailure(t *testing.T) {
	t.Parallel()
	client := newFakePeer()
	upstream := newFakePeer()
	client.blockClose = true
	upstream.blockClose = true
	upstream.reads <- readResult{err: errors.New("broken pipe")}

	res := Run(t.Context(), Config{
		Name:     "test",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Client:   client,
		Upstream: upstream,
	})
	if res.FirstErr == nil || !client.closedNow.Load() || !upstream.closedNow.Load() {
		t.Fatalf("abnormal relay did not call CloseNow: res=%+v clientNow=%v upstreamNow=%v", res, client.closedNow.Load(), upstream.closedNow.Load())
	}
}

func TestRunSendsResolvedErrorCloseToClient(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	upstream := newFakePeer()
	finished := make(chan Result, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept WebSocket: %v", err)
			return
		}
		defer func() { _ = client.CloseNow() }()
		finished <- Run(ctx, Config{
			Name: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Client: client, Upstream: upstream,
			ResolveClose: func(first Result) (websocket.StatusCode, error) {
				return websocket.StatusInternalError, first.FirstErr
			},
		})
	}))
	defer server.Close()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseNow() }()
	if err := client.Write(ctx, websocket.MessageText, []byte("response.create")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-upstream.writes:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	upstream.reads <- readResult{err: websocket.CloseError{Code: websocket.StatusNormalClosure}}
	_, _, err = client.Read(ctx)
	if got := websocket.CloseStatus(err); got != websocket.StatusInternalError {
		t.Fatalf("client close = %v (%v), want %v", got, err, websocket.StatusInternalError)
	}
	select {
	case result := <-finished:
		if result.CloseCode != websocket.StatusInternalError {
			t.Fatalf("relay close = %v, want %v", result.CloseCode, websocket.StatusInternalError)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestRunStopsOnReauthorizeFailure(t *testing.T) {
	t.Parallel()
	client := newFakePeer()
	upstream := newFakePeer()
	wantErr := errors.New("budget changed")

	res := Run(t.Context(), Config{
		Name:           "test",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		Client:         client,
		Upstream:       upstream,
		ReauthInterval: 10 * time.Millisecond,
		Reauthorize: func(context.Context) (string, error) {
			return "consumption budget changed", wantErr
		},
	})
	if !errors.Is(res.FirstErr, wantErr) || res.CloseCode != websocket.StatusPolicyViolation {
		t.Fatalf("reauth failure = %+v", res)
	}
	if !upstream.closedNow.Load() || websocket.StatusCode(client.closeCode.Load()) != websocket.StatusPolicyViolation {
		t.Fatalf("expected upstream CloseNow and client policy violation close")
	}
}

func TestBoundedWriterTimesOutStalledPeer(t *testing.T) {
	t.Parallel()
	stalled := newFakePeer()
	stalled.writeBlockCtx = true
	w := NewBoundedWriter(t.Context(), stalled, 20*time.Millisecond)
	defer w.Close()
	if err := w.Write(websocket.MessageText, []byte("hello")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestNormalizeCloseCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   websocket.StatusCode
		want websocket.StatusCode
	}{
		{-1, websocket.StatusInternalError},
		{0, websocket.StatusInternalError},
		{999, websocket.StatusInternalError},
		{websocket.StatusNormalClosure, websocket.StatusNormalClosure},
		{websocket.StatusGoingAway, websocket.StatusGoingAway},
		{websocket.StatusProtocolError, websocket.StatusProtocolError},
		{websocket.StatusUnsupportedData, websocket.StatusUnsupportedData},
		{1004, websocket.StatusInternalError},
		{websocket.StatusNoStatusRcvd, websocket.StatusInternalError},
		{websocket.StatusAbnormalClosure, websocket.StatusInternalError},
		{websocket.StatusInvalidFramePayloadData, websocket.StatusInvalidFramePayloadData},
		{websocket.StatusPolicyViolation, websocket.StatusPolicyViolation},
		{websocket.StatusInternalError, websocket.StatusInternalError},
		{websocket.StatusBadGateway, websocket.StatusBadGateway},
		{websocket.StatusTLSHandshake, websocket.StatusInternalError},
		{1016, websocket.StatusInternalError},
		{2999, websocket.StatusInternalError},
		{3000, 3000},
		{4000, 4000},
		{4999, 4999},
		{5000, websocket.StatusInternalError},
	}
	for _, tc := range cases {
		if got := NormalizeCloseCode(tc.in); got != tc.want {
			t.Errorf("NormalizeCloseCode(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeCloseReason(t *testing.T) {
	t.Parallel()
	var sensitive egress.Sensitive
	sensitive.Add("sk-live-secret-token-12345")

	// Credential redaction.
	got := SanitizeCloseReason("unauthorized: sk-live-secret-token-12345 rejected", sensitive)
	if strings.Contains(got, "sk-live-secret-token-12345") {
		t.Fatalf("reason leaked secret: %q", got)
	}
	if got != "unauthorized: [REDACTED] rejected" {
		t.Fatalf("redacted reason = %q, want %q", got, "unauthorized: [REDACTED] rejected")
	}

	// UTF-8 rune boundary truncation at <= 123 bytes with 3-byte runes.
	longReason := strings.Repeat("a", 121) + "€€€"
	truncated := SanitizeCloseReason(longReason, sensitive)
	if len(truncated) > maxCloseReasonBytes {
		t.Fatalf("len(truncated) = %d, want <= %d", len(truncated), maxCloseReasonBytes)
	}
	if !utf8.ValidString(truncated) {
		t.Fatalf("truncated reason is not valid UTF-8: %q", truncated)
	}
	if truncated != strings.Repeat("a", 121) {
		t.Fatalf("truncated = %q (len %d), want 121 'a's", truncated, len(truncated))
	}

	// Secret plus long multi-byte suffix redacts before truncating cleanly.
	secretAndEmoji := "err sk-live-secret-token-12345 " + strings.Repeat("😀", 40)
	redactedTrunc := SanitizeCloseReason(secretAndEmoji, sensitive)
	if strings.Contains(redactedTrunc, "sk-live-secret-token-12345") {
		t.Fatalf("truncated reason leaked secret: %q", redactedTrunc)
	}
	if !strings.Contains(redactedTrunc, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in %q", redactedTrunc)
	}
	if len(redactedTrunc) > maxCloseReasonBytes || !utf8.ValidString(redactedTrunc) {
		t.Fatalf("invalid truncated reason len=%d valid=%v", len(redactedTrunc), utf8.ValidString(redactedTrunc))
	}

	// Invalid UTF-8 bytes are replaced cleanly.
	invalid := SanitizeCloseReason("bad\xffbytes", sensitive)
	if !utf8.ValidString(invalid) || len(invalid) > maxCloseReasonBytes {
		t.Fatalf("invalid UTF-8 was not sanitized: %q", invalid)
	}
}

func TestRunNormalizesReservedCloseCodesAndForwardsRedactedReason(t *testing.T) {
	t.Parallel()
	var sensitive egress.Sensitive
	sensitive.Add("secret-provider-key")

	cases := []struct {
		name         string
		upstreamErr  error
		resolveClose func(first Result) (websocket.StatusCode, error)
		wantCode     websocket.StatusCode
		wantReason   string
	}{
		{
			name:        "reserved 1005 normalized to 1011",
			upstreamErr: websocket.CloseError{Code: websocket.StatusNoStatusRcvd},
			wantCode:    websocket.StatusInternalError,
		},
		{
			name:        "reserved 1006 normalized to 1011",
			upstreamErr: websocket.CloseError{Code: websocket.StatusAbnormalClosure},
			wantCode:    websocket.StatusInternalError,
		},
		{
			name:        "reserved 1015 normalized to 1011",
			upstreamErr: websocket.CloseError{Code: websocket.StatusTLSHandshake},
			wantCode:    websocket.StatusInternalError,
		},
		{
			name:        "custom ResolveClose reserved output normalized to 1011",
			upstreamErr: websocket.CloseError{Code: websocket.StatusNormalClosure},
			resolveClose: func(first Result) (websocket.StatusCode, error) {
				return websocket.StatusNoStatusRcvd, first.FirstErr
			},
			wantCode: websocket.StatusInternalError,
		},
		{
			name:        "valid 1008 forwards redacted reason",
			upstreamErr: websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "key secret-provider-key denied"},
			wantCode:    websocket.StatusPolicyViolation,
			wantReason:  "key [REDACTED] denied",
		},
		{
			name:        "valid 4000 forwards redacted and truncated reason",
			upstreamErr: websocket.CloseError{Code: 4000, Reason: "bad secret-provider-key " + strings.Repeat("é", 60)},
			wantCode:    4000,
			wantReason:  SanitizeCloseReason("bad secret-provider-key "+strings.Repeat("é", 60), sensitive),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			upstream := newFakePeer()
			finished := make(chan Result, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept WebSocket: %v", err)
					return
				}
				defer func() { _ = client.CloseNow() }()
				finished <- Run(ctx, Config{
					Name:         "test",
					Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
					Client:       client,
					Upstream:     upstream,
					Sensitive:    sensitive,
					ResolveClose: tc.resolveClose,
				})
			}))
			defer server.Close()

			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.CloseNow() }()

			upstream.reads <- readResult{err: tc.upstreamErr}
			_, _, err = client.Read(ctx)
			var ce websocket.CloseError
			if !errors.As(err, &ce) {
				t.Fatalf("client read err = %v, want websocket.CloseError", err)
			}
			if ce.Code != tc.wantCode {
				t.Fatalf("client close code = %d, want %d", ce.Code, tc.wantCode)
			}
			if ce.Reason != tc.wantReason {
				t.Fatalf("client close reason = %q, want %q", ce.Reason, tc.wantReason)
			}
			if strings.Contains(ce.Reason, "secret-provider-key") {
				t.Fatalf("client close reason leaked secret: %q", ce.Reason)
			}
			if len(ce.Reason) > maxCloseReasonBytes || !utf8.ValidString(ce.Reason) {
				t.Fatalf("client close reason violated RFC 6455: len=%d valid=%v", len(ce.Reason), utf8.ValidString(ce.Reason))
			}

			select {
			case result := <-finished:
				if result.CloseCode != tc.wantCode {
					t.Fatalf("relay CloseCode = %d, want %d", result.CloseCode, tc.wantCode)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestRunUnresponsiveClientDoesNotHangShutdown(t *testing.T) {
	t.Parallel()
	client := newFakePeer()
	upstream := newFakePeer()
	client.blockClose = true
	upstream.reads <- readResult{err: websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "blocked"}}

	start := time.Now()
	res := Run(t.Context(), Config{
		Name:         "test",
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Client:       client,
		Upstream:     upstream,
		CloseTimeout: 30 * time.Millisecond,
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("unresponsive client blocked shutdown for %v", elapsed)
	}
	if res.CloseCode != websocket.StatusPolicyViolation {
		t.Fatalf("CloseCode = %d, want %d", res.CloseCode, websocket.StatusPolicyViolation)
	}
	if !client.closedNow.Load() {
		t.Fatalf("expected CloseNow fallback after unresponsive client close timeout")
	}
}
