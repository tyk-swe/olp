package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type interactionRuntime struct {
	kernel.Runtime
	published *release.Release
}

func (r interactionRuntime) Release() *release.Release    { return r.published }
func (interactionRuntime) RoutingInputs() *signals.Inputs { return nil }
func (interactionRuntime) Authenticate(string) (*authority.Authority, error) {
	return &authority.Authority{ID: uuid.NewString(), Policy: authority.KeyPolicy{Scopes: []string{"inference"}}}, nil
}
func (interactionRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("fixture-secret"), 0, nil
}

func TestNonStoredInteractionRelay(t *testing.T) {
	t.Parallel()
	const start = "id: cursor\nevent: interaction.start\nretry: 50\ndata: " + `{"event_type":"interaction.start","interaction":{"id":"turn","model":"private-model"}}` + "\n\n"
	const contentStart = "event: content.start\ndata: " + `{"event_type":"content.start","index":0,"content":{"type":"text"}}` + "\n\n"
	const contentDelta = "event: content.delta\ndata: " + `{"event_type":"content.delta","index":0,"delta":{"type":"text","text":"hello"}}` + "\n\n"
	const contentStop = "event: content.stop\ndata: " + `{"event_type":"content.stop","index":0}` + "\n\n"
	const done = "event: interaction.complete\ndata: " + `{"event_type":"interaction.complete","interaction":{"id":"turn","status":"completed","usage":{"total_input_tokens":4,"total_output_tokens":2}}}` + "\n\n"
	const failure = "data: " + `{"event_type":"error","error":{"message":"invalid fixture-secret"}}` + "\n\n"
	for _, tc := range []struct {
		name, stream, class string
		frames              int
		delivery            usage.ClientState
	}{
		{"complete", start + contentStart + contentDelta + contentStop + done, kernel.ClassSuccess, 5, usage.ClientTerminal},
		{"failed", start + failure, kernel.ClassUpstreamServer, 2, usage.ClientTerminal},
		{"truncated after content.stop", start + contentStart + contentDelta + contentStop, kernel.ClassProtocol, 4, usage.ClientActionable},
		{"truncated", start, kernel.ClassProtocol, 1, usage.ClientPartial},
		{"identity changed", start + strings.Replace(done, `"turn"`, `"other"`, 1), kernel.ClassProtocol, 1, usage.ClientPartial},
		{"missing start", done, kernel.ClassProtocol, 0, ""},
		{"duplicate start", start + start, kernel.ClassProtocol, 1, usage.ClientPartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = w.Write([]byte(tc.stream))
			}))
			defer provider.Close()
			policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
			published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			gw := kernel.New(kernel.Options{
				Runtime: interactionRuntime{published: published}, Egress: policy,
				Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" },
			}, kernel.Config{MaxEventBytes: 4096})
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/gemini/v1beta/interactions", nil)
			x := gw.Entry.SessionCall(w, req, wire.GeminiInteractions, "streaming")
			x.Plan.Leg.Route = &routing.Route{Slug: "public-route"}
			pin := &kernel.Pin{Binding: pinned.Binding{
				Model: "private-model",
				Provider: routing.Provider{
					ID:       uuid.NewString(),
					Identity: config.Identity[string]{Kind: "gemini", ProfileID: profile, ProfileRevision: "1", Endpoint: provider.URL, AuthMode: "api_key"},
				},
				Slot: routing.Slot{ID: uuid.NewString(), CredentialID: new(uuid.NewString()), CredentialVersion: new(1)},
			}}
			response, bad := gw.Retained.PinnedPost(t.Context(), x, pin, provider.URL, []byte(`{"store":false}`), "application/json", "text/event-stream")
			if bad != nil {
				t.Fatal(bad)
			}
			defer func() { _ = response.Body.Close() }()
			call := turn{interactionsSurface: interactionsSurface{kernel: resourcehttp.SurfaceDependencies{Entry: gw.Entry}}, x: x, w: w, r: req}
			writer, err := call.relay(t.Context(), pin, response, binding{store: false})
			committed := writer.Committed
			fact := response.Exchange.Fact()
			body := w.Body.String()
			if (err != nil) != (tc.class == kernel.ClassProtocol) || fact.Class != tc.class || committed != (tc.frames > 0) ||
				fact.Committed != committed || strings.Count(body, "data: ") != tc.frames {
				t.Fatalf("committed %t class %s err %v body %s", committed, fact.Class, err, body)
			}
			if tc.delivery != "" && fact.Interaction.ClientState != tc.delivery {
				t.Fatalf("delivery state = %q, want %q", fact.Interaction.ClientState, tc.delivery)
			}
			if committed && (!w.Flushed || w.Header().Get("X-Should-Retry") != "false" ||
				w.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(body, "public-route") ||
				!strings.Contains(body, "id: cursor\n") || !strings.Contains(body, "retry: 50\n")) {
				t.Fatalf("relay %v %s", w.Header(), body)
			}
			if strings.Contains(body, "private-model") || strings.Contains(body, "fixture-secret") {
				t.Fatalf("private data in %s", body)
			}
			if tc.class == kernel.ClassSuccess && (fact.Usage == nil || fact.Usage.TotalTokens != 6 || !fact.UsageComplete) {
				t.Fatalf("usage %+v", fact)
			}
			if tc.class == kernel.ClassUpstreamServer && (x.Accounting.Failure == nil || !strings.Contains(body, "invalid")) {
				t.Fatalf("failure %v body %s", x.Accounting.Failure, body)
			}
		})
	}
}

