package models

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

const readSecret = "olp_read_key"

type plainKeys struct {
	bySecret map[string]keyauthority.Authority
}

func (k plainKeys) Authenticate(secret string) (*keyauthority.Authority, error) {
	authority, ok := k.bySecret[secret]
	if !ok {
		return nil, release.ErrInvalidKey
	}
	return &authority, nil
}

func testHandler(t *testing.T) *Handler {
	t.Helper()
	routeID := uuid.NewString()
	credential := uuid.NewString()
	version := 1
	provider := routing.Provider{
		ID: uuid.NewString(), Name: "a", Enabled: true,
		Identity:         config.Identity[string]{Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: "1", Endpoint: "http://127.0.0.1/a/v1", AuthMode: "api_key"},
		ActiveCredential: &credential, RevisionID: uuid.NewString(),
		Capabilities: []routing.Capability{{Model: "model-a", Operation: "generation", Surface: "openai", Mode: "unary"}},
		Slots:        []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: &version}},
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{provider.ID: provider},
		Routes: map[string]routing.Route{"team-chat": {
			ID: routeID, Slug: "team-chat", Operations: []string{"generation"}, OverallTimeout: 5000,
			MaxAttempts: 1, RoutingID: routeID, RevisionID: uuid.NewString(), Revision: 1,
			PublishedAt: time.Now(), Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets: []routing.Target{{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "model-a", Weight: 1, Timeout: 2000, RoutingID: uuid.NewString()}},
		}},
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, time.Now)
	return New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   time.Now,
		Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
			return nil
		},
	})
}

func readRequest(path string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Authorization", "Bearer "+readSecret)
	return r
}

func catalogMux(h *Handler) *http.ServeMux {
	mux := http.NewServeMux()
	wrap := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			slug, ok := modelpath.ParseSlug(r.PathValue("model"))
			if !ok {
				http.NotFound(w, r)
				return
			}
			r.SetPathValue("model", slug)
			next(w, r)
		}
	}
	mux.HandleFunc("GET /v1/models", h.List)
	mux.HandleFunc("GET /v1/models/{model...}", wrap(h.Get))
	mux.HandleFunc("GET /anthropic/v1/models", h.Native)
	mux.HandleFunc("GET /anthropic/v1/models/{model...}", wrap(h.Native))
	mux.HandleFunc("GET /gemini/v1/models", h.Native)
	mux.HandleFunc("GET /gemini/v1/models/{model...}", wrap(h.Native))
	mux.HandleFunc("GET /gemini/v1beta/models", h.Native)
	mux.HandleFunc("GET /gemini/v1beta/models/{model...}", wrap(h.Native))
	return mux
}

