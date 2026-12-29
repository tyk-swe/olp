package retrieval

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/retrieval"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type testRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (rt testRuntime) Release() *release.Release { return rt.installed }

func (testRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("provider-secret"), 1, nil
}

func (testRuntime) GrantGeneration(string) int64           { return 0 }
func (testRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }

func (testRuntime) RoutingInputs() *signals.Inputs {
	return signals.New(signals.Data{RefreshedAt: time.Now()})
}

func (testRuntime) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ID: "key", ProjectID: new("team"), Policy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowedRoutes: []string{"search"}, AllowProviderState: token == "allowed"}}, nil
}

func localProvider(t *testing.T, handler http.HandlerFunc) (kernel.Assembly, *kernel.Pin) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	credential := uuid.NewString()
	slot := routing.Slot{Name: "default", ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: new(1)}
	provider := routing.Provider{
		Name: "local", ID: uuid.NewString(), Enabled: true, RevisionID: uuid.NewString(),
		ActiveCredential: &credential, Slots: []routing.Slot{slot},
		Identity: config.Identity[string]{
			Kind: ids.RetrievalAzure, ProfileID: "azure-ai-search", ProfileRevision: connectors.ProfileRevision,
			Endpoint: server.URL + "/v1", AuthMode: "api_key",
		},
	}
	target := routing.Target{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "docs", Weight: 1, Timeout: 5000, RoutingID: uuid.NewString()}
	route := routing.Route{
		ID: uuid.NewString(), RoutingID: uuid.NewString(), Slug: "search", ProjectID: new("team"),
		Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}, Operations: []string{"retrieval"},
		OverallTimeout: 5000, MaxAttempts: 1, Targets: []routing.Target{target},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Routes:     map[string]routing.Route{"search": route},
		Providers:  map[string]routing.Provider{provider.ID: provider},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	k := kernel.New(kernel.Options{
		Runtime: testRuntime{installed: installed}, Log: slog.New(slog.DiscardHandler),
		Getenv: func(string) string { return "" }, Egress: policy,
	}, kernel.Config{MaxBodyBytes: 4096, MaxResponseBytes: 4096})
	return k, &kernel.Pin{Binding: pinned.Binding{Provider: provider, Slot: slot, Model: target.ProviderModel, Target: target}}
}

func TestQueryAdmission(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Runtime: testRuntime{}, Log: slog.New(slog.DiscardHandler), Egress: &egress.Policy{}, Getenv: func(string) string { return "" }}, kernel.Config{MaxInFlight: 1})
	handler := Handler(Dependencies{Entry: k.Entry, Settle: k.Settle}, nil, nil)
	for _, tc := range []struct {
		token, id, query string
		status           int
		code             string
	}{
		{"", "bad", "", 401, ""},
		{"denied", "bad", "?a=b", 403, "provider_state_forbidden"},
		{"allowed", "bad", "?a=b", 400, "invalid_parameter"},
		{"allowed", "bad", "", 404, "not_found"},
		{"allowed", uuid.NewString(), "", 503, "provider_state_unavailable"},
	} {
		r := httptest.NewRequest("POST", "/v1/retrieval/"+tc.id+"/query"+tc.query, nil)
		r.SetPathValue("binding_id", tc.id)
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%s %d %s", r.URL, w.Code, w.Body)
		}
	}
}

