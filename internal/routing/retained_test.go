package routing

import (
	"testing"

	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/cache"
)

func TestRetainedResponseDoesNotRequireTheCacheEmbeddingRoute(t *testing.T) {
	t.Parallel()
	snapshot, slug, providers := planningFixture()
	route := snapshot.Routes[slug]
	route.Targets = route.Targets[:1]
	route.Cache = &cache.Policy{Mode: "semantic", EmbeddingRoute: "embed", AllowUnsealedVectors: true}
	snapshot.Routes[slug] = route
	if err := snapshot.Compile(); err == nil {
		t.Fatal("published a semantic cache without an embedding route")
	}
	pinned, err := snapshot.ReadOnly().Historical(snapshot.Providers[providers[0]], route)
	if err != nil {
		t.Fatalf("rebuilding a retained response that bypasses caching: %v", err)
	}
	plan, err := Select(pinned, slug, "generation", "openai", "unary", nil, Options{})
	if err != nil || len(plan.Attempts) != 1 || plan.Attempts[0].TargetID != route.Targets[0].ID {
		t.Fatalf("retained attempt = %+v, error %v", plan.Attempts, err)
	}
}

func TestRetainedAgentRoutePublication(t *testing.T) {
	route := Route{Slug: "agents", Operations: []string{"agent_resource"}, Targets: []Target{{ID: "target", ProviderID: "provider", ProviderModel: "gemini-model"}}}
	snapshot := Snapshot{Providers: map[string]Provider{"provider": {Identity: config.Identity[string]{Kind: "gemini", ProfileID: "gemini-agents", ProfileRevision: "1", Endpoint: "https://generativelanguage.googleapis.com/v1beta", AuthMode: "api_key"}}}}
	if templates, err := snapshot.compileOperations(route); err != nil || len(templates) != 0 {
		t.Fatalf("retained route incorrectly compiled as unary: %v %v", templates, err)
	}
	route.Fidelity = RouteFidelity{Mode: FidelityTransformed}
	if _, err := snapshot.compileOperations(route); err == nil {
		t.Fatal("native resource published on transformed route")
	}
	route.Fidelity = RouteFidelity{Mode: FidelityStrict}
	provider := snapshot.Providers["provider"]
	provider.ProfileID = "gemini-generation"
	snapshot.Providers["provider"] = provider
	if _, err := snapshot.compileOperations(route); err == nil {
		t.Fatal("unqualified provider published")
	}
}
