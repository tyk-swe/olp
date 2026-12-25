package routing

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func wildcardFixture() (Snapshot, string) {
	providerID := uuid.NewString()
	credID := uuid.NewString()
	version := 1
	s := Snapshot{
		Generation: Generation{ID: uuid.NewString()},
		Providers: map[string]Provider{
			providerID: {
				ID:               providerID,
				Name:             "anthropic-main",
				Enabled:          true,
				RevisionID:       uuid.NewString(),
				ActiveCredential: &credID,
				Identity:         config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1"},
				Options: config.Options[string]{
					VendorID: "anthropic",
					Models: map[string]json.RawMessage{
						"claude-sonnet-4-6": json.RawMessage(`{"context_length":4096,"max_output_tokens":1024}`),
					},
				},
				Capabilities: []Capability{
					{Model: "claude-sonnet-4-6", Operation: "generation", Surface: "openai", Mode: "unary"},
					{Model: "claude-sonnet-4-6", Operation: "generation", Surface: "anthropic", Mode: "unary"},
					{Model: "us.claude-sonnet-4-6", Operation: "generation", Surface: "openai", Mode: "unary"},
				},
				Slots: []Slot{{
					ID:                uuid.NewString(),
					Name:              "default",
					Enabled:           true,
					Weight:            1,
					CredentialID:      &credID,
					CredentialVersion: &version,
				}},
			},
		},
		Routes: map[string]Route{},
	}
	return s, providerID
}

func makeWildcardRoute(slug, providerID, pattern string, behavior Behavior) Route {
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	return Route{
		ID:             routeID,
		Slug:           slug,
		RoutingID:      routeID,
		OverallTimeout: 5000,
		MaxAttempts:    2,
		Operations:     []string{"generation"},
		Fidelity:       RouteFidelity{Mode: FidelityTransformed},
		Behavior:       behavior,
		Targets: []Target{{
			ID:            targetID,
			RoutingID:     targetID,
			ProviderID:    providerID,
			ProviderModel: pattern,
			Weight:        100,
			Timeout:       3000,
		}},
	}
}

func TestWildcardRoutePrecedenceAndTraversalRejection(t *testing.T) {
	t.Parallel()
	s, providerID := wildcardFixture()
	shortRoute := makeWildcardRoute("anthropic/*", providerID, "*", Behavior{})
	longRoute := makeWildcardRoute("anthropic/claude/*", providerID, "claude-*", Behavior{})
	exactRoute := makeWildcardRoute("anthropic/claude-sonnet-4-6", providerID, "claude-sonnet-4-6", Behavior{})

	s.Routes[shortRoute.Slug] = shortRoute
	s.Routes[longRoute.Slug] = longRoute
	s.Routes[exactRoute.Slug] = exactRoute
	if err := s.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// Exact route beats wildcard prefix.
	matched, suffix, ok := s.matchRoute("anthropic/claude-sonnet-4-6")
	if !ok || matched.Slug != exactRoute.Slug || suffix != "" {
		t.Fatalf("exact match = (%q, %q, %v), want (%q, %q, true)", matched.Slug, suffix, ok, exactRoute.Slug, "")
	}

	// Longer wildcard prefix beats shorter wildcard prefix.
	matched, suffix, ok = s.matchRoute("anthropic/claude/sonnet-4-6")
	if !ok || matched.Slug != longRoute.Slug || suffix != "sonnet-4-6" {
		t.Fatalf("long prefix match = (%q, %q, %v), want (%q, %q, true)", matched.Slug, suffix, ok, longRoute.Slug, "sonnet-4-6")
	}

	// Shorter wildcard prefix matches when neither exact nor longer prefix applies.
	matched, suffix, ok = s.matchRoute("anthropic/haiku-4-5")
	if !ok || matched.Slug != shortRoute.Slug || suffix != "haiku-4-5" {
		t.Fatalf("short prefix match = (%q, %q, %v), want (%q, %q, true)", matched.Slug, suffix, ok, shortRoute.Slug, "haiku-4-5")
	}

	// Literal wildcard slug with no suffix cannot be invoked via Select.
	if _, err := Select(&s, "anthropic/*", "generation", "openai", "unary", nil, Options{}); !isSelectionCode(err, RouteNotFound) {
		t.Fatalf("literal wildcard Select err = %v, want %s", err, RouteNotFound)
	}

	// Path traversal, empty suffix, and malformed suffixes are rejected.
	for _, bad := range []string{
		"anthropic/",
		"anthropic/.",
		"anthropic/..",
		"anthropic/a/../b",
		"anthropic//claude-sonnet-4-6",
		"anthropic/claude-sonnet-4-6/",
		"anthropic/claude*",
		"other/claude-sonnet-4-6",
	} {
		if _, err := Select(&s, bad, "generation", "openai", "unary", nil, Options{}); !isSelectionCode(err, RouteNotFound) {
			t.Errorf("Select(%q) err = %v, want %s", bad, err, RouteNotFound)
		}
	}
}