type failingInteractionWriter struct {
	*httptest.ResponseRecorder
	failAfter int
	writes    int
}

func (f *failingInteractionWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.writes > f.failAfter {
		return 0, errors.New("broken pipe")
	}
	return f.ResponseRecorder.Write(p)
}

func assertInteractionErrorFrame(t *testing.T, body, wantCode, wantMsg string) {
	t.Helper()
	if strings.Count(body, "event: error\n") != 1 {
		t.Fatalf("expected 1 event: error frame, got body: %q", body)
	}
	_, rest, found := strings.Cut(body, "event: error\ndata: ")
	if !found {
		t.Fatalf("missing event: error data line in %q", body)
	}
	line, _, _ := strings.Cut(rest, "\n")
	var got map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &got); err != nil {
		t.Fatalf("invalid JSON payload %q: %v", line, err)
	}
	if got["event_type"] != "error" {
		t.Fatalf("event_type = %v, want error", got["event_type"])
	}
	errObj, ok := got["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected error object, got %v", got)
	}
	if errObj["code"] != wantCode || errObj["message"] != wantMsg {
		t.Fatalf("error = %v, want code=%q message=%q", errObj, wantCode, wantMsg)
	}
}

func TestInteractionStreamCommittedFailuresAndCancellation(t *testing.T) {
	t.Parallel()
	const (
		upstreamID = "turn-upstream-secret"
		localID    = "int_local_1"
		start      = "data: " + `{"event_type":"interaction.start","interaction":{"id":"` + upstreamID + `","model":"private-model"}}` + "\n\n"
		wrongID    = "data: " + `{"event_type":"interaction.complete","interaction":{"id":"other-id","status":"completed"}}` + "\n\n"
		unboundPrv = "data: " + `{"event_type":"interaction.status_update","interaction":{"id":"` + upstreamID + `","previous_interaction_id":"parent-upstream"}}` + "\n\n"
		statusUpd  = "data: " + `{"event_type":"interaction.status_update","interaction":{"id":"` + upstreamID + `","status":"in_progress"}}` + "\n\n"
		oversized  = "data: " + `{"event_type":"interaction.status_update","interaction":{"id":"` + upstreamID + `","model":"private-model","extra":"` + "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" + `"}}` + "\n\n"
		upstreamEr = "data: " + `{"event_type":"error","error":{"message":"upstream failure fixture-secret"}}` + "\n\n"
	)

	newTurn := func(t *testing.T, retrieval bool, reqCtx context.Context, w http.ResponseWriter, maxEventBytes int64, store *resources.ContractStore, sseBody string) (turn, *kernel.Pin, *kernel.PinnedResponse) {
		t.Helper()
		provider := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = rw.Write([]byte(sseBody))
		}))
		t.Cleanup(provider.Close)
		policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
		published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if maxEventBytes == 0 {
			maxEventBytes = 4096
		}
		gw := kernel.New(kernel.Options{
			Runtime: interactionRuntime{published: published}, Egress: policy,
			Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" },
		}, kernel.Config{MaxEventBytes: maxEventBytes})
		method, path := http.MethodPost, "/gemini/v1beta/interactions"
		if retrieval {
			method, path = http.MethodGet, "/gemini/v1beta/interactions/"+localID+"?stream=true"
		}
		req := httptest.NewRequestWithContext(reqCtx, method, path, nil)
		req.Header.Set("x-goog-api-key", "test-key")
		x, auth, ok := gw.Entry.Enter(w, req, wire.GeminiInteractions, "streaming", retrieval, nil)
		if !ok {
			t.Fatal("failed to enter interaction call")
		}
		t.Cleanup(func() { gw.Entry.Gate.Release(reqCtx) })
		x.Plan.Leg.Route = &routing.Route{Slug: "public-route"}
		pin := &kernel.Pin{Binding: pinned.Binding{
			Model: "private-model",
			Provider: routing.Provider{
				ID:       uuid.NewString(),
				Identity: config.Identity[string]{Kind: "gemini", ProfileID: profile, ProfileRevision: "1", Endpoint: provider.URL, AuthMode: "api_key"},
			},
			Slot: routing.Slot{ID: uuid.NewString(), CredentialID: new(uuid.NewString()), CredentialVersion: new(1)},
		}}
		response, bad := gw.Retained.PinnedPost(t.Context(), x, pin, provider.URL, []byte(`{"store":false}`), "application/json", "text/event-stream")
		if bad != nil {
			t.Fatal(bad)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		call := turn{
			interactionsSurface: interactionsSurface{kernel: resourcehttp.SurfaceDependencies{Entry: gw.Entry}, store: store},
			x:                   x,
			w:                   w,
			r:                   req,
			authority:           auth,
			end:                 &turnEnd{status: http.StatusInternalServerError},
		}
		return call, pin, response
	}

	paths := []struct {
		name       string
		retrieval  bool
		incomplete string
	}{
		{"create", false, "The Interaction stream ended before its terminal contract."},
		{"retrieval", true, "The Interaction retrieval stream ended before its terminal contract."},
	}

	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			cases := []struct {
				name          string
				stream        string
				maxEventBytes int64
				store         *resources.ContractStore
				existing      *resources.Resource
			}{
				{name: "mid-stream EOF", stream: start},
				{name: "identity mismatch", stream: start + wrongID},
				{name: "projection error", stream: start + unboundPrv},
				{name: "oversized frame", stream: start + oversized, maxEventBytes: int64(len(start) + 20)},
				{
					name:     "persistence refusal",
					stream:   start + statusUpd,
					store:    &resources.ContractStore{},
					existing: &resources.Resource{ID: localID, UpstreamID: upstreamID, Kind: resources.KindInteraction, RouteSlug: "public-route"},
				},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					rec := httptest.NewRecorder()
					call, pin, response := newTurn(t, p.retrieval, t.Context(), rec, tc.maxEventBytes, tc.store, tc.stream)
					b := binding{store: tc.existing != nil || p.retrieval, existing: tc.existing}
					if p.retrieval {
						b.upstream = upstreamID
						if b.existing == nil {
							b.store = false
						}
					}
					writer, err := call.relay(t.Context(), pin, response, b)
					if err == nil {
						t.Fatal("expected relay error")
					}
					call.streamed(writer, err, p.incomplete)
					if call.end.status != http.StatusOK || call.end.out == nil || !call.end.out.Committed || call.end.out.Cancelled {
						t.Fatalf("unexpected settlement status=%d out=%+v", call.end.status, call.end.out)
					}
					if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "text/event-stream" {
						t.Fatalf("unexpected headers: %v", rec.Header())
					}
					if !p.retrieval && rec.Header().Get("X-Should-Retry") != "false" {
						t.Fatalf("missing X-Should-Retry: false on create stream: %v", rec.Header())
					}
					if p.retrieval && rec.Header().Get("X-Should-Retry") != "" {
						t.Fatalf("unexpected X-Should-Retry on retrieval stream: %v", rec.Header())
					}
					body := rec.Body.String()
					assertInteractionErrorFrame(t, body, "interaction_incomplete", p.incomplete)
					if strings.Contains(body, "private-model") || strings.Contains(body, "fixture-secret") {
						t.Fatalf("leaked private info in %q", body)
					}
				})
			}

			t.Run("upstream terminal error omits duplicate synthetic error frame", func(t *testing.T) {
				t.Parallel()
				rec := httptest.NewRecorder()
				call, pin, response := newTurn(t, p.retrieval, t.Context(), rec, 0, nil, start+upstreamEr)
				b := binding{store: false}
				if p.retrieval {
					b.upstream = upstreamID
				}
				writer, err := call.relay(t.Context(), pin, response, b)
				if err != nil {
					t.Fatalf("unexpected relay error: %v", err)
				}
				call.streamed(writer, err, p.incomplete)
				if call.end.status != http.StatusOK || !call.end.out.Committed {
					t.Fatalf("unexpected settlement status=%d out=%+v", call.end.status, call.end.out)
				}
				if strings.Contains(rec.Body.String(), "event: error\n") {
					t.Fatalf("unexpected synthetic event: error after upstream error: %q", rec.Body.String())
				}
			})

			t.Run("client cancellation emits no synthetic error frame", func(t *testing.T) {
				t.Parallel()
				rec := httptest.NewRecorder()
				reqCtx, cancel := context.WithCancel(t.Context())
				call, pin, response := newTurn(t, p.retrieval, reqCtx, rec, 0, nil, start)
				b := binding{store: false}
				if p.retrieval {
					b.upstream = upstreamID
				}
				writer, err := call.relay(t.Context(), pin, response, b)
				cancel()
				call.streamed(writer, err, p.incomplete)
				if call.end.status != 0 || call.end.out == nil || !call.end.out.Committed || !call.end.out.Cancelled {
					t.Fatalf("unexpected cancelled settlement status=%d out=%+v", call.end.status, call.end.out)
				}
				if strings.Contains(rec.Body.String(), "event: error\n") {
					t.Fatalf("cancelled stream must not emit event: error: %q", rec.Body.String())
				}
			})

			t.Run("ErrClientWrite emits no synthetic error frame", func(t *testing.T) {
				t.Parallel()
				rec := httptest.NewRecorder()
				fw := &failingInteractionWriter{ResponseRecorder: rec, failAfter: 1}
				call, pin, response := newTurn(t, p.retrieval, t.Context(), fw, 0, nil, start+statusUpd)
				b := binding{store: false}
				if p.retrieval {
					b.upstream = upstreamID
				}
				writer, err := call.relay(t.Context(), pin, response, b)
				call.streamed(writer, err, p.incomplete)
				if call.end.status != 0 || call.end.out == nil || !call.end.out.Committed || !call.end.out.Cancelled {
					t.Fatalf("unexpected ErrClientWrite settlement status=%d out=%+v", call.end.status, call.end.out)
				}
				if strings.Contains(rec.Body.String(), "event: error\n") {
					t.Fatalf("ErrClientWrite stream must not emit event: error: %q", rec.Body.String())
				}
			})
		})
	}
}
