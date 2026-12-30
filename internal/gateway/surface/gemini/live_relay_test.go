package gemini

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
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/routing"
)

func newStrictGeminiRun(secret string) *kernel.Run {
	x := &kernel.Run{}
	x.Plan.Leg.Route = &routing.Route{Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}
	if secret != "" {
		x.Accounting.SensitiveRef().Add(secret)
	}
	return x
}

func TestLiveRelayResolveCloseNormalizesReservedCodes(t *testing.T) {
	t.Parallel()
	st := &liveRelay{x: newStrictGeminiRun(""), inFlight: true}

	for _, reserved := range []websocket.StatusCode{
		websocket.StatusNoStatusRcvd,
		websocket.StatusAbnormalClosure,
		websocket.StatusTLSHandshake,
	} {
		code, _ := st.resolveClose(duplex.Result{
			FromProvider: true,
			FirstErr:     websocket.CloseError{Code: reserved},
		})
		if code != websocket.StatusInternalError {
			t.Fatalf("resolveClose(%d) = %d, want %d", reserved, code, websocket.StatusInternalError)
		}
	}

	// Normal closure while turn is in-flight promotes to 1011 with ErrIncomplete.
	code, err := st.resolveClose(duplex.Result{
		FromProvider: true,
		FirstErr:     websocket.CloseError{Code: websocket.StatusNormalClosure},
	})
	if code != websocket.StatusInternalError || !errors.Is(err, duplex.ErrIncomplete) {
		t.Fatalf("in-flight normal close = (%d, %v), want (1011, ErrIncomplete)", code, err)
	}
}

func TestLiveRelayForwardsUpstreamCloseCodeAndRedactedReason(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		upstreamCode websocket.StatusCode
		reason       string
		wantCode     websocket.StatusCode
		wantReason   string
	}{
		{
			name:         "protocol error 1002",
			upstreamCode: websocket.StatusProtocolError,
			reason:       "bad frame with gemini-secret-key",
			wantCode:     websocket.StatusProtocolError,
			wantReason:   "bad frame with [REDACTED]",
		},
		{
			name:         "policy violation 1008",
			upstreamCode: websocket.StatusPolicyViolation,
			reason:       "invalid api key gemini-secret-key",
			wantCode:     websocket.StatusPolicyViolation,
			wantReason:   "invalid api key [REDACTED]",
		},
		{
			name:         "internal error 1011",
			upstreamCode: websocket.StatusInternalError,
			reason:       "backend failed",
			wantCode:     websocket.StatusInternalError,
			wantReason:   "backend failed",
		},
		{
			name:         "private error 4000",
			upstreamCode: 4000,
			reason:       "quota exceeded for gemini-secret-key",
			wantCode:     4000,
			wantReason:   "quota exceeded for [REDACTED]",
		},
		{
			name:         "empty close frame 1005 normalized to 1011",
			upstreamCode: websocket.StatusNoStatusRcvd,
			reason:       "",
			wantCode:     websocket.StatusInternalError,
			wantReason:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()

			upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept upstream: %v", err)
					return
				}
				_ = conn.Close(tc.upstreamCode, tc.reason)
			}))
			defer upstreamServer.Close()

			done := make(chan error, 1)
			s := liveSurface{kernel: resourcehttp.SurfaceDependencies{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
			x := newStrictGeminiRun("gemini-secret-key")

			gatewayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Errorf("accept client: %v", err)
					return
				}
				defer func() { _ = client.CloseNow() }()

				upstream, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(upstreamServer.URL, "http"), nil)
				if err != nil {
					t.Errorf("dial upstream: %v", err)
					return
				}
				defer func() { _ = upstream.CloseNow() }()

				_, _, relayErr := s.relayLive(ctx, x, nil, client, upstream, "tok", 4096)
				done <- relayErr
			}))
			defer gatewayServer.Close()

			client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(gatewayServer.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.CloseNow() }()

			_, _, err = client.Read(ctx)
			var ce websocket.CloseError
			if !errors.As(err, &ce) {
				t.Fatalf("client read err = %v, want CloseError", err)
			}
			if ce.Code != tc.wantCode {
				t.Fatalf("client close code = %d, want %d", ce.Code, tc.wantCode)
			}
			if ce.Reason != tc.wantReason {
				t.Fatalf("client close reason = %q, want %q", ce.Reason, tc.wantReason)
			}
			if strings.Contains(ce.Reason, "gemini-secret-key") {
				t.Fatalf("client close reason leaked secret: %q", ce.Reason)
			}

			select {
			case relayErr := <-done:
				if relayErr == nil {
					t.Fatalf("expected non-nil relay error for upstream close %d", tc.upstreamCode)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestLiveRelayZeroOutputTurnsCompleteAccounting(t *testing.T) {
	t.Parallel()

	t.Run("zero output turn preserves input cached tool-use and modality tokens", func(t *testing.T) {
		t.Parallel()
		st := &liveRelay{x: newStrictGeminiRun(""), maxBytes: 4096}
		frame := []byte(`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":3,"toolUsePromptTokenCount":4,"totalTokenCount":14,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":8}]}}`)
		if _, providerErr, err := st.providerPayload(frame); err != nil || providerErr {
			t.Fatalf("providerPayload = (providerErr=%v, err=%v), want (false, nil)", providerErr, err)
		}
		usage, complete, err := st.finalize(duplex.Result{CloseCode: websocket.StatusNormalClosure})
		if err != nil || !complete {
			t.Fatalf("finalize = (complete=%v, err=%v), want (true, nil)", complete, err)
		}
		if usage == nil || usage.InputTokens != 14 || usage.OutputTokens != 0 || usage.TotalTokens != 14 {
			t.Fatalf("usage = %+v, want in=14 out=0 total=14", usage)
		}
		if usage.CachedInputTokens == nil || *usage.CachedInputTokens != 3 {
			t.Fatalf("CachedInputTokens = %v, want 3", usage.CachedInputTokens)
		}
		if usage.AudioInputTokens == nil || *usage.AudioInputTokens != 8 {
			t.Fatalf("AudioInputTokens = %v, want 8", usage.AudioInputTokens)
		}
	})

	t.Run("thinking-only turn with omitted output completes accounting", func(t *testing.T) {
		t.Parallel()
		st := &liveRelay{x: newStrictGeminiRun(""), maxBytes: 4096}
		if _, providerErr, err := st.providerPayload([]byte(`{"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":6,"totalTokenCount":16}}`)); err != nil || providerErr {
			t.Fatalf("usage providerPayload = (providerErr=%v, err=%v), want (false, nil)", providerErr, err)
		}
		if _, providerErr, err := st.providerPayload([]byte(`{"serverContent":{"turnComplete":true}}`)); err != nil || providerErr {
			t.Fatalf("turnComplete providerPayload = (providerErr=%v, err=%v), want (false, nil)", providerErr, err)
		}
		usage, complete, err := st.finalize(duplex.Result{CloseCode: websocket.StatusNormalClosure})
		if err != nil || !complete {
			t.Fatalf("finalize = (complete=%v, err=%v), want (true, nil)", complete, err)
		}
		if usage == nil || usage.InputTokens != 10 || usage.OutputTokens != 6 || usage.TotalTokens != 16 {
			t.Fatalf("usage = %+v, want in=10 out=6 total=16", usage)
		}
		if usage.ReasoningTokens == nil || *usage.ReasoningTokens != 6 {
			t.Fatalf("ReasoningTokens = %v, want 6", usage.ReasoningTokens)
		}
	})
}