func TestListReturnsPublishedModels(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	catalogMux(testHandler(t)).ServeHTTP(recorder, readRequest("/v1/models"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
	}
	var got struct {
		Object string `json:"object"`
		Data   []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Object != "list" || len(got.Data) != 1 || got.Data[0].ID != "team-chat" {
		t.Fatalf("list = %+v", got)
	}
}

func TestGetReturnsPublishedModel(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	catalogMux(testHandler(t)).ServeHTTP(recorder, readRequest("/v1/models/team-chat"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
	}
	var got struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "team-chat" || got.Object != "model" {
		t.Fatalf("model = %+v", got)
	}
}

func TestWildcardModelsDiscoveryAndExpansion(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	cred := uuid.NewString()
	ver := 1
	provider := routing.Provider{
		ID: providerID, Name: "anthropic", Enabled: true,
		Identity:         config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1", Endpoint: "https://api.anthropic.com", AuthMode: "api_key"},
		ActiveCredential: &cred, RevisionID: uuid.NewString(),
		Capabilities: []routing.Capability{
			{Model: "private/example", Operation: "generation", Surface: "openai", Mode: "unary"},
			{Model: "claude-sonnet-4-6", Operation: "generation", Surface: "openai", Mode: "unary"},
			{Model: "claude-opus-4", Operation: "generation", Surface: "openai", Mode: "unary"},
		},
		Slots: []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &cred, CredentialVersion: &ver}},
	}
	wildcardID := uuid.NewString()
	wildcardTargetID := uuid.NewString()
	exactID := uuid.NewString()
	exactTargetID := uuid.NewString()
	now := time.Now()

	buildHandler := func(expose bool, allowedRoutes []string) *Handler {
		snapshot := &routing.Snapshot{
			Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
			Providers:  map[string]routing.Provider{providerID: provider},
			Routes: map[string]routing.Route{
				"anthropic/*": {
					ID: wildcardID, Slug: "anthropic/*", Operations: []string{"generation"}, OverallTimeout: 5000,
					MaxAttempts: 1, RoutingID: wildcardID, RevisionID: uuid.NewString(), Revision: 1,
					PublishedAt: now, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
					ExposeUpstreamModels: expose,
					Targets:              []routing.Target{{ID: wildcardTargetID, ProviderID: providerID, ProviderModel: "*", Weight: 1, Timeout: 2000, RoutingID: wildcardTargetID}},
				},
				"anthropic/claude-opus-4": {
					ID: exactID, Slug: "anthropic/claude-opus-4", Operations: []string{"generation"}, OverallTimeout: 5000,
					MaxAttempts: 1, RoutingID: exactID, RevisionID: uuid.NewString(), Revision: 1,
					PublishedAt: now, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
					Targets: []routing.Target{{ID: exactTargetID, ProviderID: providerID, ProviderModel: "claude-opus-4", Weight: 1, Timeout: 2000, RoutingID: exactTargetID}},
				},
			},
		}
		privateID, privateTarget := uuid.NewString(), uuid.NewString()
		snapshot.Routes["anthropic/private/*"] = routing.Route{
			ID: privateID, Slug: "anthropic/private/*", Operations: []string{"generation"}, OverallTimeout: 5000,
			MaxAttempts: 1, RoutingID: privateID, RevisionID: uuid.NewString(), Revision: 1,
			PublishedAt: now, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			ExposeUpstreamModels: expose,
			Targets:              []routing.Target{{ID: privateTarget, ProviderID: providerID, ProviderModel: "private/*", Weight: 1, Timeout: 2000, RoutingID: privateTarget}},
		}
		rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
		if err != nil {
			t.Fatal(err)
		}
		keys := plainKeys{bySecret: map[string]keyauthority.Authority{
			readSecret: {ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}, AllowedRoutes: allowedRoutes}},
		}}
		gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, time.Now)
		return New(Dependencies{
			Gate:  gate,
			Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
			Now:   time.Now,
			Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
				return nil
			},
		})
	}

	// Without ExposeUpstreamModels, list only published slugs.
	rec := httptest.NewRecorder()
	buildHandler(false, nil).List(rec, readRequest("/v1/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 3 || list.Data[0].ID != "anthropic/*" || list.Data[1].ID != "anthropic/claude-opus-4" {
		t.Fatalf("without expose got %+v", list.Data)
	}

	// With ExposeUpstreamModels: expands claude-sonnet-4-6 without duplicating exact route claude-opus-4.
	rec = httptest.NewRecorder()
	buildHandler(true, nil).List(rec, readRequest("/v1/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	list.Data = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != 5 || list.Data[0].ID != "anthropic/*" || list.Data[1].ID != "anthropic/claude-sonnet-4-6" || list.Data[2].ID != "anthropic/claude-opus-4" {
		t.Fatalf("with expose got %+v", list.Data)
	}

	// Key restricted to allowed_routes: ["anthropic/*"] can get anthropic/claude-sonnet-4-6 and is denied anthropic/claude-opus-4 (exact override).
	h := buildHandler(true, []string{"anthropic/*"})
	mux := catalogMux(h)
	for _, path := range []string{"/v1/models", "/anthropic/v1/models", "/gemini/v1beta/models"} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "anthropic/claude-sonnet-4-6") || strings.Contains(rec.Body.String(), "anthropic/private/") {
			t.Errorf("%s returned an unexpected catalog for the broad wildcard grant: %s", path, rec.Body)
		}
	}

	for _, tc := range []struct {
		name   string
		path   string
		wantID string
		gemini bool
	}{
		{"openai slash", "/v1/models/anthropic/claude-sonnet-4-6", "anthropic/claude-sonnet-4-6", false},
		{"openai encoded slash", "/v1/models/anthropic%2Fclaude-sonnet-4-6", "anthropic/claude-sonnet-4-6", false},
		{"anthropic slash", "/anthropic/v1/models/anthropic/claude-sonnet-4-6", "anthropic/claude-sonnet-4-6", false},
		{"gemini v1 slash", "/gemini/v1/models/anthropic/claude-sonnet-4-6", "models/anthropic/claude-sonnet-4-6", true},
		{"gemini v1beta slash", "/gemini/v1beta/models/anthropic/claude-sonnet-4-6", "models/anthropic/claude-sonnet-4-6", true},
		{"openai wildcard", "/v1/models/anthropic/*", "anthropic/*", false},
		{"openai encoded wildcard", "/v1/models/anthropic%2F*", "anthropic/*", false},
		{"anthropic wildcard", "/anthropic/v1/models/anthropic/*", "anthropic/*", false},
		{"anthropic encoded wildcard", "/anthropic/v1/models/anthropic%2F*", "anthropic/*", false},
		{"gemini v1 wildcard", "/gemini/v1/models/anthropic/*", "models/anthropic/*", true},
		{"gemini v1 encoded wildcard", "/gemini/v1/models/anthropic%2F*", "models/anthropic/*", true},
		{"gemini v1beta wildcard", "/gemini/v1beta/models/anthropic/*", "models/anthropic/*", true},
		{"gemini v1beta encoded wildcard", "/gemini/v1beta/models/anthropic%2F*", "models/anthropic/*", true},
	} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(tc.path))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body %s", tc.name, rec.Code, rec.Body)
		}
		if tc.gemini {
			var single struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil || single.Name != tc.wantID {
				t.Fatalf("%s: single model = %+v, err = %v", tc.name, single, err)
			}
			continue
		}
		var single struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil || single.ID != tc.wantID {
			t.Fatalf("%s: single model = %+v, err = %v", tc.name, single, err)
		}
	}

	for _, path := range []string{
		"/v1/models/anthropic/claude-opus-4",
		"/v1/models/anthropic/private/*",
		"/v1/models/anthropic%2Fprivate%2F*",
		"/anthropic/v1/models/anthropic/private/*",
		"/gemini/v1/models/anthropic/private/*",
		"/gemini/v1beta/models/anthropic/private/*",
		"/v1/models/unknown/*",
		"/v1/models/anthropic/unknown/*",
		"/anthropic/v1/models/unknown/*",
		"/gemini/v1/models/unknown/*",
		"/gemini/v1beta/models/unknown/*",
	} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d (%s)", path, rec.Code, rec.Body)
		}
	}

	// Unrestricted key can retrieve multi-slash slugs and nested wildcard slugs through http.ServeMux.
	fullMux := catalogMux(buildHandler(true, nil))
	for _, tc := range []struct {
		path   string
		wantID string
		gemini bool
	}{
		{"/v1/models/anthropic/private/example", "anthropic/private/example", false},
		{"/anthropic/v1/models/anthropic/private/example", "anthropic/private/example", false},
		{"/gemini/v1beta/models/anthropic/private/example", "models/anthropic/private/example", true},
		{"/v1/models/anthropic/private/*", "anthropic/private/*", false},
		{"/v1/models/anthropic%2Fprivate%2F*", "anthropic/private/*", false},
		{"/anthropic/v1/models/anthropic/private/*", "anthropic/private/*", false},
		{"/gemini/v1/models/anthropic/private/*", "models/anthropic/private/*", true},
		{"/gemini/v1beta/models/anthropic/private/*", "models/anthropic/private/*", true},
	} {
		rec = httptest.NewRecorder()
		fullMux.ServeHTTP(rec, readRequest(tc.path))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body %s", tc.path, rec.Code, rec.Body)
		}
		if tc.gemini {
			var single struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil || single.Name != tc.wantID {
				t.Fatalf("%s: single model = %+v, err = %v", tc.path, single, err)
			}
			continue
		}
		var single struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil || single.ID != tc.wantID {
			t.Fatalf("%s: single model = %+v, err = %v", tc.path, single, err)
		}
	}
}

func TestNativeListUsesAnthropicEnvelope(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	catalogMux(testHandler(t)).ServeHTTP(recorder, readRequest("/anthropic/v1/models"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
	}
	var got struct {
		HasMore bool `json:"has_more"`
		Data    []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Data) != 1 || got.Data[0].ID != "team-chat" || got.Data[0].Type != "model" {
		t.Fatalf("native list = %+v", got)
	}
}

func TestGetUnknownModelIsNotFound(t *testing.T) {
	t.Parallel()
	mux := catalogMux(testHandler(t))
	for _, path := range []string{
		"/v1/models/nope",
		"/v1/models/anthropic/nope",
		"/v1/models/anthropic%2F..%2Fsecret",
		"/v1/models/anthropic%2F%2Fnope",
		"/v1/models/team-chat/",
	} {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, readRequest(path))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, body %s", path, recorder.Code, recorder.Body)
		}
	}
}

func TestListRequiresAKey(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	testHandler(t).List(recorder, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
	}
}

func TestListAndNativeRespectProjectScopeAndPrecomputedCapabilities(t *testing.T) {
	t.Parallel()
	allowedProject := uuid.NewString()
	deniedProject := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	now := time.Unix(1700000000, 0)
	rawMeta := json.RawMessage(`{"context_length":64000,"max_output_tokens":4096,"input_modalities":["text"],"output_modalities":["text"],"supported_parameters":["temperature","tools"]}`)

	provider := routing.Provider{
		ID:               uuid.NewString(),
		Name:             "primary",
		Enabled:          true,
		RevisionID:       uuid.NewString(),
		ActiveCredential: &credID,
		Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
		Options:          config.Options[string]{VendorID: "openai", Models: map[string]json.RawMessage{"model-a": rawMeta}},
		Capabilities: []routing.Capability{
			{Model: "model-a", Operation: "generation", Surface: "openai", Mode: "unary", ToolCalls: true},
			{Model: "model-a", Operation: "generation", Surface: "anthropic", Mode: "unary", ToolCalls: true},
			{Model: "model-a", Operation: "generation", Surface: "gemini", Mode: "unary", ToolCalls: true},
		},
		Slots: []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credID, CredentialVersion: &version}},
	}
	routes := map[string]routing.Route{}
	for _, spec := range []struct {
		slug      string
		projectID string
	}{
		{"zebra-chat", allowedProject},
		{"alpha-chat", allowedProject},
		{"secret-chat", deniedProject},
	} {
		rid := uuid.NewString()
		tid := uuid.NewString()
		pid := spec.projectID
		routes[spec.slug] = routing.Route{
			ID: rid, Slug: spec.slug, RoutingID: rid, RevisionID: uuid.NewString(), Revision: 1,
			PublishedAt: now, Operations: []string{"generation"}, OverallTimeout: 5000, MaxAttempts: 1,
			ProjectID: &pid, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets: []routing.Target{{ID: tid, RoutingID: tid, ProviderID: provider.ID, ProviderModel: "model-a", Weight: 1, Timeout: 2000}},
		}
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]routing.Provider{provider.ID: provider},
		Routes:     routes,
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), ProjectID: &allowedProject, Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, func() time.Time { return now })
	handler := New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   func() time.Time { return now },
		Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
			return nil
		},
	})

	wantCaps := routing.EffectiveCapabilities(rel.Snapshot(), rel.Snapshot().Route("alpha-chat"))

	// OpenAI list
	rec := httptest.NewRecorder()
	handler.List(rec, readRequest("/v1/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("openai status = %d, body = %s", rec.Code, rec.Body)
	}
	var openAI openAIModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &openAI); err != nil {
		t.Fatal(err)
	}
	if len(openAI.Data) != 2 || openAI.Data[0].ID != "alpha-chat" || openAI.Data[1].ID != "zebra-chat" {
		t.Fatalf("openai list = %+v", openAI.Data)
	}
	if !reflect.DeepEqual(openAI.Data[0].Capabilities.RouteCapabilities, wantCaps) {
		t.Fatalf("openai capabilities = %+v, want %+v", openAI.Data[0].Capabilities.RouteCapabilities, wantCaps)
	}

	// Anthropic native list
	rec = httptest.NewRecorder()
	handler.Native(rec, readRequest("/anthropic/v1/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("anthropic status = %d, body = %s", rec.Code, rec.Body)
	}
	var anthropic anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &anthropic); err != nil {
		t.Fatal(err)
	}
	if len(anthropic.Data) != 2 || anthropic.Data[0].ID != "alpha-chat" || anthropic.Data[1].ID != "zebra-chat" ||
		anthropic.FirstID == nil || *anthropic.FirstID != "alpha-chat" || anthropic.LastID == nil || *anthropic.LastID != "zebra-chat" {
		t.Fatalf("anthropic list = %+v", anthropic)
	}
	if !reflect.DeepEqual(anthropic.Data[0].Capabilities.RouteCapabilities, wantCaps) {
		t.Fatalf("anthropic capabilities = %+v, want %+v", anthropic.Data[0].Capabilities.RouteCapabilities, wantCaps)
	}

	// Gemini native list
	rec = httptest.NewRecorder()
	handler.Native(rec, readRequest("/gemini/v1/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini status = %d, body = %s", rec.Code, rec.Body)
	}
	var gemini geminiModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &gemini); err != nil {
		t.Fatal(err)
	}
	if len(gemini.Models) != 2 || gemini.Models[0].Name != "models/alpha-chat" || gemini.Models[1].Name != "models/zebra-chat" {
		t.Fatalf("gemini list = %+v", gemini)
	}
	if !reflect.DeepEqual(gemini.Models[0].Capabilities.RouteCapabilities, wantCaps) {
		t.Fatalf("gemini capabilities = %+v, want %+v", gemini.Models[0].Capabilities.RouteCapabilities, wantCaps)
	}
}

func TestListSkipsCloningUnauthorizedRoutes(t *testing.T) {
	allowedProject := uuid.NewString()
	deniedProject := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	now := time.Unix(1700000000, 0)
	provider := routing.Provider{
		ID: uuid.NewString(), Name: "primary", Enabled: true, RevisionID: uuid.NewString(), ActiveCredential: &credID,
		Identity:     config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
		Options:      config.Options[string]{VendorID: "openai"},
		Capabilities: []routing.Capability{{Model: "model-a", Operation: "generation", Surface: "openai", Mode: "unary"}},
		Slots:        []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credID, CredentialVersion: &version}},
	}
	routes := make(map[string]routing.Route, 50)
	for i := range 50 {
		rid := uuid.NewString()
		tid := uuid.NewString()
		pid := deniedProject
		routes[fmt.Sprintf("denied-%03d", i)] = routing.Route{
			ID: rid, Slug: fmt.Sprintf("denied-%03d", i), RoutingID: rid, RevisionID: uuid.NewString(), Revision: 1,
			PublishedAt: now, Operations: []string{"generation"}, OverallTimeout: 5000, MaxAttempts: 1,
			ProjectID: &pid, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets: []routing.Target{{ID: tid, RoutingID: tid, ProviderID: provider.ID, ProviderModel: "model-a", Weight: 1, Timeout: 2000}},
		}
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]routing.Provider{provider.ID: provider},
		Routes:     routes,
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), ProjectID: &allowedProject, Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, func() time.Time { return now })
	handler := New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   func() time.Time { return now },
		Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
			return nil
		},
	})
	req := readRequest("/v1/models")
	allocs := testing.AllocsPerRun(20, func() {
		rec := httptest.NewRecorder()
		handler.List(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	})
	// Previously each unauthorized route called Route(slug) which deep-cloned Operations, Targets,
	// ProjectID, Behavior, etc. (~4+ allocs per route -> >200 allocs for 50 routes).
	// With LookupRoute + ProjectID only, 50 unauthorized routes should stay well below 150 allocs total.
	if allocs > 150 {
		t.Fatalf("Handler.List allocated %.0f times for 50 unauthorized routes; expected LookupRoute without full route cloning", allocs)
	}
}

func buildPaginationHandler(t *testing.T, routeCount int, withMetadata bool, onWorkflow func(slug string)) *Handler {
	t.Helper()
	credID := uuid.NewString()
	version := 1
	now := time.Unix(1700000000, 0)
	modelsMeta := map[string]json.RawMessage{}
	if withMetadata {
		modelsMeta["model-a"] = json.RawMessage(`{"context_length":128000,"max_output_tokens":8192,"input_modalities":["text"],"output_modalities":["text"]}`)
	}
	provider := routing.Provider{
		ID:               uuid.NewString(),
		Name:             "primary",
		Enabled:          true,
		RevisionID:       uuid.NewString(),
		ActiveCredential: &credID,
		Identity:         config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
		Options:          config.Options[string]{VendorID: "openai", Models: modelsMeta},
		Capabilities: []routing.Capability{
			{Model: "model-a", Operation: "generation", Surface: "openai", Mode: "unary"},
			{Model: "model-a", Operation: "generation", Surface: "anthropic", Mode: "unary"},
			{Model: "model-a", Operation: "generation", Surface: "gemini", Mode: "unary"},
		},
		Slots: []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credID, CredentialVersion: &version}},
	}
	routes := make(map[string]routing.Route, routeCount)
	for i := range routeCount {
		rid := uuid.NewString()
		tid := uuid.NewString()
		slug := fmt.Sprintf("model-%03d", i)
		routes[slug] = routing.Route{
			ID: rid, Slug: slug, RoutingID: rid, RevisionID: uuid.NewString(), Revision: i + 1,
			PublishedAt: now, Operations: []string{"generation"}, OverallTimeout: 5000, MaxAttempts: 1,
			Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets:  []routing.Target{{ID: tid, RoutingID: tid, ProviderID: provider.ID, ProviderModel: "model-a", Weight: 1, Timeout: 2000}},
		}
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]routing.Provider{provider.ID: provider},
		Routes:     routes,
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, func() time.Time { return now })
	return New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   func() time.Time { return now },
		Workflow: func(_ context.Context, _ *release.Release, _ keyauthority.Authority, route routing.Route, _ string) *routing.WorkflowCapability {
			if onWorkflow != nil {
				onWorkflow(route.Slug)
			}
			return nil
		},
	})
}

func TestAnthropicPaginationForwardBackwardAndDefaults(t *testing.T) {
	t.Parallel()
	mux := catalogMux(buildPaginationHandler(t, 25, false, nil))

	// Default limit is 20.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/anthropic/v1/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("default status = %d, body = %s", rec.Code, rec.Body)
	}
	var page anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 20 || !page.HasMore || page.FirstID == nil || *page.FirstID != "model-000" || page.LastID == nil || *page.LastID != "model-019" {
		t.Fatalf("default page = %+v", page)
	}

	// Walk all 25 models forward with limit=7.
	var seen []string
	afterID := ""
	for {
		path := "/anthropic/v1/models?limit=7"
		if afterID != "" {
			path += "&after_id=" + url.QueryEscape(afterID)
		}
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusOK {
			t.Fatalf("forward %s status = %d, body = %s", path, rec.Code, rec.Body)
		}
		var got anthropicModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Data) == 0 {
			t.Fatalf("unexpected empty page for %s", path)
		}
		if got.FirstID == nil || *got.FirstID != got.Data[0].ID || got.LastID == nil || *got.LastID != got.Data[len(got.Data)-1].ID {
			t.Fatalf("cursor mismatch on %s: %+v", path, got)
		}
		for _, item := range got.Data {
			seen = append(seen, item.ID)
		}
		if !got.HasMore {
			break
		}
		afterID = *got.LastID
	}
	if len(seen) != 25 || seen[0] != "model-000" || seen[24] != "model-024" {
		t.Fatalf("forward walk collected %d items: %v", len(seen), seen)
	}

	// Empty page after the last item.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/anthropic/v1/models?limit=5&after_id=model-024"))
	if rec.Code != http.StatusOK {
		t.Fatalf("after last status = %d, body = %s", rec.Code, rec.Body)
	}
	var emptyPage anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &emptyPage); err != nil {
		t.Fatal(err)
	}
	if len(emptyPage.Data) != 0 || emptyPage.HasMore || emptyPage.FirstID != nil || emptyPage.LastID != nil {
		t.Fatalf("empty page after last = %+v", emptyPage)
	}

	// Backward pagination with before_id preserves forward order within each page.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/anthropic/v1/models?limit=3&before_id=model-005"))
	if rec.Code != http.StatusOK {
		t.Fatalf("before_id status = %d, body = %s", rec.Code, rec.Body)
	}
	var back anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Data) != 3 || back.Data[0].ID != "model-002" || back.Data[1].ID != "model-003" || back.Data[2].ID != "model-004" ||
		!back.HasMore || back.FirstID == nil || *back.FirstID != "model-002" || back.LastID == nil || *back.LastID != "model-004" {
		t.Fatalf("backward page = %+v", back)
	}

	// Second backward page hits the beginning with partial slice and has_more=false.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/anthropic/v1/models?limit=3&before_id=model-002"))
	if rec.Code != http.StatusOK {
		t.Fatalf("before_id partial status = %d, body = %s", rec.Code, rec.Body)
	}
	var backStart anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &backStart); err != nil {
		t.Fatal(err)
	}
	if len(backStart.Data) != 2 || backStart.Data[0].ID != "model-000" || backStart.Data[1].ID != "model-001" ||
		backStart.HasMore || backStart.FirstID == nil || *backStart.FirstID != "model-000" || backStart.LastID == nil || *backStart.LastID != "model-001" {
		t.Fatalf("backward start page = %+v", backStart)
	}

	// Empty page before the first item.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/anthropic/v1/models?limit=3&before_id=model-000"))
	if rec.Code != http.StatusOK {
		t.Fatalf("before first status = %d, body = %s", rec.Code, rec.Body)
	}
	var emptyBefore anthropicModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &emptyBefore); err != nil {
		t.Fatal(err)
	}
	if len(emptyBefore.Data) != 0 || emptyBefore.HasMore || emptyBefore.FirstID != nil || emptyBefore.LastID != nil {
		t.Fatalf("empty page before first = %+v", emptyBefore)
	}
}

func TestAnthropicPaginationInvalidQueries(t *testing.T) {
	t.Parallel()
	mux := catalogMux(buildPaginationHandler(t, 5, false, nil))

	for _, path := range []string{
		"/anthropic/v1/models?before_id=model-003&after_id=model-001",
		"/anthropic/v1/models?limit=0",
		"/anthropic/v1/models?limit=-1",
		"/anthropic/v1/models?limit=1001",
		"/anthropic/v1/models?limit=abc",
		"/anthropic/v1/models?after_id=does-not-exist",
		"/anthropic/v1/models?before_id=does-not-exist",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400, body = %s", path, rec.Code, rec.Body)
		}
		var env struct {
			Type  string `json:"type"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: invalid json %s: %v", path, rec.Body, err)
		}
		if env.Type != "error" || env.Error.Type != "invalid_request_error" || env.Error.Message == "" {
			t.Fatalf("%s: unexpected anthropic error envelope: %+v", path, env)
		}
	}
}

func TestGeminiPaginationAndDefaults(t *testing.T) {
	t.Parallel()
	mux := catalogMux(buildPaginationHandler(t, 60, true, nil))

	// Default pageSize is 50 on both v1 and v1beta.
	for _, basePath := range []string{"/gemini/v1/models", "/gemini/v1beta/models"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(basePath))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s default status = %d, body = %s", basePath, rec.Code, rec.Body)
		}
		var firstPage geminiModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &firstPage); err != nil {
			t.Fatal(err)
		}
		if len(firstPage.Models) != 50 || firstPage.NextPageToken == "" {
			t.Fatalf("%s default page len=%d nextPageToken=%q", basePath, len(firstPage.Models), firstPage.NextPageToken)
		}

		// Walk entire catalog with pageSize=17 without duplicates or skips.
		var seen []string
		token := ""
		for {
			path := basePath + "?pageSize=17"
			if token != "" {
				path += "&pageToken=" + url.QueryEscape(token)
			}
			rec = httptest.NewRecorder()
			mux.ServeHTTP(rec, readRequest(path))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status = %d, body = %s", path, rec.Code, rec.Body)
			}
			var got geminiModelList
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			for _, m := range got.Models {
				seen = append(seen, m.Name)
			}
			if got.NextPageToken == "" {
				// Final page must omit nextPageToken key from JSON.
				var raw map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
					t.Fatal(err)
				}
				if _, exists := raw["nextPageToken"]; exists {
					t.Fatalf("%s final page must omit nextPageToken, got %s", path, rec.Body)
				}
				break
			}
			token = got.NextPageToken
		}
		if len(seen) != 60 || seen[0] != "models/model-000" || seen[59] != "models/model-059" {
			t.Fatalf("%s walked %d models: first=%v last=%v", basePath, len(seen), seen[0], seen[len(seen)-1])
		}
	}

	// Stateless cursor survives a concurrent snapshot reload removing the cursor model:
	// passing an encoded ID that falls between model-009 and model-010 resumes cleanly at model-010.
	removedToken := base64.RawURLEncoding.EncodeToString([]byte("model-009-removed"))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/gemini/v1/models?pageSize=2&pageToken="+url.QueryEscape(removedToken)))
	if rec.Code != http.StatusOK {
		t.Fatalf("removed cursor status = %d, body = %s", rec.Code, rec.Body)
	}
	var resumed geminiModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &resumed); err != nil {
		t.Fatal(err)
	}
	if len(resumed.Models) != 2 || resumed.Models[0].Name != "models/model-010" || resumed.Models[1].Name != "models/model-011" {
		t.Fatalf("resumed page = %+v", resumed)
	}
}

func TestGeminiPaginationInvalidQueries(t *testing.T) {
	t.Parallel()
	mux := catalogMux(buildPaginationHandler(t, 5, false, nil))

	nonUTF8Token := base64.RawURLEncoding.EncodeToString([]byte{0xff, 0xfe})
	controlToken := base64.RawURLEncoding.EncodeToString([]byte("model\n001"))

	for _, basePath := range []string{"/gemini/v1/models", "/gemini/v1beta/models"} {
		for _, query := range []string{
			"pageSize=0",
			"pageSize=-5",
			"pageSize=1001",
			"pageSize=abc",
			"pageToken=!!!not-base64!!!",
			"pageToken====",
			"pageToken=" + url.QueryEscape(nonUTF8Token),
			"pageToken=" + url.QueryEscape(controlToken),
		} {
			path := basePath + "?" + query
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, readRequest(path))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d, want 400, body = %s", path, rec.Code, rec.Body)
			}
			var env struct {
				Error struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
					Status  string `json:"status"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("%s: invalid json %s: %v", path, rec.Body, err)
			}
			if env.Error.Code != http.StatusBadRequest || env.Error.Status != "INVALID_ARGUMENT" || env.Error.Message == "" {
				t.Fatalf("%s: unexpected gemini error envelope: %+v", path, env)
			}
		}
	}
}

func TestWildcardExpansionAcrossPageBoundaries(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	cred := uuid.NewString()
	ver := 1
	now := time.Unix(1700000000, 0)
	provider := routing.Provider{
		ID: providerID, Name: "anthropic", Enabled: true,
		Identity:         config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1", Endpoint: "https://api.anthropic.com", AuthMode: "api_key"},
		ActiveCredential: &cred, RevisionID: uuid.NewString(),
		Capabilities: []routing.Capability{
			{Model: "claude-haiku-4", Operation: "generation", Surface: "anthropic", Mode: "unary"},
			{Model: "claude-opus-4", Operation: "generation", Surface: "anthropic", Mode: "unary"},
			{Model: "claude-sonnet-4", Operation: "generation", Surface: "anthropic", Mode: "unary"},
		},
		Slots: []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &cred, CredentialVersion: &ver}},
	}
	wildcardID, exactID := uuid.NewString(), uuid.NewString()
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]routing.Provider{providerID: provider},
		Routes: map[string]routing.Route{
			"anthropic/*": {
				ID: wildcardID, Slug: "anthropic/*", Operations: []string{"generation"}, OverallTimeout: 5000,
				MaxAttempts: 1, RoutingID: wildcardID, RevisionID: uuid.NewString(), Revision: 2,
				PublishedAt: now, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				ExposeUpstreamModels: true,
				Targets:              []routing.Target{{ID: uuid.NewString(), ProviderID: providerID, ProviderModel: "*", Weight: 1, Timeout: 2000, RoutingID: uuid.NewString()}},
			},
			"anthropic/claude-opus-4": {
				ID: exactID, Slug: "anthropic/claude-opus-4", Operations: []string{"generation"}, OverallTimeout: 5000,
				MaxAttempts: 1, RoutingID: exactID, RevisionID: uuid.NewString(), Revision: 3,
				PublishedAt: now, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{ID: uuid.NewString(), ProviderID: providerID, ProviderModel: "claude-opus-4", Weight: 1, Timeout: 2000, RoutingID: uuid.NewString()}},
			},
		},
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, func() time.Time { return now })
	mux := catalogMux(New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   func() time.Time { return now },
		Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
			return nil
		},
	}))

	wantOrder := []string{
		"anthropic/*",
		"anthropic/claude-haiku-4",
		"anthropic/claude-opus-4",
		"anthropic/claude-sonnet-4",
	}

	// Anthropic forward walk with limit=2 splits wildcard expansions across pages.
	var gotAnthropic []string
	afterID := ""
	for {
		path := "/anthropic/v1/models?limit=2"
		if afterID != "" {
			path += "&after_id=" + url.QueryEscape(afterID)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", path, rec.Code, rec.Body)
		}
		var page anthropicModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Data {
			gotAnthropic = append(gotAnthropic, item.ID)
		}
		if !page.HasMore {
			break
		}
		afterID = *page.LastID
	}
	if !reflect.DeepEqual(gotAnthropic, wantOrder) {
		t.Fatalf("anthropic wildcard walk = %v, want %v", gotAnthropic, wantOrder)
	}

	// Gemini forward walk with pageSize=2 splits wildcard expansions across pages.
	var gotGemini []string
	token := ""
	for {
		path := "/gemini/v1beta/models?pageSize=2"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", path, rec.Code, rec.Body)
		}
		var page geminiModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Models {
			gotGemini = append(gotGemini, strings.TrimPrefix(item.Name, "models/"))
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	if !reflect.DeepEqual(gotGemini, wantOrder) {
		t.Fatalf("gemini wildcard walk = %v, want %v", gotGemini, wantOrder)
	}
}

func TestGeminiModelMetadataFieldsAndOmission(t *testing.T) {
	t.Parallel()
	credID := uuid.NewString()
	ver := 1
	now := time.Unix(1700000000, 0)
	provider := routing.Provider{
		ID:               uuid.NewString(),
		Name:             "primary",
		Enabled:          true,
		RevisionID:       uuid.NewString(),
		ActiveCredential: &credID,
		Identity:         config.Identity[string]{Kind: "gemini", ProfileID: "gemini-generation", ProfileRevision: "1"},
		Options: config.Options[string]{
			VendorID: "google",
			Models: map[string]json.RawMessage{
				"known-model":   json.RawMessage(`{"context_length":1048576,"max_output_tokens":65536,"input_modalities":["text"],"output_modalities":["text"]}`),
				"unknown-model": json.RawMessage(`{"input_modalities":["text"],"output_modalities":["text"]}`),
			},
		},
		Capabilities: []routing.Capability{
			{Model: "known-model", Operation: "generation", Surface: "gemini", Mode: "unary"},
			{Model: "unknown-model", Operation: "generation", Surface: "gemini", Mode: "unary"},
		},
		Slots: []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credID, CredentialVersion: &ver}},
	}
	knownID, unknownID := uuid.NewString(), uuid.NewString()
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]routing.Provider{provider.ID: provider},
		Routes: map[string]routing.Route{
			"known-route": {
				ID: knownID, Slug: "known-route", RoutingID: knownID, RevisionID: "rev-known", Revision: 4,
				PublishedAt: now, Operations: []string{"generation"}, OverallTimeout: 5000, MaxAttempts: 1,
				Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets:  []routing.Target{{ID: uuid.NewString(), RoutingID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "known-model", Weight: 1, Timeout: 2000}},
			},
			"unknown-route": {
				ID: unknownID, Slug: "unknown-route", RoutingID: unknownID, RevisionID: "", Revision: 0,
				PublishedAt: now, Operations: []string{"generation"}, OverallTimeout: 5000, MaxAttempts: 1,
				Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets:  []routing.Target{{ID: uuid.NewString(), RoutingID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "unknown-model", Weight: 1, Timeout: 2000}},
			},
		},
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := plainKeys{bySecret: map[string]keyauthority.Authority{
		readSecret: {ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}},
	}}
	gate := ingress.NewGate(keys, concurrency.NewPool(1), nil, 0, func() time.Time { return now })
	mux := catalogMux(New(Dependencies{
		Gate:  gate,
		Begin: func(http.ResponseWriter, *http.Request) *release.Release { return rel },
		Now:   func() time.Time { return now },
		Workflow: func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability {
			return nil
		},
	}))

	// Check single get for known limits and version.
	for _, path := range []string{"/gemini/v1/models/known-route", "/gemini/v1beta/models/known-route"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, readRequest(path))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", path, rec.Code, rec.Body)
		}
		var got geminiModel
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Version != "4" || got.InputTokenLimit == nil || *got.InputTokenLimit != 1048576 || got.OutputTokenLimit == nil || *got.OutputTokenLimit != 65536 {
			t.Fatalf("%s model = %+v", path, got)
		}
	}

	// Check single get for unknown limits omits inputTokenLimit, outputTokenLimit, and version.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/gemini/v1beta/models/unknown-route"))
	if rec.Code != http.StatusOK {
		t.Fatalf("unknown-route status = %d, body = %s", rec.Code, rec.Body)
	}
	var rawUnknown map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &rawUnknown); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"inputTokenLimit", "outputTokenLimit", "version"} {
		if _, exists := rawUnknown[field]; exists {
			t.Fatalf("unknown-route must omit %s, got %s", field, rec.Body)
		}
	}

	// Check list response preserves both known and omitted fields.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/gemini/v1beta/models"))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", rec.Code, rec.Body)
	}
	var rawList struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rawList); err != nil {
		t.Fatal(err)
	}
	if len(rawList.Models) != 2 {
		t.Fatalf("list len = %d, body = %s", len(rawList.Models), rec.Body)
	}
	if string(rawList.Models[0]["inputTokenLimit"]) != "1048576" || string(rawList.Models[0]["outputTokenLimit"]) != "65536" || string(rawList.Models[0]["version"]) != `"4"` {
		t.Fatalf("known list entry = %v", rawList.Models[0])
	}
	for _, field := range []string{"inputTokenLimit", "outputTokenLimit", "version"} {
		if _, exists := rawList.Models[1][field]; exists {
			t.Fatalf("unknown list entry must omit %s, got %v", field, rawList.Models[1])
		}
	}
}

func TestNativePaginationProjectsOnlySelectedPage(t *testing.T) {
	t.Parallel()
	var projected []string
	handler := buildPaginationHandler(t, 40, true, func(slug string) {
		projected = append(projected, slug)
	})
	mux := catalogMux(handler)

	// Anthropic page of 3 should only compute capabilities/workflow for those 3 models.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/anthropic/v1/models?limit=3&after_id=model-009"))
	if rec.Code != http.StatusOK {
		t.Fatalf("anthropic status = %d, body = %s", rec.Code, rec.Body)
	}
	want := []string{"model-010", "model-011", "model-012"}
	if !reflect.DeepEqual(projected, want) {
		t.Fatalf("anthropic projected = %v, want %v", projected, want)
	}

	// Gemini page of 2 should only compute capabilities/workflow for those 2 models.
	projected = nil
	token := base64.RawURLEncoding.EncodeToString([]byte("model-019"))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, readRequest("/gemini/v1/models?pageSize=2&pageToken="+url.QueryEscape(token)))
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini status = %d, body = %s", rec.Code, rec.Body)
	}
	wantGemini := []string{"model-020", "model-021"}
	if !reflect.DeepEqual(projected, wantGemini) {
		t.Fatalf("gemini projected = %v, want %v", projected, wantGemini)
	}
}

func TestVisibleRouteSlugs(t *testing.T) {
	t.Parallel()
	a, b := "team-a", "team-b"
	now := time.Unix(1700000000, 0)
	view := (&routing.Snapshot{Routes: map[string]routing.Route{
		"global": {Slug: "global"},
		"team/*": {Slug: "team/*", ProjectID: &a},
		"z":      {Slug: "z", ProjectID: &a},
		"a":      {Slug: "a", ProjectID: &a},
		"hidden": {Slug: "hidden", ProjectID: &b},
	}}).ReadOnly()
	key := keyauthority.Authority{ProjectID: &a, Policy: keyauthority.KeyPolicy{Scopes: []string{"models_read"}}}
	check := func(want ...string) {
		t.Helper()
		got := slices.Collect(visibleRouteSlugs(view, key, now))
		if !slices.Equal(got, want) {
			t.Fatalf("visible routes = %v, want %v", got, want)
		}
	}
	check("a", "team/*", "z")
	key.ProjectID = nil
	check("global")
	key.ProjectID = &a
	key.Policy.AllowedRoutes = []string{"z", "hidden", "global", "team/secret", "missing", "z"}
	check("z")
	key.Policy.AllowedRouteGroups = []string{"g"}
	if err := key.BindRouteGroups(keyauthority.RouteGroups{"g": {"a", "z", "hidden"}}); err != nil {
		t.Fatal(err)
	}
	check("a", "z")
	key.Policy.AllowedRoutes = nil
	if err := key.BindRouteGroups(nil); err != nil {
		t.Fatal(err)
	}
	check()
	key.Policy.AllowedRouteGroups = nil
	key.ExpiresAt = &now
	check()
	key.ExpiresAt = nil
	key.PausedAt = &now
	check()
	key.PausedAt = nil
	key.RevokedAt = &now
	check()
	key.RevokedAt = nil
	key.Policy.Scopes = []string{"inference"}
	check()
}