func TestQueryRestrictedToCertifiedTarget(t *testing.T) {
	t.Parallel()
	k := kernel.New(kernel.Options{Log: slog.New(slog.DiscardHandler), Egress: &egress.Policy{}, Getenv: func(string) string { return "" }}, kernel.Config{MaxBodyBytes: 128})
	binding := &retrieval.Binding{Input: retrieval.Input{Backend: ids.RetrievalBedrock, Resource: "KB12345678", TargetID: "certified"}}
	const valid = `{"query":"hello","max_num_results":2}`
	target := routing.Target{ID: binding.TargetID, ProviderModel: binding.Resource}
	other := routing.Target{ID: "other", ProviderModel: binding.Resource}
	for _, tc := range []struct {
		name, body string
		targets    []routing.Target
		code       string
	}{
		{"valid", valid, []routing.Target{other, target}, ""},
		{"removed", valid, []routing.Target{other}, "retrieval_binding_unavailable"},
		{"duplicate", valid, []routing.Target{target, target}, "retrieval_binding_unavailable"},
		{"changed resource", valid, []routing.Target{{ID: target.ID, ProviderModel: "another"}}, "retrieval_binding_unavailable"},
		{"array", "[]", []routing.Target{target}, "invalid_request"},
		{"malformed", "{", []routing.Target{target}, "invalid_request"},
		{"oversize", strings.Repeat("a", 129), []routing.Target{target}, "request_too_large"},
		{"ambiguous", `{"query":"one","query":"two"}`, []routing.Target{target}, "unsupported_retrieval_control"},
		{"unsupported", `{"query":"hi","vector_distance_threshold":0.5}`, []routing.Target{target}, "unsupported_retrieval_control"},
		{"unknown field", `{"query":"hi","extra":true}`, []routing.Target{target}, "unsupported_retrieval_control"},
		{"unknown filter field", `{"query":"hi","filters":{"type":"eq","key":"k","value":"v","extra":1}}`, []routing.Target{target}, "unsupported_retrieval_control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			tr := turn{surface: surface{kernel: Dependencies{Entry: k.Entry}}, r: r}
			route := &routing.Route{Targets: tc.targets, RoutingID: "published"}
			raw, restricted, e := tr.encoded(binding, route)
			if tc.code != "" {
				if e == nil || e.Code != tc.code || len(raw) > 0 {
					t.Fatalf("encoded %s failure %v", raw, e)
				}
				return
			}
			if e != nil || restricted.RoutingID != route.RoutingID || len(restricted.Targets) != 1 || restricted.Targets[0].ID != target.ID || len(route.Targets) != 2 || route.Targets[0].ID != other.ID {
				t.Fatalf("restriction %+v %v", restricted, e)
			}
			var query struct {
				RetrievalQuery         struct{ Text string }
				RetrievalConfiguration struct{ VectorSearchConfiguration struct{ NumberOfResults int } }
			}
			if json.Unmarshal(raw, &query) != nil || query.RetrievalQuery.Text != "hello" || query.RetrievalConfiguration.VectorSearchConfiguration.NumberOfResults != 2 {
				t.Fatalf("backend query %s", raw)
			}
		})
	}
}

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestRetrievalProjection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reply string
		status      int
		code        string
		wantScore   string
	}{
		{"result", `{"value":[{"content":"answer","id":"doc","@search.score":0.75,"private":"ignored"}]}`, 200, "", "0.75"},
		{"zero score", `{"value":[{"content":"answer","id":"doc","@search.score":0,"private":"ignored"}]}`, 200, "", "0"},
		{"missing text", `{"value":[{"id":"doc","@search.score":0.75}]}`, 200, "provider_protocol_error", ""},
		{"empty text", `{"value":[{"content":"   ","id":"doc","@search.score":0.75}]}`, 200, "provider_protocol_error", ""},
		{"missing score", `{"value":[{"content":"answer","id":"doc"}]}`, 200, "provider_protocol_error", ""},
		{"string score", `{"value":[{"content":"answer","id":"doc","@search.score":"0.75"}]}`, 200, "provider_protocol_error", ""},
		{"wrong envelope", `{"data":[]}`, 200, "provider_protocol_error", ""},
		{"bad result", `{"value":[null]}`, 200, "provider_protocol_error", ""},
		{"oversize", strings.Repeat("x", 4097), 200, "provider_protocol_error", ""},
		{"upstream refusal", `{"error":{"message":"private database","code":"internal"}}`, 429, "provider_resource_error", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				var query struct {
					Search string
					Top    int
				}
				if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Search != "hello" || query.Top != 2 || !strings.HasSuffix(r.URL.Path, "/indexes/docs/docs/search") {
					t.Errorf("query %+v url %s error %v", query, r.URL, err)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			})
			req := httptest.NewRequest("POST", "/v1/retrieval/local/query", strings.NewReader(`{"query":"hello","max_num_results":2}`))
			req.Header.Set("Authorization", "Bearer allowed")
			req.Header.Set("Content-Type", "application/json")
			w := deadlineRecorder{httptest.NewRecorder()}
			svc := resourcehttp.New(resourcehttp.Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle}, nil, nil)
			s := surface{kernel: Dependencies{Entry: k.Entry, Settle: k.Settle, Retained: k.Retained}, pinned: svc}
			tr, ok := s.begin(w, req)
			if !ok {
				t.Fatal(w.Body)
			}
			defer k.Entry.Gate.Release(req.Context())
			defer k.Settle.SettlePinnedAdmission(req.Context(), tr.x, pin)
			binding := &retrieval.Binding{ID: "local", RevisionID: "revision", Input: retrieval.Input{
				Route: "search", ProjectID: "team", Backend: ids.RetrievalAzure,
				TargetID: pin.Target.ID, Resource: pin.Model, Fields: retrieval.Fields{ID: "id", Text: "content"},
			}}
			foreign := *binding
			foreign.ProjectID = "other"
			if _, e := tr.route(&foreign); e == nil || e.Status != 404 {
				t.Fatalf("foreign binding %v", e)
			}
			route, e := tr.route(binding)
			if e != nil {
				t.Fatal(e)
			}
			encoded, restricted, e := tr.encoded(binding, route)
			if e != nil {
				t.Fatal(e)
			}
			tr.answer(binding, restricted, encoded, pin)
			body := w.Body.Bytes()
			if tc.code != "" {
				status := 502
				if tc.status != 200 {
					status = tc.status
				}
				if w.Code != status || !strings.Contains(string(body), tc.code) || strings.Contains(string(body), "private") {
					t.Fatalf("projection %d %s", w.Code, body)
				}
				if got := w.Header().Get("X-Olp-Attempts"); got != "1" {
					t.Errorf("X-Olp-Attempts = %q, want 1", got)
				}
				if got := w.Header().Get("X-Olp-Retries"); got != "0" {
					t.Errorf("X-Olp-Retries = %q, want 0", got)
				}
				if got := w.Header().Get("X-Olp-Fallbacks"); got != "0" {
					t.Errorf("X-Olp-Fallbacks = %q, want 0", got)
				}
				if got := w.Header().Get("X-Olp-Overhead-Duration-Ms"); got == "" {
					t.Errorf("missing X-Olp-Overhead-Duration-Ms header")
				}
				if got := w.Header().Get("X-Olp-Cost"); got != "" {
					t.Errorf("X-Olp-Cost = %q, want empty on error", got)
				}
				return
			}
			var got struct {
				Object   string
				ID       string `json:"binding_id"`
				Revision string `json:"binding_revision_id"`
				Data     []retrieval.Result
			}
			if w.Code != 200 || json.Unmarshal(body, &got) != nil || got.Object != "list" || got.ID != binding.ID || got.Revision != binding.RevisionID {
				t.Fatalf("projection %d %s", w.Code, body)
			}
			if len(got.Data) != 1 || got.Data[0].Text != "answer" || got.Data[0].Score.String() != tc.wantScore || strings.Contains(string(body), "ignored") {
				t.Fatalf("projection %d %s", w.Code, body)
			}
		})
	}
}
