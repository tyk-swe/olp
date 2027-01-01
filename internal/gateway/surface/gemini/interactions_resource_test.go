package gemini

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type statefulInteractionRuntime struct {
	interactionRuntime
	owner string
}

func (r statefulInteractionRuntime) Authenticate(string) (*authority.Authority, error) {
	return &authority.Authority{
		ID: r.owner,
		Policy: authority.KeyPolicy{
			Scopes:             []string{"inference"},
			AllowProviderState: true,
		},
	}, nil
}

func newInteractionTestGateway(t *testing.T, owner string) kernel.Assembly {
	t.Helper()
	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return kernel.New(kernel.Options{
		Runtime: statefulInteractionRuntime{
			interactionRuntime: interactionRuntime{published: published},
			owner:              owner,
		},
		Egress: policy,
		Log:    slog.New(slog.DiscardHandler),
		Getenv: func(string) string { return "" },
	}, kernel.Config{MaxEventBytes: 4096})
}

func TestInteractionRetrievalControls(t *testing.T) {
	t.Parallel()

	owner := uuid.NewString()
	newSurface := func(t *testing.T) (kernel.Assembly, interactionsSurface) {
		t.Helper()
		gw := newInteractionTestGateway(t, owner)
		surface := interactionsSurface{
			kernel:   resourcehttp.SurfaceDependencies{Entry: gw.Entry, Retained: gw.Retained, Settle: gw.Settle},
			store:    resources.NewContractStore(nil, "test-install", &secrets.KeyRing{}),
			resolver: &resources.Resolver{},
		}
		return gw, surface
	}

	t.Run("rejects duplicate retrieval parameters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			method string
			query  string
		}{
			{"duplicate stream differing", http.MethodGet, "stream=true&stream=false"},
			{"duplicate stream identical", http.MethodGet, "stream=true&stream=true"},
			{"duplicate last_event_id", http.MethodGet, "stream=true&last_event_id=evt_1&last_event_id=evt_2"},
			{"duplicate include_input", http.MethodGet, "include_input=true&include_input=false"},
			{"duplicate stream on delete", http.MethodDelete, "stream=true&stream=false"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				gw, surface := newSurface(t)

				rec := httptest.NewRecorder()
				req := httptest.NewRequest(tc.method, "/gemini/v1beta/interactions/int_local_1?"+tc.query, nil)
				req.Header.Set("x-goog-api-key", "test-key")
				x := gw.Entry.SessionCall(rec, req, wire.GeminiInteractions, "unary")
				call := turn{
					interactionsSurface: surface,
					w:                   rec,
					r:                   req,
					x:                   x,
					authority: authority.Authority{
						ID:     owner,
						Policy: authority.KeyPolicy{AllowProviderState: true},
					},
					end: &turnEnd{status: http.StatusInternalServerError},
				}
				if _, e := call.retrievalControls(); e == nil || e.Status != http.StatusBadRequest || e.Code != "invalid_request" {
					t.Fatalf("retrievalControls() error = %+v, want 400 invalid_request", e)
				}
				if x.Input.Mode() != "unary" {
					t.Fatalf("input mode = %q, want unary when duplicate query is rejected", x.Input.Mode())
				}

				httpRec := httptest.NewRecorder()
				httpReq := httptest.NewRequest(tc.method, "/gemini/v1beta/interactions/int_local_1?"+tc.query, nil)
				httpReq.Header.Set("x-goog-api-key", "test-key")
				mux := http.NewServeMux()
				surface.register(mux, "/gemini/v1beta/interactions")
				mux.ServeHTTP(httpRec, httpReq)
				if httpRec.Code != http.StatusBadRequest {
					t.Fatalf("HTTP status = %d, want 400 (body: %s)", httpRec.Code, httpRec.Body.String())
				}
			})
		}
	})

	t.Run("forwards valid single retrieval parameters and ignores key", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			query       string
			wantStream  bool
			wantResumed bool
			wantMode    string
			wantForward url.Values
		}{
			{
				name:        "stream resumed and include_input with key",
				query:       "stream=true&last_event_id=evt_42&include_input=false&key=client-key",
				wantStream:  true,
				wantResumed: true,
				wantMode:    "streaming",
				wantForward: url.Values{
					"stream":        {"true"},
					"last_event_id": {"evt_42"},
					"include_input": {"false"},
				},
			},
			{
				name:        "include_input only",
				query:       "include_input=true&key=client-key",
				wantStream:  false,
				wantResumed: false,
				wantMode:    "unary",
				wantForward: url.Values{
					"include_input": {"true"},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				gw, surface := newSurface(t)

				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/gemini/v1beta/interactions/int_local_1?"+tc.query, nil)
				x := gw.Entry.SessionCall(rec, req, wire.GeminiInteractions, "unary")
				call := turn{
					interactionsSurface: surface,
					w:                   rec,
					r:                   req,
					x:                   x,
					authority: authority.Authority{
						ID:     owner,
						Policy: authority.KeyPolicy{AllowProviderState: true},
					},
					end: &turnEnd{status: http.StatusInternalServerError},
				}

				got, e := call.retrievalControls()
				if e != nil {
					t.Fatalf("retrievalControls() unexpected error = %+v", e)
				}
				if got.stream != tc.wantStream || got.resumed != tc.wantResumed || x.Input.Mode() != tc.wantMode {
					t.Fatalf("got stream=%t resumed=%t mode=%q, want stream=%t resumed=%t mode=%q",
						got.stream, got.resumed, x.Input.Mode(), tc.wantStream, tc.wantResumed, tc.wantMode)
				}
				if got.forward.Encode() != tc.wantForward.Encode() {
					t.Fatalf("forward = %q, want %q", got.forward.Encode(), tc.wantForward.Encode())
				}

				pin := &kernel.Pin{Binding: pinned.Binding{
					Model: "gemini-model",
					Provider: routing.Provider{
						ID: uuid.NewString(),
						Identity: config.Identity[string]{
							Kind:            "gemini",
							ProfileID:       profile,
							ProfileRevision: "1",
							Endpoint:        "http://127.0.0.1:8080/v1beta",
							AuthMode:        "api_key",
						},
					},
				}}
				endpoint, e := call.storedURL(pin, stored{id: "int_local_1", upstream: "upstream-1"}, got)
				if e != nil {
					t.Fatalf("storedURL() unexpected error = %+v", e)
				}
				parsed, err := url.Parse(endpoint)
				if err != nil {
					t.Fatalf("url.Parse(%q) failed: %v", endpoint, err)
				}
				if parsed.Query().Encode() != tc.wantForward.Encode() {
					t.Fatalf("storedURL query = %q, want %q", parsed.Query().Encode(), tc.wantForward.Encode())
				}
				if parsed.Query().Has("key") {
					t.Fatalf("storedURL leaked key parameter: %q", endpoint)
				}
			})
		}
	})
}

