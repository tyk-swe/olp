package routing

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func testWildcardProvider(id, model string) Provider {
	cred := uuid.NewString()
	ver := 1
	return Provider{
		ID:               id,
		Name:             "anthropic-main",
		Enabled:          true,
		Identity:         config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1", Endpoint: "https://api.anthropic.com", AuthMode: "api_key"},
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Capabilities: []Capability{
			{Model: model, Operation: "generation", Surface: "openai", Mode: "unary"},
			{Model: model, Operation: "generation", Surface: "openai", Mode: "streaming"},
		},
		Slots: []Slot{
			{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &cred, CredentialVersion: &ver},
		},
	}
}

func testWildcardRoute(slug, providerID, pattern string, behavior Behavior) Route {
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	return Route{
		ID:             routeID,
		Slug:           slug,
		Operations:     []string{"generation"},
		OverallTimeout: 5000,
		MaxAttempts:    2,
		RoutingID:      routeID,
		Fidelity:       RouteFidelity{Mode: FidelityTransformed},
		Behavior:       behavior,
		Targets: []Target{{
			ID:            targetID,
			RoutingID:     targetID,
			ProviderID:    providerID,
			ProviderModel: pattern,
			Weight:        100,
			Timeout:       5000,
		}},
	}
}

func TestWildcardPrefixResolutionPrecedenceAndGuardrails(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	provider := testWildcardProvider(providerID, "claude-sonnet-4-6")

	snap := &Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]Provider{providerID: provider},
		Routes: map[string]Route{
			"anthropic/*":                 testWildcardRoute("anthropic/*", providerID, "*", Behavior{}),
			"anthropic/team/*":            testWildcardRoute("anthropic/team/*", providerID, "*", Behavior{}),
			"anthropic/claude-sonnet-4-6": testWildcardRoute("anthropic/claude-sonnet-4-6", providerID, "claude-sonnet-4-6", Behavior{}),
		},
	}
	view, err := snap.CompiledView()
	if err != nil {
		t.Fatalf("CompiledView() error = %v", err)
	}

	// Exact route takes precedence over wildcard prefix.
	r, suffix, ok := view.ResolveRoute("anthropic/claude-sonnet-4-6")
	if !ok || r.Slug != "anthropic/claude-sonnet-4-6" || suffix != "" {
		t.Fatalf("exact override got (%q, %q, %v)", r.Slug, suffix, ok)
	}

	// Longer wildcard prefix takes precedence over shorter prefix.
	r, suffix, ok = view.ResolveRoute("anthropic/team/claude-opus-4")
	if !ok || r.Slug != "anthropic/team/*" || suffix != "claude-opus-4" {
		t.Fatalf("longest prefix got (%q, %q, %v)", r.Slug, suffix, ok)
	}

	// Shorter wildcard prefix handles other models.
	r, suffix, ok = view.ResolveRoute("anthropic/claude-opus-4")
	if !ok || r.Slug != "anthropic/*" || suffix != "claude-opus-4" {
		t.Fatalf("shorter prefix got (%q, %q, %v)", r.Slug, suffix, ok)
	}

	// Empty suffix, literal wildcard slugs, and path traversal are rejected.
	for _, bad := range []string{"anthropic/*", "anthropic/team/*", "anthropic/", "anthropic/../secret", "anthropic/a/../b", "anthropic/bad model", "anthropic/a//b"} {
		if _, _, ok := view.ResolveRoute(bad); ok {
			t.Errorf("ResolveRoute(%q) = true, want false", bad)
		}
		if _, _, ok := snap.ResolveRoute(bad); ok {
			t.Errorf("Snapshot.ResolveRoute(%q) = true, want false", bad)
		}
		if _, _, ok := view.ResolveBoundRoute(bad); ok {
			t.Errorf("ResolveBoundRoute(%q) = true, want false", bad)
		}
		if _, _, ok := snap.ResolveBoundRoute(bad); ok {
			t.Errorf("Snapshot.ResolveBoundRoute(%q) = true, want false", bad)
		}
	}

	// FindRoute continues to support exact non-request metadata lookups for stored wildcard RouteSlugs.
	if found, ok := view.FindRoute("anthropic/*"); !ok || found.Slug != "anthropic/*" {
		t.Fatalf("FindRoute(\"anthropic/*\") = (%q, %v), want (\"anthropic/*\", true)", found.Slug, ok)
	}

	// Select rejects literal wildcard slug without concrete suffix.
	if _, err := Select(view, "anthropic/*", "generation", "openai", "unary", nil, Options{}); err == nil {
		t.Fatal("Select(\"anthropic/*\") succeeded without model suffix")
	}

	// Select accepts pre-resolved wildcard route slug when Options.ModelSuffix is provided.
	if plan, err := Select(view, "anthropic/*", "generation", "openai", "unary", nil, Options{ModelSuffix: "claude-sonnet-4-6", CheckSlots: true}); err != nil || len(plan.Attempts) != 1 || plan.Attempts[0].UpstreamModel != "claude-sonnet-4-6" {
		t.Fatalf("Select with wildcard slug + ModelSuffix got plan=%+v err=%v", plan, err)
	}
}

