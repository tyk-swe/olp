package passthrough

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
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

func (testRuntime) RoutingInputs() *signals.Inputs { return nil }

func (testRuntime) Authenticate(token string) (*authority.Authority, error) {
	return &authority.Authority{ID: "key", Policy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowedRoutes: []string{token}}}, nil
}

func localProvider(t *testing.T, handler http.HandlerFunc) http.Handler {
	t.Helper()
	return localProviderWithQuery(t, []string{"tag"}, handler)
}

func localProviderWithQuery(t *testing.T, query []string, handler http.HandlerFunc) http.Handler {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	credential := uuid.NewString()
	slot := routing.Slot{Name: "default", ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: new(1)}
	provider := routing.Provider{
		Name: "local", ID: uuid.NewString(), Enabled: true, RevisionID: uuid.NewString(),
		ActiveCredential: &credential, Slots: []routing.Slot{slot},
		Identity: config.Identity[string]{
			Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: connectors.ProfileRevision,
			Endpoint: server.URL + "/v1", AuthMode: "api_key",
		},
	}
	target := routing.Target{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "fixture", Weight: 1, Timeout: 5000, RoutingID: uuid.NewString()}
	route := routing.Route{
		ID: uuid.NewString(), RoutingID: uuid.NewString(), Slug: "local",
		Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}, Operations: []string{routing.PassthroughOperation},
		OverallTimeout: 5000, MaxAttempts: 1, Targets: []routing.Target{target},
		Behavior: routing.Behavior{Passthrough: &routing.PassthroughConfig{
			Dialect: "custom", Methods: []string{"POST", "HEAD", "GET"}, Paths: []string{"/objects/*"},
			Query: query, Headers: []string{"X-Trace", "X-Hop"}, AcknowledgeOpaqueUnmetered: true,
		}},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Routes:     map[string]routing.Route{"local": route},
		Providers:  map[string]routing.Provider{provider.ID: provider},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	k := kernel.New(kernel.Options{
		Runtime: testRuntime{installed: installed}, Log: slog.New(slog.DiscardHandler),
		Getenv: func(string) string { return "" }, Egress: policy,
	}, kernel.Config{MaxResponseBytes: 128, MaxBodyBytes: 8})

	mux := http.NewServeMux()
	Register(Dependencies{Entry: k.Entry, Execute: k.Execute, Settle: k.Settle, Retained: k.Retained, Egress: policy}, mux)
	return mux
}

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

const objectPath = "/native/custom/routes/local/objects/"

func TestBoundExchange(t *testing.T) {
	t.Parallel()
	mux := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/objects/a b" || !slices.Equal(r.URL.Query()["tag"], []string{"a+b", "c d"}) {
			t.Errorf("request URL %s", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer provider-secret" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Hop") != "" || !slices.Equal(r.Header.Values("X-Trace"), []string{"one", "two"}) {
			t.Errorf("forwarded headers %v", r.Header)
		}
		if r.Method == "HEAD" {
			w.Header().Set("Content-Length", "999")
			w.WriteHeader(200)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "12345678" || r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("payload %q %v", body, err)
		}
		w.Header().Set("X-Trace", "failure provider-secret")
		w.Header().Set("X-Olp-Route", "foreign")
		w.Header().Set("Digest", "stale")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(422)
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, "invalid provider-secret")
		if err := zw.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, method := range []string{"POST", "HEAD"} {
		r := httptest.NewRequest(method, objectPath+"a%20b?tag=a%2Bb&tag=c+d", strings.NewReader("12345678"))
		r.Header = http.Header{
			"Authorization": {"Bearer local"}, "Cookie": {"session=caller"}, "Content-Type": {"application/octet-stream"},
			"Connection": {"X-Hop"}, "X-Hop": {"private"}, "X-Trace": {"one", "two"}, "Accept-Encoding": {"gzip"},
		}
		w := deadlineRecorder{httptest.NewRecorder()}
		mux.ServeHTTP(w, r)
		if method == "HEAD" {
			if w.Code != 200 || w.Header().Get("Content-Length") != "999" || w.Body.Len() != 0 {
				t.Fatalf("HEAD %d %v %s", w.Code, w.Header(), w.Body)
			}
			continue
		}
		if w.Code != 422 || w.Body.String() != "invalid [REDACTED]" || w.Header().Get("X-Trace") != "failure [REDACTED]" {
			t.Fatalf("response %d %v %s", w.Code, w.Header(), w.Body)
		}
		for _, h := range []string{"Content-Encoding", "Digest", "X-Olp-Route"} {
			if w.Header().Get(h) != "" {
				t.Errorf("relayed %s", h)
			}
		}
	}
}