func TestInteractionForgetReturnsJSONObject(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		upstreamStatus int
		withResponse   bool
	}{
		{"upstream 200", http.StatusOK, true},
		{"upstream 404", http.StatusNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner := uuid.NewString()
			gw := newInteractionTestGateway(t, owner)

			var response *kernel.PinnedResponse
			if tc.withResponse {
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.upstreamStatus)
					_, _ = w.Write([]byte(`{}`))
				}))
				t.Cleanup(provider.Close)

				pin := &kernel.Pin{Binding: pinned.Binding{
					Model: "gemini-model",
					Provider: routing.Provider{
						ID: uuid.NewString(),
						Identity: config.Identity[string]{
							Kind:            "gemini",
							ProfileID:       profile,
							ProfileRevision: "1",
							Endpoint:        provider.URL,
							AuthMode:        "api_key",
						},
					},
					Slot: routing.Slot{
						ID:                uuid.NewString(),
						CredentialID:      new(uuid.NewString()),
						CredentialVersion: new(1),
					},
				}}

				setupRec := httptest.NewRecorder()
				setupReq := httptest.NewRequest(http.MethodDelete, "/gemini/v1beta/interactions/int_local_1", nil)
				setupX := gw.Entry.SessionCall(setupRec, setupReq, wire.GeminiInteractions, "unary")
				setupX.Plan.Leg.Route = &routing.Route{Slug: "public-route"}

				var failure *kernel.AttemptFailure
				response, failure = gw.Retained.PinnedDo(t.Context(), setupX, pin, http.MethodDelete, provider.URL+"/interactions/upstream-1", nil, "")
				if failure != nil {
					t.Fatalf("PinnedDo failed: %+v", failure)
				}
			}

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodDelete, "/gemini/v1beta/interactions/int_local_1", nil)
			req.Header.Set("x-goog-api-key", "test-key")
			x, auth, ok := gw.Entry.Enter(rec, req, wire.GeminiInteractions, "unary", true, nil)
			if !ok {
				t.Fatal("failed to enter interaction call")
			}
			t.Cleanup(func() { gw.Entry.Gate.Release(req.Context()) })

			var deletedOwner, deletedID string
			call := turn{
				interactionsSurface: interactionsSurface{
					kernel: resourcehttp.SurfaceDependencies{Entry: gw.Entry, Retained: gw.Retained, Settle: gw.Settle},
					deleteContract: func(_ context.Context, gotOwner, gotID string) error {
						deletedOwner, deletedID = gotOwner, gotID
						return nil
					},
				},
				w:         rec,
				r:         req,
				x:         x,
				authority: auth,
				end:       &turnEnd{status: http.StatusInternalServerError},
			}

			if e := call.forget(t.Context(), response, stored{id: "int_local_1", upstream: "upstream-1"}); e != nil {
				t.Fatalf("forget() unexpected error = %+v", e)
			}
			if deletedOwner != owner || deletedID != "int_local_1" {
				t.Fatalf("deleteContract called with (%q, %q), want (%q, %q)", deletedOwner, deletedID, owner, "int_local_1")
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			if got := rec.Body.String(); got != "{}" {
				t.Fatalf("body = %q, want {}", got)
			}
			if !rec.Flushed {
				t.Fatal("expected response to be flushed")
			}
			if response != nil {
				fact := response.Exchange.Fact()
				if fact.Class != kernel.ClassSuccess {
					t.Fatalf("exchange class = %q, want %q", fact.Class, kernel.ClassSuccess)
				}
				if fact.Interaction.ClientState != usage.ClientTerminal {
					t.Fatalf("exchange client delivery state = %q, want %q", fact.Interaction.ClientState, usage.ClientTerminal)
				}
			}
		})
	}

	t.Run("tombstone error returns 503", func(t *testing.T) {
		t.Parallel()
		owner := uuid.NewString()
		gw := newInteractionTestGateway(t, owner)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodDelete, "/gemini/v1beta/interactions/int_local_1", nil)
		req.Header.Set("x-goog-api-key", "test-key")
		x, auth, ok := gw.Entry.Enter(rec, req, wire.GeminiInteractions, "unary", true, nil)
		if !ok {
			t.Fatal("failed to enter interaction call")
		}
		t.Cleanup(func() { gw.Entry.Gate.Release(req.Context()) })

		call := turn{
			interactionsSurface: interactionsSurface{
				kernel: resourcehttp.SurfaceDependencies{Entry: gw.Entry, Retained: gw.Retained, Settle: gw.Settle},
				deleteContract: func(context.Context, string, string) error {
					return errors.New("db unavailable")
				},
			},
			w:         rec,
			r:         req,
			x:         x,
			authority: auth,
			end:       &turnEnd{status: http.StatusInternalServerError},
		}

		e := call.forget(t.Context(), nil, stored{id: "int_local_1", upstream: "upstream-1"})
		if e == nil || e.Status != http.StatusServiceUnavailable || e.Code != "provider_state_unavailable" {
			t.Fatalf("forget() error = %+v, want 503 provider_state_unavailable", e)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("unexpected body written on tombstone error: %q", rec.Body.String())
		}
	})
}
