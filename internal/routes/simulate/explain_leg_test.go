package simulate

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func testSimulationState(t *testing.T) *simulationState {
	return &simulationState{
		ctx: t.Context(), now: time.Now(),
		loadEligibility: func(routing.Route) (func(string) routing.Eligibility, error) { return nil, nil },
	}
}

func TestExplainSharesTheNamedAttemptBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		primary, local int
		preferences    *routing.Preferences
	}{
		{"named route", 1, 2, nil},
		{"caller", 2, 2, &routing.Preferences{MaxAttempts: new(1)}},
		{"delegated route", 2, 1, &routing.Preferences{MaxAttempts: new(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, later := contextPreviewFixture()
			for id, provider := range snapshot.Providers {
				provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
				snapshot.Providers[id] = provider
			}
			later.MaxAttempts = tc.local
			snapshot.Routes[later.Slug] = later
			primary := later
			primary.ID = uuid.NewString()
			primary.RoutingID = primary.ID
			primary.Slug, primary.MaxAttempts = "primary", tc.primary
			primary.Selectors = []routing.Selector{{ID: "delegate", When: routing.Predicate{Operations: primary.Operations}, Route: later.Slug}}
			snapshot.Routes[primary.Slug] = primary
			s := NewAPI(&access.Server{}, Config{})
			input := simulationInput{Operation: "generation", simulationOptions: simulationOptions{Surface: "openai", Mode: "unary", Preferences: tc.preferences}}
			result, err := s.explain(testSimulationState(t), snapshot, primary, input)
			if err != nil || len(result.Legs) != 2 || len(result.Legs[1].Decisions) != 2 {
				t.Fatalf("expected two delegated decisions: %+v %v", result, err)
			}
			first, second := result.Legs[1].Decisions[0], result.Legs[1].Decisions[1]
			if !first.Eligible || ptr.Value(first.Attempt) != 1 || second.Eligible || second.Attempt != nil || ptr.Value(second.Reason) != "attempt_budget_exhausted" {
				t.Fatalf("expected one eligible attempt, got %+v", result.Legs[1].Decisions)
			}
		})
	}
}