func isSelectionCode(err error, code string) bool {
	se, ok := errors.AsType[*SelectionError](err)
	return ok && se.Code == code
}

func TestWildcardDynamicModelBindingMetadataAndPricing(t *testing.T) {
	t.Parallel()
	s, providerID := wildcardFixture()
	s.Routes["anthropic/*"] = makeWildcardRoute("anthropic/*", providerID, "*", Behavior{})
	s.Routes["bedrock/*"] = makeWildcardRoute("bedrock/*", providerID, "us.*", Behavior{})
	if err := s.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}

	now := time.Unix(1700000000, 0)
	priceIn := "3.0"
	priceOut := "15.0"
	inputs := signals.New(signals.Data{
		RefreshedAt: now,
		Prices: []rates.RoutingPrice{
			*rates.NewRoutingPrice(rates.RoutingPrice{
				Price: rates.Price{
					ProviderID:   &providerID,
					ProviderKind: "anthropic",
					Model:        "claude-sonnet-4-6",
					Operation:    "generation",
					TokenRates:   rates.TokenRates{InputPerMillion: &priceIn, OutputPerMillion: &priceOut},
					Currency:     "USD",
				},
				EffectiveAt: now.Add(-time.Hour),
			}),
		},
	})

	// Concrete model binds onto attempt and uses cataloged pricing + metadata.
	plan, err := Select(&s, "anthropic/claude-sonnet-4-6", "generation", "openai", "unary", []byte("seed"), Options{
		Inputs:       inputs,
		Now:          now,
		EstimateCost: true,
		Pricing:      TokenExposure(1000, 500),
		TokenDemand:  &TokenDemand{EstimatedInputTokens: 1000, MaxOutputTokens: new(int64(500))},
	})
	if err != nil || len(plan.Attempts) != 1 {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
	if plan.Attempts[0].UpstreamModel != "claude-sonnet-4-6" {
		t.Fatalf("attempt = %+v, want UpstreamModel claude-sonnet-4-6", plan.Attempts[0])
	}
	if plan.Attempts[0].Price == nil || plan.Attempts[0].CostBound == nil {
		t.Fatalf("expected Price and CostBound to be resolved for concrete model, got price=%v costBound=%v", plan.Attempts[0].Price, plan.Attempts[0].CostBound)
	}

	// Concrete model metadata limits (context_length=4096) are enforced.
	tooBig, err := Select(&s, "anthropic/claude-sonnet-4-6", "generation", "openai", "unary", []byte("seed"), Options{
		Inputs:      inputs,
		Now:         now,
		TokenDemand: &TokenDemand{EstimatedInputTokens: 8192},
	})
	if err != nil || len(tooBig.Attempts) != 0 || len(tooBig.Decisions) != 1 || tooBig.Decisions[0].Reason == nil || *tooBig.Decisions[0].Reason != "context_length_exceeded" {
		t.Fatalf("expected context_length_exceeded, got %+v, err %v", tooBig, err)
	}

	// Custom upstream pattern "us.*" expands to "us.claude-sonnet-4-6".
	prefixed, err := Select(&s, "bedrock/claude-sonnet-4-6", "generation", "openai", "unary", []byte("seed"), Options{Now: now})
	if err != nil || len(prefixed.Attempts) != 1 || prefixed.Attempts[0].UpstreamModel != "us.claude-sonnet-4-6" {
		t.Fatalf("prefixed plan = %+v, err = %v", prefixed, err)
	}
}