func TestResolveBoundRouteBindsPatternsAndClonesTargets(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	provider := testWildcardProvider(providerID, "us.anthropic.claude-sonnet-4-6")

	snap := &Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]Provider{providerID: provider},
		Routes: map[string]Route{
			"gemini/*":  testWildcardRoute("gemini/*", providerID, "*", Behavior{}),
			"bedrock/*": testWildcardRoute("bedrock/*", providerID, "us.anthropic.*", Behavior{}),
			"exact/mod": testWildcardRoute("exact/mod", providerID, "claude-sonnet-4-6", Behavior{}),
		},
	}
	view, err := snap.CompiledView()
	if err != nil {
		t.Fatalf("CompiledView() error = %v", err)
	}

	// "*" pattern binds to concrete suffix.
	bound, suffix, ok := view.ResolveBoundRoute("gemini/gemini-2.5-pro")
	if !ok || bound.Slug != "gemini/*" || suffix != "gemini-2.5-pro" {
		t.Fatalf("ResolveBoundRoute(gemini/gemini-2.5-pro) = (%q, %q, %v)", bound.Slug, suffix, ok)
	}
	if len(bound.Targets) != 1 || bound.Targets[0].ProviderModel != "gemini-2.5-pro" {
		t.Fatalf("bound targets = %+v, want ProviderModel=gemini-2.5-pro", bound.Targets)
	}

	// "prefix/*" pattern binds to prefix + suffix.
	bound, suffix, ok = view.ResolveBoundRoute("bedrock/claude-sonnet-4-6")
	if !ok || bound.Slug != "bedrock/*" || suffix != "claude-sonnet-4-6" {
		t.Fatalf("ResolveBoundRoute(bedrock/claude-sonnet-4-6) = (%q, %q, %v)", bound.Slug, suffix, ok)
	}
	if len(bound.Targets) != 1 || bound.Targets[0].ProviderModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("bound targets = %+v, want ProviderModel=us.anthropic.claude-sonnet-4-6", bound.Targets)
	}

	// Exact route returns cloned route with empty suffix.
	exact, suffix, ok := view.ResolveBoundRoute("exact/mod")
	if !ok || exact.Slug != "exact/mod" || suffix != "" || exact.Targets[0].ProviderModel != "claude-sonnet-4-6" {
		t.Fatalf("ResolveBoundRoute(exact/mod) = (%q, %q, %v, %+v)", exact.Slug, suffix, ok, exact.Targets)
	}

	// Mutating returned route targets must not mutate the underlying snapshot.
	bound.Targets[0].ProviderModel = "mutated"
	exact.Targets[0].ProviderModel = "mutated"
	if orig, ok := view.FindRoute("bedrock/*"); !ok || orig.Targets[0].ProviderModel != "us.anthropic.*" {
		t.Fatalf("snapshot wildcard target was mutated: %+v", orig.Targets)
	}
	if orig, ok := view.FindRoute("exact/mod"); !ok || orig.Targets[0].ProviderModel != "claude-sonnet-4-6" {
		t.Fatalf("snapshot exact target was mutated: %+v", orig.Targets)
	}
}

