package routing

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors/config"
)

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

func TestDecodeReleasePinRequiresMatchingConcreteModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		slug, pattern, model string
		want                 bool
	}{
		{"video", "model-a", "model-a", true},
		{"video", "model-a", "model-b", false},
		{"video", "*", "model-a", false},
		{"video/*", "model-*", "model-a", true},
		{"video/*", "model-*", "other-a", false},
		{"video/*", "model-*", "model-", false},
		{"video/*", "model-*", "model-*", false},
		{"video/*", "*", "../invalid", false},
		{"video/*", "model-*", "model-" + strings.Repeat("a", 256), false},
	} {
		snapshot := Snapshot{
			Providers: map[string]Provider{"p": {ID: "p", RevisionID: "v", Slots: []Slot{{ID: "s"}}}},
			Routes:    map[string]Route{tc.slug: {Slug: tc.slug, RevisionID: "r", Targets: []Target{{ProviderID: "p", ProviderModel: tc.pattern}}}},
		}
		source, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		pin, err := DecodeReleasePin(source, ReleasePinIdentity{ProviderID: "p", ProviderRevisionID: "v", SlotID: "s", RouteSlug: tc.slug, Model: tc.model})
		if tc.want {
			if err != nil || pin.Route.Targets[0].ProviderModel != tc.model || pin.Route.Slug != tc.slug {
				t.Errorf("%s target %s did not restore %q: %v", tc.slug, tc.pattern, tc.model, err)
			}
		} else if !errors.Is(err, ErrReleasePin) {
			t.Errorf("%s target %s accepted %q", tc.slug, tc.pattern, tc.model)
		}
	}
}
