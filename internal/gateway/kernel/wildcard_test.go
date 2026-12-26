package kernel

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestWildcardWorkflowModelSteps(t *testing.T) {
	h := newHarness(t, Config{})
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Slug = "team/*"
		route.Targets = route.Targets[:1]
		route.Targets[0].ProviderModel = "*"
		s.Routes[route.Slug] = route
		delete(s.Routes, routeSlug)
	})
	parse := func(model string) *wire.Request {
		t.Helper()
		parsed, err := protocols.Parse(wire.Chat, []byte(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`), "")
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	parsed := parse("team/model-a")
	key := h.rt.keys[fullKey]
	x := newRun(h.gateway.Entry.mintedRequest("", h.rt.Release()), wire.Chat, Principal{actor: "api_key", keyID: key.ID, authority: key}, lineage{},
		initialPlan{model: modelInput{generation: generationCall{parsed: parsed}}})
	if failure := h.gateway.Plan.prepareInference(t.Context(), x, h.gateway.Plan.keyAuthorizer(key)); failure != nil {
		t.Fatal(failure)
	}
	next, err := parsed.WithField("messages", json.RawMessage(`[{"role":"user","content":"continued"}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range []*wire.Request{parsed, next} {
		out := h.gateway.Inference.executeModelStep(t.Context(), x, turn, key)
		if out.Err != nil || out.Completion == nil {
			t.Fatalf("model step failed: %+v", out.Err)
		}
	}
	out := h.gateway.Inference.executeModelStep(t.Context(), x, parse("team/model-b"), key)
	if out.Err == nil || out.Err.Code != "invalid_request" || h.mock.count("a") != 2 {
		t.Fatalf("model change: error=%v, calls=%d", out.Err, h.mock.count("a"))
	}
}

func TestWildcardPrefixRouteInferenceAndAuthorization(t *testing.T) {
	h := newHarness(t, Config{})

	// Capture the upstream model sent to provider A and B.
	var lastModelA, lastModelB string
	h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode upstream request A: %v", err)
		}
		lastModelA = req.Model
		completion(req.Model, "from-wildcard-"+req.Model)(w, r)
	})
	h.mock.set("b", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode upstream request B: %v", err)
		}
		lastModelB = req.Model
		completion(req.Model, "from-exact-"+req.Model)(w, r)
	})

	// Build a snapshot containing:
	// - wildcard route "anthropic/*" targeting provider A with "*" (allow_uncataloged)
	// - exact route "anthropic/claude-sonnet-4-6" targeting provider B with modelB
	snap := h.rt.Release().Snapshot()
	var provA, provB routing.Provider
	for _, p := range snap.Providers() {
		switch p.Name {
		case "a":
			provA = p
		case "b":
			provB = p
		}
	}
	provA.Capabilities = append(provA.Capabilities,
		routing.Capability{Model: "claude-opus-4", Operation: "generation", Surface: "openai", Mode: "unary"},
	)

	wildID := uuid.NewString()
	exactID := uuid.NewString()
	newSnap := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 2, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{provA.ID: provA, provB.ID: provB},
		Routes: map[string]routing.Route{
			"anthropic/*": {
				ID: wildID, Slug: "anthropic/*", Operations: []string{"generation"},
				OverallTimeout: 5000, MaxAttempts: 2, RoutingID: wildID,
				RevisionID: uuid.NewString(), Revision: 1, PublishedAt: time.Now(),
				Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Behavior: routing.Behavior{UncatalogedModels: routing.UncatalogedModelsAllow},
				Targets: []routing.Target{{
					ID: uuid.NewString(), ProviderID: provA.ID, ProviderModel: "*",
					Priority: 0, Weight: 100, Timeout: 2000, RoutingID: uuid.NewString(),
				}},
			},
			"anthropic/claude-sonnet-4-6": {
				ID: exactID, Slug: "anthropic/claude-sonnet-4-6", Operations: []string{"generation"},
				OverallTimeout: 5000, MaxAttempts: 2, RoutingID: exactID,
				RevisionID: uuid.NewString(), Revision: 1, PublishedAt: time.Now(),
				Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{
					ID: uuid.NewString(), ProviderID: provB.ID, ProviderModel: modelB,
					Priority: 0, Weight: 100, Timeout: 2000, RoutingID: uuid.NewString(),
				}},
			},
		},
	}

	creds := map[string][]byte{
		*provA.ActiveCredential: []byte(secretA),
		*provB.ActiveCredential: []byte(secretB),
	}
	rel, err := release.NewRelease(uuid.NewString(), 8, newSnap, creds)
	if err != nil {
		t.Fatalf("NewRelease error = %v", err)
	}
	h.rt.mu.Lock()
	h.rt.release = rel
	const wildcardKey = "olp_wildcard_only_key"
	h.rt.keys[wildcardKey] = authority.Authority{
		ID: uuid.NewString(),
		Policy: authority.KeyPolicy{
			Scopes:        []string{"inference", "models_read"},
			AllowedRoutes: []string{"anthropic/*"},
			ModelLimits: authority.ModelLimits{
				"claude-limited":  {RequestsPerMinute: new(int64(2))},
				"claude-unpriced": {DailyCostLimit: new("1")},
			},
		},
	}
	h.rt.mu.Unlock()

	// 1. Wildcard route resolves concrete suffix onto upstream provider A.
	resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", wildcardKey,
		[]byte(`{"model":"anthropic/claude-opus-4","messages":[{"role":"user","content":"hi"}]}`), nil)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wildcard chat status = %d body = %s", resp.StatusCode, body)
	}
	if lastModelA != "claude-opus-4" {
		t.Fatalf("upstream provider A received model %q, want claude-opus-4", lastModelA)
	}

	// 2. Uncataloged model is also dispatched under allow_uncataloged.
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", wildcardKey,
		[]byte(`{"model":"anthropic/claude-future-5","messages":[{"role":"user","content":"hi"}]}`), nil)
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("uncataloged wildcard chat status = %d body = %s", resp.StatusCode, body)
	}
	if lastModelA != "claude-future-5" {
		t.Fatalf("upstream provider A received model %q, want claude-future-5", lastModelA)
	}

	// The model limit uses the resolved upstream ID. This harness has no
	// limiter, so only the capped model must fail closed before dispatch.
	before := h.mock.count("a")
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", wildcardKey,
		[]byte(`{"model":"anthropic/claude-limited","messages":[{"role":"user","content":"hi"}]}`), nil)
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || h.mock.count("a") != before {
		t.Fatalf("capped wildcard model status = %d, body = %s, upstream calls = %d", resp.StatusCode, body, h.mock.count("a")-before)
	}

	// An unpriced uncataloged candidate cannot satisfy a model budget.
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", wildcardKey,
		[]byte(`{"model":"anthropic/claude-unpriced","messages":[{"role":"user","content":"hi"}]}`), nil)
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || h.mock.count("a") != before {
		t.Fatalf("unpriced model status = %d, body = %s", resp.StatusCode, body)
	}

	// 3. Exact route takes precedence over wildcard route (uses provider B).
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
		[]byte(`{"model":"anthropic/claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`), nil)
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exact override chat status = %d body = %s", resp.StatusCode, body)
	}
	if lastModelB != modelB {
		t.Fatalf("exact override did not hit provider B with %q, got %q", modelB, lastModelB)
	}

	// 4. Key restricted to "anthropic/*" is denied access to exact route "anthropic/claude-sonnet-4-6"
	// because exact route wins resolution and key does not list that exact route.
	resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", wildcardKey,
		[]byte(`{"model":"anthropic/claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`), nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("restricted key on exact override status = %d, want 403 or 404", resp.StatusCode)
	}

	// 5. Literal wildcard slug "anthropic/*" and empty suffix "anthropic/" fail closed.
	for _, badModel := range []string{"anthropic/*", "anthropic/", "anthropic/../secret"} {
		resp = h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"`+badModel+`","messages":[{"role":"user","content":"hi"}]}`), nil)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Errorf("invalid wildcard request %q unexpectedly succeeded", badModel)
		}
	}
}