func TestWildcardDynamicModelBindingAndUncatalogedPolicy(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	provider := testWildcardProvider(providerID, "us.anthropic.claude-sonnet-4-6")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	snap := &Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]Provider{providerID: provider},
		Routes: map[string]Route{
			"bedrock/*": testWildcardRoute("bedrock/*", providerID, "us.anthropic.*", Behavior{
				UncatalogedModels: UncatalogedModelsCatalogOnly,
			}),
			"bedrock-open/*": testWildcardRoute("bedrock-open/*", providerID, "us.anthropic.*", Behavior{
				UncatalogedModels: UncatalogedModelsAllow,
			}),
		},
	}
	view, err := snap.CompiledView()
	if err != nil {
		t.Fatalf("CompiledView() error = %v", err)
	}

	var preparedModel string
	plan, err := Select(view, "bedrock/claude-sonnet-4-6", "generation", "openai", "unary", nil, Options{
		Now:        now,
		CheckSlots: true,
		Prepare: func(_ Provider, target Target) (*CandidatePreparation, error) {
			preparedModel = target.ProviderModel
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Select cataloged wildcard model error = %v", err)
	}
	if len(plan.Attempts) != 1 || plan.Attempts[0].UpstreamModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("unexpected attempts: %+v", plan.Attempts)
	}
	if preparedModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("Prepare saw model %q, want us.anthropic.claude-sonnet-4-6", preparedModel)
	}

	// Uncataloged model is rejected under catalog_only.
	plan, err = Select(view, "bedrock/claude-future-5", "generation", "openai", "unary", nil, Options{Now: now, CheckSlots: true})
	if err != nil {
		t.Fatalf("Select uncataloged catalog_only error = %v", err)
	}
	if len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "capability_not_certified" {
		t.Fatalf("expected capability_not_certified, got attempts=%+v decisions=%+v", plan.Attempts, plan.Decisions)
	}

	// Uncataloged model is allowed under allow_uncataloged when no cost ceiling applies.
	plan, err = Select(view, "bedrock-open/claude-future-5", "generation", "openai", "unary", nil, Options{Now: now, CheckSlots: true})
	if err != nil {
		t.Fatalf("Select uncataloged allow_uncataloged error = %v", err)
	}
	if len(plan.Attempts) != 1 || plan.Attempts[0].UpstreamModel != "us.anthropic.claude-future-5" {
		t.Fatalf("expected uncataloged attempt, got %+v decisions=%+v", plan.Attempts, plan.Decisions)
	}

	// Uncataloged model with unknown price fails closed under max_cost.
	maxCost := "0.50"
	plan, err = Select(view, "bedrock-open/claude-future-5", "generation", "openai", "unary", nil, Options{
		Now:         now,
		CheckSlots:  true,
		Preferences: &Preferences{MaxCost: &maxCost},
		TokenDemand: &TokenDemand{EstimatedInputTokens: 100},
		Inputs:      &signals.Inputs{},
	})
	if err != nil {
		t.Fatalf("Select uncataloged max_cost error = %v", err)
	}
	if len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "cost_limit_exceeded" {
		t.Fatalf("expected cost_limit_exceeded under max_cost, got attempts=%+v decisions=%+v", plan.Attempts, plan.Decisions)
	}

	// Uncataloged model with unknown price fails closed under cost-capped key (WorkLimits.Costs).
	plan, err = Select(view, "bedrock-open/claude-future-5", "generation", "openai", "unary", nil, Options{
		Now:         now,
		CheckSlots:  true,
		WorkLimits:  WorkLimits{Costs: true},
		TokenDemand: &TokenDemand{EstimatedInputTokens: 100},
		Inputs:      &signals.Inputs{},
	})
	if err != nil {
		t.Fatalf("Select uncataloged cost-capped key error = %v", err)
	}
	if len(plan.Attempts) != 0 || len(plan.Decisions) != 1 || plan.Decisions[0].Reason == nil || *plan.Decisions[0].Reason != "cost_limit_exceeded" {
		t.Fatalf("expected cost_limit_exceeded under cost-capped key, got attempts=%+v decisions=%+v", plan.Attempts, plan.Decisions)
	}

	// Uncataloged model with known price succeeds under cost-capped key.
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price: rates.Price{
			ProviderKind: "anthropic",
			Model:        "us.anthropic.claude-future-5",
			Operation:    "generation",
			Currency:     "USD",
			TokenRates: rates.TokenRates{
				InputPerMillion:  new("1.00"),
				OutputPerMillion: new("2.00"),
			},
		},
		RevisionID:  uuid.NewString(),
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
	})
	inputs := signals.New(signals.Data{
		Prices:      []rates.RoutingPrice{*price},
		RefreshedAt: now,
	})
	plan, err = Select(view, "bedrock-open/claude-future-5", "generation", "openai", "unary", nil, Options{
		Now:         now,
		CheckSlots:  true,
		WorkLimits:  WorkLimits{Costs: true},
		TokenDemand: &TokenDemand{EstimatedInputTokens: 100, MaxOutputTokens: new(int64(10))},
		Inputs:      inputs,
	})
	if err != nil {
		t.Fatalf("Select priced uncataloged error = %v", err)
	}
	if len(plan.Attempts) != 1 {
		t.Fatalf("expected priced uncataloged attempt, got decisions=%+v", plan.Decisions)
	}
}