func TestWildcardUncatalogedModelsPolicyAndFailClosedCostBounds(t *testing.T) {
	t.Parallel()
	s, providerID := wildcardFixture()
	s.Routes["catalog/*"] = makeWildcardRoute("catalog/*", providerID, "*", Behavior{
		UncatalogedModels: UncatalogedModelsCatalogOnly,
	})
	s.Routes["open/*"] = makeWildcardRoute("open/*", providerID, "*", Behavior{
		UncatalogedModels: UncatalogedModelsAllow,
	})
	strictRoute := makeWildcardRoute("strict/*", providerID, "*", Behavior{
		UncatalogedModels: UncatalogedModelsAllow,
	})
	strictRoute.Fidelity = RouteFidelity{Mode: FidelityStrict}
	s.Routes["strict/*"] = strictRoute
	if err := s.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}

	now := time.Unix(1700000000, 0)

	// catalog_only rejects uncataloged models with capability_not_certified.
	plan, err := Select(&s, "catalog/claude-future-9", "generation", "openai", "unary", nil, Options{Now: now})
	if err != nil || len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "capability_not_certified" {
		t.Fatalf("catalog_only plan = %+v, err = %v", plan, err)
	}

	// allow_uncataloged allows uncataloged models on transformed routes when no cost bound applies.
	plan, err = Select(&s, "open/claude-future-9", "generation", "openai", "unary", nil, Options{Now: now})
	if err != nil || len(plan.Attempts) != 1 || plan.Attempts[0].UpstreamModel != "claude-future-9" {
		t.Fatalf("allow_uncataloged plan = %+v, err = %v", plan, err)
	}

	// strict fidelity still rejects uncataloged models.
	plan, err = Select(&s, "strict/claude-future-9", "generation", "anthropic", "unary", nil, Options{Now: now})
	if err != nil || len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "capability_not_certified" {
		t.Fatalf("strict uncataloged plan = %+v, err = %v", plan, err)
	}

	// Fail closed when MaxCost is set and price is unknown.
	maxCost := "0.50"
	plan, err = Select(&s, "open/claude-future-9", "generation", "openai", "unary", nil, Options{
		Now:         now,
		Preferences: &Preferences{MaxCost: &maxCost},
		TokenDemand: &TokenDemand{EstimatedInputTokens: 100, MaxOutputTokens: new(int64(100))},
	})
	if err != nil || len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "cost_limit_exceeded" {
		t.Fatalf("max_cost fail-closed plan = %+v, err = %v", plan, err)
	}

	// Fail closed when WorkLimits.Costs is active (cost-capped key) and price is unknown.
	plan, err = Select(&s, "open/claude-future-9", "generation", "openai", "unary", nil, Options{
		Now:         now,
		WorkLimits:  WorkLimits{Costs: true},
		TokenDemand: &TokenDemand{EstimatedInputTokens: 100, MaxOutputTokens: new(int64(100))},
	})
	if err != nil || len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "cost_limit_exceeded" {
		t.Fatalf("cost-capped key fail-closed plan = %+v, err = %v", plan, err)
	}

	// CallerCostExempt bypasses WorkLimits.Costs fail-closed check.
	plan, err = Select(&s, "open/claude-future-9", "generation", "openai", "unary", nil, Options{
		Now:              now,
		WorkLimits:       WorkLimits{Costs: true},
		CallerCostExempt: true,
		TokenDemand:      &TokenDemand{EstimatedInputTokens: 100, MaxOutputTokens: new(int64(100))},
	})
	if err != nil || len(plan.Attempts) != 1 {
		t.Fatalf("exempt caller plan = %+v, err = %v", plan, err)
	}
}

func TestWildcardSlotAuthorizationAndSnapshotValidation(t *testing.T) {
	t.Parallel()
	s, providerID := wildcardFixture()
	provider := s.Providers[providerID]
	provider.Slots[0].AllowedModels = []string{"claude-sonnet-4-6"}
	provider.Slots[0].AllowedRoutes = []string{"anthropic/*"}
	s.Providers[providerID] = provider
	s.Routes["anthropic/*"] = makeWildcardRoute("anthropic/*", providerID, "*", Behavior{
		UncatalogedModels: UncatalogedModelsAllow,
	})
	s.Routes["other/*"] = makeWildcardRoute("other/*", providerID, "*", Behavior{
		UncatalogedModels: UncatalogedModelsAllow,
	})
	if err := s.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// Allowed concrete model on allowed wildcard route succeeds.
	plan, err := Select(&s, "anthropic/claude-sonnet-4-6", "generation", "openai", "unary", nil, Options{CheckSlots: true})
	if err != nil || len(plan.Attempts) != 1 {
		t.Fatalf("allowed slot plan = %+v, err = %v", plan, err)
	}

	// Disallowed concrete model on allowed wildcard route is rejected by slot.
	plan, err = Select(&s, "anthropic/claude-opus-4", "generation", "openai", "unary", nil, Options{CheckSlots: true})
	if err != nil || len(plan.Attempts) != 0 || !slices.ContainsFunc(plan.Decisions, func(d Decision) bool {
		return d.Reason != nil && *d.Reason == "no_eligible_credentials"
	}) {
		t.Fatalf("disallowed model slot plan = %+v, err = %v", plan, err)
	}

	// Allowed concrete model on disallowed wildcard route is rejected by slot.
	plan, err = Select(&s, "other/claude-sonnet-4-6", "generation", "openai", "unary", nil, Options{CheckSlots: true})
	if err != nil || len(plan.Attempts) != 0 || !slices.ContainsFunc(plan.Decisions, func(d Decision) bool {
		return d.Reason != nil && *d.Reason == "no_eligible_credentials"
	}) {
		t.Fatalf("disallowed route slot plan = %+v, err = %v", plan, err)
	}

	// Snapshot validation rejects wildcard target on exact route.
	badExact := s.Clone()
	badExact.Routes["exact-chat"] = makeWildcardRoute("exact-chat", providerID, "*", Behavior{})
	if err := badExact.Compile(); err == nil {
		t.Fatal("expected Compile to reject wildcard target on exact route")
	}

	// Snapshot validation rejects invalid target pattern on wildcard route.
	badPattern := s.Clone()
	badPattern.Routes["bad/*"] = makeWildcardRoute("bad/*", providerID, "foo**bar", Behavior{})
	if err := badPattern.Compile(); err == nil {
		t.Fatal("expected Compile to reject invalid wildcard target pattern")
	}
}