func TestExplainFollowsOnlyAuthorizedContextFallbacks(t *testing.T) {
	t.Parallel()
	snapshot, named := contextPreviewFixture()
	backup := named
	backup.ID, backup.RoutingID, backup.Slug = uuid.NewString(), uuid.NewString(), "backup"
	backup.Targets = named.Targets[1:]
	named.Targets = named.Targets[:1]
	named.Fallbacks = []routing.Fallback{{Route: backup.Slug, On: []string{routing.FallbackContextWindow}}}
	snapshot.Routes[named.Slug], snapshot.Routes[backup.Slug] = named, backup
	provider := snapshot.Providers[backup.Targets[0].ProviderID]
	provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
	snapshot.Providers[provider.ID] = provider
	input := simulationInput{
		Operation:         "generation",
		Request:           []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}]}`, named.Slug)),
		simulationOptions: simulationOptions{Surface: "openai", Mode: "unary", EstimatedInputTokens: new(int64(4096))},
	}
	s := NewAPI(&access.Server{}, Config{})
	for _, tc := range []struct {
		routes  []string
		outcome string
		count   int
	}{
		{[]string{named.Slug}, routing.FallbackForbidden, 1},
		{[]string{named.Slug, backup.Slug}, routing.FallbackPlanned, 2},
	} {
		state := testSimulationState(t)
		state.authority = keyauthority.Authority{ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{Scopes: []string{"inference"}, AllowedRoutes: tc.routes}}
		result, err := s.explain(state, snapshot, named, input)
		if err != nil || len(result.Fallbacks) != 1 || result.Fallbacks[0].Outcome != tc.outcome {
			t.Fatalf("allowed routes %v, fallback = %+v, error %v", tc.routes, result.Fallbacks, err)
		}
		decisions := result.decisions()
		if len(decisions) != tc.count || ptr.Value(decisions[0].Reason) != "context_length_exceeded" || decisions[0].Attempt != nil {
			t.Fatalf("expected the context refusal first for routes %v, got %+v", tc.routes, decisions)
		}
		if tc.outcome == routing.FallbackPlanned && (decisions[1].TargetID != backup.Targets[0].ID || ptr.Value(decisions[1].Attempt) != 1) {
			t.Fatalf("expected the backup to serve the named request, got %+v", decisions[1])
		}
	}
}

func TestExplainAppliesSessionPromptKeyOnlyWithAttribution(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	route.PromptCache = &cache.PromptPolicy{KeySource: "session", SessionLabel: "conversation"}
	snapshot.Routes[route.Slug] = route
	provider := snapshot.Providers[route.Targets[0].ProviderID]
	provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
	provider.Models["fixture-model"] = json.RawMessage(`{"context_length":2048,"supported_parameters":[]}`)
	snapshot.Providers[provider.ID] = provider
	s := NewAPI(&access.Server{}, Config{})
	for _, labels := range []map[string]string{nil, {"conversation": "session-1"}} {
		input := simulationInput{
			Operation: "generation", Request: []byte(`{"model":"review","messages":[{"role":"user","content":"Hello"}]}`),
			simulationOptions: simulationOptions{Surface: "openai", Mode: "unary", Attribution: labels, Preferences: &routing.Preferences{RequireParameters: new(true)}},
		}
		result, err := s.explain(testSimulationState(t), snapshot, route, input)
		if err != nil {
			t.Fatal(err)
		}
		decision := decisionWithContextLimit(t, result.Legs[0])
		if decision.Eligible != (labels == nil) || labels != nil && ptr.Value(decision.Reason) != "parameter_not_supported" {
			t.Errorf("attribution %v gave eligibility %t, reason %s", labels, decision.Eligible, ptr.Value(decision.Reason))
		}
	}
}

func TestExplainReturnsDelegatedCredentialReadFailure(t *testing.T) {
	t.Parallel()
	snapshot, named := contextPreviewFixture()
	child := named
	child.Slug = "child"
	named.Selectors = []routing.Selector{{ID: "delegate", Route: child.Slug}}
	snapshot.Routes[named.Slug], snapshot.Routes[child.Slug] = named, child
	failure := errors.New("credential read unavailable")
	state := testSimulationState(t)
	state.loadEligibility = func(route routing.Route) (func(string) routing.Eligibility, error) {
		if route.Slug == child.Slug {
			return nil, failure
		}
		return nil, nil
	}
	s := NewAPI(&access.Server{}, Config{})
	input := simulationInput{Operation: "generation", simulationOptions: simulationOptions{Surface: "openai", Mode: "unary"}}
	if _, err := s.explain(state, snapshot, named, input); !errors.Is(err, failure) {
		t.Fatalf("expected the child read failure, got %v", err)
	}
}

func TestExplainKeepsWeightedOrderWhenCallerCostExempt(t *testing.T) {
	t.Parallel()
	fixed := func(name string) string { return uuid.NewSHA1(uuid.Nil, []byte(name)).String() }
	cheap, dear := fixed("cheap"), fixed("dear")
	explain := func(exempt bool, strategy string) []inspectedDecision {
		t.Helper()
		now := time.Now()
		slots := []routing.Slot{{ID: uuid.NewString(), Name: "caller", Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
		capabilities := []routing.Capability{{Model: "fixture-model", Operation: "generation", Surface: "openai", Mode: "unary"}}
		target := func(provider string, weight int64) routing.Target {
			id := fixed("target of " + provider)
			return routing.Target{ID: id, RoutingID: id, ProviderID: provider, ProviderModel: "fixture-model", Weight: weight, Timeout: 1000}
		}
		routeID := fixed("route")
		route := routing.Route{ID: routeID, RoutingID: routeID, Slug: "byok", MaxAttempts: 2, OverallTimeout: 3000, Operations: []string{"generation"},
			Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}, Behavior: routing.Behavior{CallerCostExempt: exempt}, Targets: []routing.Target{target(cheap, 1), target(dear, 1000)}}
		snapshot := &routing.Snapshot{Routes: map[string]routing.Route{route.Slug: route}, Providers: map[string]routing.Provider{
			cheap: {ID: cheap, Enabled: true, Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1", CredentialSource: "caller"}, Capabilities: capabilities, Slots: slots},
			dear:  {ID: dear, Enabled: true, Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1", CredentialSource: "caller"}, Capabilities: capabilities, Slots: slots},
		}}
		price := func(provider, input, output string) rates.RoutingPrice {
			return *rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderID: &provider, ProviderKind: "openai", Model: "fixture-model", Operation: "generation",
				TokenRates: rates.TokenRates{InputPerMillion: &input, OutputPerMillion: &output}, Currency: "USD"}, RevisionID: uuid.NewString(), Revision: 1, EffectiveAt: now.Add(-time.Hour)})
		}
		inputs := signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{price(cheap, "1", "10"), price(dear, "4", "2")}})
		input := simulationInput{Operation: "generation", simulationOptions: simulationOptions{
			Surface: "openai", Mode: "unary", Seed: "seed", Preferences: &routing.Preferences{Strategy: &strategy},
			EstimatedInputTokens: new(int64(10000)), MaxOutputTokens: new(int64(1000)),
		}}
		s := NewAPI(&access.Server{}, Config{})
		state := testSimulationState(t)
		state.inputs = inputs
		result, err := s.explain(state, snapshot, route, input)
		if err != nil || len(result.Legs) != 1 {
			t.Fatalf("simulation: %+v %v", result, err)
		}
		for _, decision := range result.Legs[0].Decisions {
			if decision.Attempt == nil {
				t.Fatalf("every target must be attempted: %+v %s", decision.Decision, *decision.Reason)
			}
		}
		return slices.SortedFunc(slices.Values(result.Legs[0].Decisions), func(a, b inspectedDecision) int { return cmp.Compare(*a.Attempt, *b.Attempt) })
	}
	providers := func(decisions []inspectedDecision) []string {
		return []string{decisions[0].ProviderID, decisions[1].ProviderID}
	}
	if ranked := explain(false, "bounded_cost"); !slices.Equal(providers(ranked), []string{cheap, dear}) {
		t.Fatalf("a priced route is not ordered by upper estimate: %v", providers(ranked))
	}
	weighted := providers(explain(true, "weighted"))
	if slices.Equal(weighted, []string{cheap, dear}) {
		t.Fatalf("fixture weights do not separate weighted from cost order: %v", weighted)
	}
	exempt := explain(true, "bounded_cost")
	if !slices.Equal(providers(exempt), weighted) {
		t.Fatalf("exempt route ordered %v, the gateway dispatches %v", providers(exempt), weighted)
	}
	for _, decision := range exempt {
		if decision.BoundedCostFallbackReason == nil || *decision.BoundedCostFallbackReason != "insufficient_cost_bounds" || decision.EstimatedCost == nil || decision.EstimatedCost.Maximum == "0" {
			t.Fatalf("exempt decision must fall back by weight and still report its estimate: %+v", decision.Decision)
		}
	}
}

func pricedPreviewFixture(t *testing.T, dialect string) func(request string, fixed, output *int64) inspectedDecision {
	snapshot, route := contextPreviewFixture()
	id := route.Targets[0].ProviderID
	provider := snapshot.Providers[id]
	provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
	snapshot.Providers[id] = provider
	now := time.Now()
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderID: &id, ProviderKind: "openai", Model: "fixture-model", Operation: "generation",
		TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("10")}, Currency: "USD"}, RevisionID: uuid.NewString(), Revision: 1, EffectiveAt: now.Add(-time.Hour)})
	inputs := signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{*price}})
	s := NewAPI(&access.Server{}, Config{})
	return func(request string, fixed, output *int64) inspectedDecision {
		t.Helper()
		input := simulationInput{
			Operation: "generation",
			Request:   []byte(request),
			simulationOptions: simulationOptions{
				Surface: "openai", Mode: "unary", Dialect: dialect, EstimatedInputTokens: fixed,
				MaxOutputTokens: output, Preferences: &routing.Preferences{MaxCost: new("0.001")},
			},
		}
		state := testSimulationState(t)
		state.inputs = inputs
		result, err := s.explain(state, snapshot, route, input)
		if err != nil {
			t.Fatal(err)
		}
		return decisionWithContextLimit(t, result.Legs[0])
	}
}

func TestExplainPricesEveryCompletionWithFixedInput(t *testing.T) {
	t.Parallel()
	explain := pricedPreviewFixture(t, "openai-chat")
	for _, n := range []int64{1, 3} {
		request := fmt.Sprintf(`{"model":"review","messages":[{"role":"user","content":"Hello"}],"n":%d}`, n)
		measured := explain(request, nil, new(int64(64)))
		fixed := explain(request, measured.EstimatedInputTokens, new(int64(64)))
		if measured.EstimatedCost == nil || fixed.EstimatedCost == nil || ptr.Value(fixed.EstimatedCost.ReservedOutputTokens) != n*64 ||
			ptr.Value(fixed.RequestedOutputTokens) != 64 || fixed.EstimatedCost.Maximum != measured.EstimatedCost.Maximum ||
			fixed.Eligible != measured.Eligible || ptr.Value(fixed.Reason) != ptr.Value(measured.Reason) {
			t.Errorf("n=%d changed the cost decision with fixed input: measured %+v, fixed %+v", n, measured.EstimatedCost, fixed.EstimatedCost)
		}
	}
}

func TestExplainPricesPreparedCompletionLimitWithFixedInput(t *testing.T) {
	t.Parallel()
	explain := pricedPreviewFixture(t, "openai-completions")
	for _, request := range []string{`{"model":"review","prompt":"Hi"}`, `{"model":"review","prompt":"Hi","max_tokens":null}`} {
		measured := explain(request, nil, nil)
		if !measured.Eligible || measured.EstimatedInputTokens == nil || measured.EstimatedCost == nil || measured.RequestedOutputTokens == nil {
			t.Fatalf("%s: expected a bounded eligible attempt, got %+v", request, measured.Decision)
		}
		fixed := explain(request, measured.EstimatedInputTokens, nil)
		if !fixed.Eligible || fixed.EstimatedCost == nil || ptr.Value(fixed.EstimatedCost.ReservedOutputTokens) != *measured.RequestedOutputTokens ||
			fixed.EstimatedCost.Maximum != measured.EstimatedCost.Maximum {
			t.Errorf("%s: fixed input changed the cost decision from %+v to %+v, reason %q", request, measured.EstimatedCost, fixed.EstimatedCost, ptr.Value(fixed.Reason))
		}
	}
}

func FuzzPreviewOutputBounds(f *testing.F) {
	f.Add("Hello", uint8(1), uint8(1))
	f.Add("", uint8(64), uint8(1))
	f.Add("two\nlines", uint8(32), uint8(3))
	f.Add("雪", uint8(64), uint8(3))
	f.Add("a longer prompt", uint8(128), uint8(4))
	f.Fuzz(func(t *testing.T, prompt string, rawLimit, rawN uint8) {
		if len(prompt) > 256 {
			return
		}
		content, err := json.Marshal(prompt)
		if err != nil {
			t.Fatal(err)
		}
		limit := max(int64(rawLimit), 1)
		n := max(int64(rawN%9), 1)
		explain := pricedPreviewFixture(t, "openai-chat")
		for _, fields := range []string{
			`"max_tokens":%d,"n":%d`,
			`"max_completion_tokens":%d.0,"n":%d.0`,
			`"max_completion_tokens":null,"max_tokens":%d0e-1,"n":%d0e-1`,
		} {
			request := fmt.Sprintf(`{"model":"review","messages":[{"role":"user","content":%s}],%s}`, content, fmt.Sprintf(fields, limit, n))
			measured := explain(request, nil, nil)
			if measured.EstimatedInputTokens == nil {
				t.Fatalf("%s: missing measured input", request)
			}
			input := *measured.EstimatedInputTokens
			fixed := explain(request, measured.EstimatedInputTokens, nil)
			remaining := *measured.ContextLength - input - limit
			eligible := input+10*n*limit <= 1000
			for _, d := range []inspectedDecision{measured, fixed} {
				if ptr.Value(d.RequestedOutputTokens) != limit || d.ContextWindow == nil || d.ContextWindow.RemainingTokens == nil ||
					*d.ContextWindow.RemainingTokens != remaining || d.EstimatedCost == nil || ptr.Value(d.EstimatedCost.ReservedOutputTokens) != n*limit {
					t.Fatalf("%s: expected %d remaining and %d reserved, got %+v, cost %+v", request, remaining, n*limit, d.ContextWindow, d.EstimatedCost)
				}
				if d.Eligible != eligible || !eligible && ptr.Value(d.Reason) != "cost_limit_exceeded" {
					t.Fatalf("%s: expected eligible=%t, got eligible=%t reason=%q", request, eligible, d.Eligible, ptr.Value(d.Reason))
				}
			}
			if measured.EstimatedCost.Maximum != fixed.EstimatedCost.Maximum || measured.EstimatedCost.Minimum != fixed.EstimatedCost.Minimum ||
				ptr.Value(measured.Reason) != ptr.Value(fixed.Reason) {
				t.Fatalf("%s: fixed input changed decision, measured %+v, fixed %+v", request, measured.EstimatedCost, fixed.EstimatedCost)
			}
		}
	})
}

func TestExplainStreamingSelectorWithoutSampleRequest(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	route.Targets[0].Tags = []string{"stream"}
	route.Selectors = []routing.Selector{{ID: "stream", When: routing.Predicate{Streaming: new(true)}, Tags: []string{"stream"}}}
	snapshot.Routes[route.Slug] = route
	s := NewAPI(&access.Server{}, Config{})
	for _, mode := range []string{"streaming", "unary"} {
		input := simulationInput{Operation: "generation", simulationOptions: simulationOptions{Surface: "openai", Mode: mode}}
		result, err := s.explain(testSimulationState(t), snapshot, route, input)
		if err != nil {
			t.Fatal(err)
		}
		leg := result.Legs[0]
		if len(leg.Selectors) != 1 || leg.Selectors[0].Matched != (mode == "streaming") {
			t.Errorf("%s preview selected %+v", mode, leg.Selectors)
		}
	}
}

func TestExplainMediaStreamingSelector(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	route.Operations = []string{"image_generation"}
	route.Fidelity.Mode = routing.FidelityStrict
	for _, target := range route.Targets {
		provider := snapshot.Providers[target.ProviderID]
		provider.Capabilities = []routing.Capability{
			{Model: target.ProviderModel, Operation: "image_generation", Surface: "openai", Mode: "unary"},
			{Model: target.ProviderModel, Operation: "image_generation", Surface: "openai", Mode: "streaming"},
		}
		provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
		snapshot.Providers[provider.ID] = provider
	}
	route.Targets[0].Tags, route.Targets[1].Tags = []string{"stream"}, []string{"unary"}
	route.Selectors = []routing.Selector{
		{ID: "stream", When: routing.Predicate{Streaming: new(true)}, Tags: []string{"stream"}},
		{ID: "unary", When: routing.Predicate{Streaming: new(false)}, Tags: []string{"unary"}},
	}
	snapshot.Routes[route.Slug] = route
	s := NewAPI(&access.Server{}, Config{})
	for _, tc := range []struct{ mode, request, target string }{
		{"streaming", "", route.Targets[0].ID},
		{"streaming", `{"model":"review","prompt":"a red fox","stream":true}`, route.Targets[0].ID},
		{"unary", `{"model":"review","prompt":"a red fox"}`, route.Targets[1].ID},
	} {
		input := simulationInput{Operation: "image_generation", Request: []byte(tc.request), simulationOptions: simulationOptions{Surface: "openai", Mode: tc.mode}}
		result, err := s.explain(testSimulationState(t), snapshot, route, input)
		if err != nil {
			t.Fatal(err)
		}
		decisions := result.decisions()
		if len(decisions) != 2 || !decisions[0].Eligible || decisions[0].TargetID != tc.target || decisions[1].Eligible {
			t.Errorf("%s preview with %q expected target %s, got %+v", tc.mode, tc.request, tc.target, decisions)
		}
	}
}