func TestWildcardSlotAllowsConcreteModelAndResolvedRoute(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	cred := uuid.NewString()
	ver := 1
	provider := Provider{
		ID:               providerID,
		Name:             "anthropic-restricted",
		Enabled:          true,
		Identity:         config.Identity[string]{Kind: "anthropic", ProfileID: "anthropic-messages", ProfileRevision: "1", Endpoint: "https://api.anthropic.com", AuthMode: "api_key"},
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Capabilities: []Capability{
			{Model: "claude-sonnet-4-6", Operation: "generation", Surface: "openai", Mode: "unary"},
			{Model: "claude-opus-4", Operation: "generation", Surface: "openai", Mode: "unary"},
		},
		Slots: []Slot{{
			ID:                uuid.NewString(),
			Name:              "sonnet-only",
			Enabled:           true,
			Weight:            1,
			CredentialID:      &cred,
			CredentialVersion: &ver,
			AllowedRoutes:     []string{"anthropic/*"},
			AllowedModels:     []string{"claude-sonnet-4-6"},
		}},
	}
	snap := &Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]Provider{providerID: provider},
		Routes: map[string]Route{
			"anthropic/*": testWildcardRoute("anthropic/*", providerID, "*", Behavior{}),
		},
	}
	view, err := snap.CompiledView()
	if err != nil {
		t.Fatal(err)
	}

	plan, err := Select(view, "anthropic/claude-sonnet-4-6", "generation", "openai", "unary", nil, Options{CheckSlots: true})
	if err != nil || len(plan.Attempts) != 1 {
		t.Fatalf("allowed model got plan=%+v err=%v", plan, err)
	}
	plan, err = Select(view, "anthropic/claude-opus-4", "generation", "openai", "unary", nil, Options{CheckSlots: true})
	if err != nil || len(plan.Attempts) != 0 {
		t.Fatalf("disallowed model should have no eligible slots, got plan=%+v err=%v", plan, err)
	}
}

func TestWildcardSnapshotAndBehaviorValidation(t *testing.T) {
	t.Parallel()
	providerID := uuid.NewString()
	provider := testWildcardProvider(providerID, "claude-sonnet-4-6")

	// Wildcard target pattern on exact route is rejected by Snapshot.Compile.
	badExact := &Snapshot{
		Generation: Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]Provider{providerID: provider},
		Routes: map[string]Route{
			"anthropic/claude-sonnet-4-6": testWildcardRoute("anthropic/claude-sonnet-4-6", providerID, "*", Behavior{}),
		},
	}
	if err := badExact.Compile(); err == nil {
		t.Fatal("expected Snapshot.Compile to reject wildcard target pattern on exact route")
	}

	// UncatalogedModels validation.
	if err := (Behavior{UncatalogedModels: UncatalogedModelsAllow}).Validate("anthropic/*", nil); err != nil {
		t.Fatalf("valid wildcard uncataloged policy rejected: %v", err)
	}
	if err := (Behavior{UncatalogedModels: UncatalogedModelsAllow}).Validate("anthropic/claude", nil); err == nil {
		t.Fatal("expected exact route with uncataloged_models to be rejected")
	}
	if err := (Behavior{UncatalogedModels: "bogus"}).Validate("anthropic/*", nil); err == nil {
		t.Fatal("expected bogus uncataloged_models value to be rejected")
	}
}