func TestBoundExchangeRefusals(t *testing.T) {
	t.Parallel()
	mux := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/objects/redirect":
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
		case "/v1/objects/large":
			_, _ = io.WriteString(w, strings.Repeat("x", 129))
		default:
			t.Errorf("unexpected dispatch %s", r.URL)
		}
	})
	for _, tc := range []struct {
		suffix, token, body string
		status              int
		code                string
	}{
		{"a%252fb", "local", "", 400, "passthrough_path_refused"},
		{"a%5Cb", "local", "", 400, "passthrough_path_refused"},
		{"abc?x=%ZZ", "local", "", 400, "passthrough_query_refused"},
		{"abc?extra=1", "local", "", 400, "passthrough_query_refused"},
		{"abc?tag=ok&z=1&a=2", "local", "", 400, "passthrough_query_refused"},
		{"ok", "local", "123456789", 413, "request_too_large"},
		{"ok", "other", "", 404, "route_not_found"},
		{"redirect", "local", "", 502, "passthrough_redirect_refused"},
		{"large", "local", "", 502, "upstream_error"},
	} {
		r := httptest.NewRequest("POST", objectPath+tc.suffix, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := deadlineRecorder{httptest.NewRecorder()}
		mux.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || w.Header().Get("Location") != "" {
			t.Errorf("%s got %d %s", tc.suffix, w.Code, w.Body)
		}
		if tc.suffix == "abc?tag=ok&z=1&a=2" && !strings.Contains(w.Body.String(), `"param":"a"`) {
			t.Errorf("%s expected deterministic first disallowed key, got %s", tc.suffix, w.Body)
		}
	}

	emptyQueryMux := localProviderWithQuery(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/objects/ok" || r.URL.RawQuery != "" {
			t.Errorf("unexpected dispatch %s", r.URL)
		}
		w.WriteHeader(http.StatusOK)
	})
	disallowed := httptest.NewRequest("GET", objectPath+"ok?tag=1", http.NoBody)
	disallowed.Header.Set("Authorization", "Bearer local")
	w := deadlineRecorder{httptest.NewRecorder()}
	emptyQueryMux.ServeHTTP(w, disallowed)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "passthrough_query_refused") {
		t.Errorf("empty allowlist with query got %d %s", w.Code, w.Body)
	}
	allowed := httptest.NewRequest("GET", objectPath+"ok", http.NoBody)
	allowed.Header.Set("Authorization", "Bearer local")
	w = deadlineRecorder{httptest.NewRecorder()}
	emptyQueryMux.ServeHTTP(w, allowed)
	if w.Code != http.StatusOK {
		t.Errorf("empty allowlist without query got %d %s", w.Code, w.Body)
	}
}

type shortWriter struct{ *httptest.ResponseRecorder }

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestPassthroughReadAndDeliveryErrors(t *testing.T) {
	t.Parallel()
	read, delivery := copyResponse(shortWriter{httptest.NewRecorder()}, strings.NewReader("1234"), 4)
	if read != nil || !errors.Is(delivery, io.ErrShortWrite) {
		t.Fatalf("read %v delivery %v", read, delivery)
	}
	w := httptest.NewRecorder()
	read, delivery = copyResponse(w, strings.NewReader("12345"), 4)
	if !errors.Is(read, io.ErrShortBuffer) || delivery != nil || w.Body.Len() > 4 {
		t.Fatalf("read %v delivery %v bytes %d", read, delivery, w.Body.Len())
	}
	s := surface{kernel: Dependencies{Entry: &kernel.Admission{Now: time.Now}}}
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	for _, tc := range []struct {
		ctx         context.Context
		err         error
		class, code string
	}{
		{t.Context(), egress.ErrRedirect, kernel.ClassProtocol, "passthrough_redirect_refused"},
		{t.Context(), io.ErrUnexpectedEOF, kernel.ClassConnect, "upstream_error"},
		{expired, context.DeadlineExceeded, kernel.ClassTimeout, "upstream_error"},
	} {
		fact := &events.AttemptFact{StartedAt: time.Now()}
		e := s.transportFailure(tc.ctx, fact, nil, tc.err)
		if e.Status != 502 || e.Code != tc.code || fact.Class != tc.class {
			t.Fatalf("transport %v class %s failure %v", tc.err, fact.Class, e)
		}
	}
}

func TestPassthroughOutcomeErrorClassification(t *testing.T) {
	t.Parallel()
	s := surface{kernel: Dependencies{Entry: &kernel.Admission{Now: time.Now}}}
	for _, tc := range []struct {
		status     int
		wantClass  string
		wantStatus int
		wantCode   string
	}{
		{http.StatusUnauthorized, kernel.ClassCredential, http.StatusBadGateway, "upstream_authentication_failed"},
		{http.StatusForbidden, kernel.ClassCredential, http.StatusBadGateway, "upstream_permission_denied"},
		{http.StatusUnprocessableEntity, kernel.ClassUpstreamClient, http.StatusUnprocessableEntity, "upstream_rejected"},
		{http.StatusServiceUnavailable, kernel.ClassUpstreamServer, http.StatusBadGateway, "upstream_unavailable"},
		{http.StatusFound, kernel.ClassProtocol, http.StatusBadGateway, "provider_protocol_error"},
	} {
		fact := &events.AttemptFact{StartedAt: time.Now()}
		s.classify(t.Context(), fact, tc.status, nil, false)
		if fact.Class != tc.wantClass {
			t.Fatalf("status %d classified as %q, want %q", tc.status, fact.Class, tc.wantClass)
		}
		err := outcomeError(fact.Class, tc.status, nil, nil, false)
		if err == nil || err.Status != tc.wantStatus || err.Code != tc.wantCode {
			t.Fatalf("status %d outcomeError = %+v, want %d %s", tc.status, err, tc.wantStatus, tc.wantCode)
		}
	}
}
