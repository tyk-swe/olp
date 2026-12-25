package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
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

func TestListReturnsPublishedModels(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	testHandler(t).List(recorder, readRequest("/v1/models"))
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
	r := readRequest("/v1/models/team-chat")
	r.SetPathValue("model", "team-chat")
	testHandler(t).Get(recorder, r)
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
	for _, path := range []string{"/v1/models", "/anthropic/v1/models", "/gemini/v1beta/models"} {
		rec = httptest.NewRecorder()
		if path == "/v1/models" {
			h.List(rec, readRequest(path))
		} else {
			h.Native(rec, readRequest(path))
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "anthropic/claude-sonnet-4-6") || strings.Contains(rec.Body.String(), "anthropic/private/") {
			t.Errorf("%s returned an unexpected catalog for the broad wildcard grant: %s", path, rec.Body)
		}
	}

	rec = httptest.NewRecorder()
	req := readRequest("/v1/models/anthropic/claude-sonnet-4-6")
	req.SetPathValue("model", "anthropic/claude-sonnet-4-6")
	h.Get(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("restricted key get wildcard model status = %d, body %s", rec.Code, rec.Body)
	}
	var single struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &single); err != nil || single.ID != "anthropic/claude-sonnet-4-6" {
		t.Fatalf("single model = %+v, err = %v", single, err)
	}

	rec = httptest.NewRecorder()
	req = readRequest("/v1/models/anthropic/claude-opus-4")
	req.SetPathValue("model", "anthropic/claude-opus-4")
	h.Get(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unauthorized exact route override, got %d", rec.Code)
	}
}

func TestNativeListUsesAnthropicEnvelope(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	testHandler(t).Native(recorder, readRequest("/anthropic/v1/models"))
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
	recorder := httptest.NewRecorder()
	r := readRequest("/v1/models/nope")
	r.SetPathValue("model", "nope")
	testHandler(t).Get(recorder, r)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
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
