package simulate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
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
			if err != nil || len(result) != 2 {
				t.Fatalf("expected two delegated decisions: %+v %v", result, err)
			}
			first, second := result[0], result[1]
			if !first.Eligible || ptr.Value(first.Attempt) != 1 || second.Eligible || second.Attempt != nil || ptr.Value(second.Reason) != "attempt_budget_exhausted" {
				t.Fatalf("expected one eligible attempt, got %+v", result)
			}
		})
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
		return decisionWithContextLimit(t, result)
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
		decisions, err := s.explain(testSimulationState(t), snapshot, route, input)
		if err != nil {
			t.Fatal(err)
		}
		if len(decisions) != 2 || !decisions[0].Eligible || decisions[0].TargetID != tc.target || decisions[1].Eligible {
			t.Errorf("%s preview with %q expected target %s, got %+v", tc.mode, tc.request, tc.target, decisions)
		}
	}
}

func TestExplainUnboundedDecisionLimits(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	route.Operations, route.Targets = []string{"decision"}, route.Targets[:1]
	route.ProjectID = new(uuid.NewString())
	target := route.Targets[0]
	provider := snapshot.Providers[target.ProviderID]
	provider.ProjectID = route.ProjectID
	provider.Capabilities = []routing.Capability{{Model: target.ProviderModel, Operation: "decision", Surface: "gemini", Mode: "unary"}}
	slot := routing.Slot{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}
	limited := routing.Slot{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString()), Limits: routing.Limits{OutputTokensPerMinute: new(int64(5))}}
	provider.Slots = []routing.Slot{slot, limited}
	input := simulationInput{Operation: "decision", simulationOptions: simulationOptions{Surface: "gemini", Mode: "unary"}}
	s := NewAPI(&access.Server{}, Config{})
	for _, tc := range []struct {
		name                       string
		model                      string
		limitedSlot                bool
		delegate, fallback, exempt bool
		wantEligible               bool
	}{
		{name: "quota for selected model", model: target.ProviderModel},
		{name: "other model and revoked slot", model: "other", wantEligible: true},
		{name: "eligible slot with output limit", limitedSlot: true},
		{name: "budget on named route", delegate: true},
		{name: "budget on named route after fallback", fallback: true},
		{name: "caller waives money", delegate: true, exempt: true, wantEligible: true},
		{name: "caller still pays tokens", delegate: true, exempt: true, limitedSlot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := provider
			if tc.model != "" {
				current.SharedTokenQuotas = []routing.SharedTokenQuota{{Model: tc.model, Group: "shared", TokensPerMinute: 10}}
			}
			if tc.exempt {
				current.CredentialSource = "caller"
			}
			snapshot.Providers[provider.ID] = current
			leg, request := route, input
			leg.CallerCostExempt = tc.exempt
			named := leg
			if tc.delegate || tc.fallback {
				named.ID, named.RoutingID = uuid.NewString(), uuid.NewString()
				named.Slug = "primary"
				named.Budget = &routing.CostLimits{DailyCostLimit: new("2")}
			}
			if tc.delegate {
				named.Selectors = []routing.Selector{{ID: "delegate", Route: route.Slug}}
			}
			if tc.fallback {
				short := current
				short.ID = uuid.NewString()
				short.Models = map[string]json.RawMessage{target.ProviderModel: json.RawMessage(`{"context_length":1}`)}
				snapshot.Providers[short.ID] = short
				primary := target
				primary.ID, primary.ProviderID = uuid.NewString(), short.ID
				named.Targets = []routing.Target{primary}
				named.Fallbacks = []routing.Fallback{{Route: route.Slug, On: []string{routing.FallbackContextWindow}}}
				request.EstimatedInputTokens = new(int64(2))
			}
			snapshot.Routes[route.Slug] = leg
			snapshot.Routes[named.Slug] = named
			state := testSimulationState(t)
			state.loadEligibility = func(routing.Route) (func(string) routing.Eligibility, error) {
				return func(id string) routing.Eligibility {
					if id == *limited.CredentialID && !tc.limitedSlot {
						return routing.Revoked
					}
					return routing.Eligible
				}, nil
			}
			decisions, err := s.explain(state, snapshot, named, request)
			if err != nil || len(decisions) == 0 {
				t.Fatalf("preview = %+v, %v", decisions, err)
			}
			if tc.fallback {
				if len(decisions) != 2 || ptr.Value(decisions[0].Reason) != "context_length_exceeded" {
					t.Fatalf("expected a fallback, got %+v", decisions)
				}
				decisions = decisions[1:]
			}
			first := decisions[0]
			if tc.wantEligible {
				if !first.Eligible || ptr.Value(first.CredentialSlotID) != slot.ID || ptr.Value(first.Attempt) != 1 {
					t.Fatalf("expected the unrestricted slot to serve, got %+v", decisions)
				}
				return
			}
			if len(decisions) != 1 || first.Eligible || first.Attempt != nil || ptr.Value(first.Reason) != "unbounded_work_budget" || first.Incompatibility == nil || first.Incompatibility.Field != "/limits" || first.Interaction.Status != "incompatible" {
				t.Fatalf("expected a budget refusal without an attempt, got %+v", decisions)
			}
		})
	}
}

type previewTools struct{}

func (previewTools) Resolve(_ context.Context, _ keyauthority.Authority, _ *release.Release, selected []string) ([]mcp.WorkflowTool, error) {
	if !slices.Equal(selected, []string{"allowed"}) {
		return nil, errors.New("unauthorized toolset")
	}
	return nil, nil
}

func TestExplainWorkflowUsesPreparedLimits(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	route.Targets = route.Targets[:1]
	route.ToolExecution = "gateway"
	route.Toolsets = []string{"allowed", "other"}
	snapshot.Routes[route.Slug] = route
	id := route.Targets[0].ProviderID
	provider := snapshot.Providers[id]
	provider.Capabilities[0].ToolCalls = true
	provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
	snapshot.Providers[id] = provider
	serving, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString()}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Generation = routing.Generation{ID: serving.ID, Ordinal: serving.Sequence}
	server := NewAPI(&access.Server{}, Config{Release: func() *release.Release { return serving }, Workflows: previewTools{}})
	state := testSimulationState(t)
	state.authority = keyauthority.Authority{ID: uuid.NewString(), Policy: keyauthority.KeyPolicy{
		Scopes: []string{"inference"}, RunLimits: &limits.WorkflowBounds{MaxIterations: new(int64(3))},
	}}
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price: rates.Price{ProviderKind: "openai", Model: "fixture-model", Operation: "generation", Currency: "USD",
			TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("10")}},
		RevisionID: uuid.NewString(), Revision: 1, EffectiveAt: state.now.Add(-time.Hour),
	})
	state.inputs = signals.New(signals.Data{RefreshedAt: state.now, Prices: []rates.RoutingPrice{*price}})
	for _, tc := range []struct {
		output           int64
		metadata, reason string
	}{
		{10, `{"context_length":2048}`, ""},
		{11, `{"context_length":2048}`, "run_cost_limit"},
		{10, `{"context_length":2048,"deployment":""}`, "run_cost_unbounded"},
	} {
		provider.Models["fixture-model"] = json.RawMessage(tc.metadata)
		input := simulationInput{
			Operation: "generation",
			Request: json.RawMessage(`{"model":"review","messages":[{"role":"user","content":"hello"}],
 "olp_toolsets":["allowed"],"olp_run_limits":{"max_iterations":5,"max_run_cost":"0.002148"}}`),
			simulationOptions: simulationOptions{Surface: "openai", Mode: "unary", MaxOutputTokens: &tc.output, EstimatedInputTokens: new(int64(12))},
		}
		decisions, err := server.explain(state, snapshot, route, input)
		if err != nil || len(decisions) != 1 {
			t.Fatalf("decisions %v, error %v", decisions, err)
		}
		got := decisions[0]
		if ptr.Value(got.Reason) != tc.reason || got.Eligible != (tc.reason == "") || got.GatewayExecution == nil || ptr.Value(got.GatewayExecution.Limits.MaxIterations) != 3 {
			t.Errorf("case %+v got %s, %+v", tc, ptr.Value(got.Reason), got)
		}
		if tc.reason == "" {
			newer := *snapshot
			newer.Generation = routing.Generation{ID: uuid.NewString(), Ordinal: serving.Sequence + 1}
			lagged, err := server.explain(state, &newer, route, input)
			if err != nil || len(lagged) != 1 || lagged[0].Eligible || lagged[0].Preview == nil || lagged[0].Preview.Published != newer.Generation.Ordinal || ptr.Value(lagged[0].Preview.Installed) != serving.Sequence {
				t.Fatalf("preview with an older installed toolset: %+v, %v", lagged, err)
			}
		}
	}
}

func TestExplainAttributionSelectorMatchesGatewayPlanning(t *testing.T) {
	t.Parallel()
	snapshot, route := contextPreviewFixture()
	for _, target := range route.Targets {
		provider := snapshot.Providers[target.ProviderID]
		provider.Capabilities = []routing.Capability{
			{Model: target.ProviderModel, Operation: "generation", Surface: "openai", Mode: "unary"},
		}
		provider.Slots = []routing.Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
		snapshot.Providers[provider.ID] = provider
	}
	route.Targets[0].Tags = []string{"budget"}
	route.Targets[1].Tags = []string{"premium"}
	route.Selectors = []routing.Selector{
		{ID: "enterprise", When: routing.Predicate{Attribution: map[string][]string{"tier": {"enterprise"}}}, Tags: []string{"premium"}},
		{ID: "eu_pinned", When: routing.Predicate{Attribution: map[string][]string{"env": {"eu"}}}, Tags: []string{"premium"}},
	}
	snapshot.Routes[route.Slug] = route
	s := NewAPI(&access.Server{}, Config{})

	for _, tc := range []struct {
		name         string
		attribution  map[string]string
		pinned       map[string]string
		wantAttempts int
		wantTarget   string
		wantTrace    []routing.SelectorOutcome
	}{
		{
			name:         "enterprise header matches first selector",
			attribution:  map[string]string{"tier": "enterprise"},
			wantAttempts: 1,
			wantTarget:   route.Targets[1].ID,
			wantTrace:    []routing.SelectorOutcome{{ID: "enterprise", Matched: true, Outcome: "matched"}},
		},
		{
			name:         "pinned env matches second selector",
			pinned:       map[string]string{"env": "eu"},
			wantAttempts: 1,
			wantTarget:   route.Targets[1].ID,
			wantTrace: []routing.SelectorOutcome{
				{ID: "enterprise", Matched: false, Outcome: "not_matched"},
				{ID: "eu_pinned", Matched: true, Outcome: "matched"},
			},
		},
		{
			name:         "unmatched falls through to all targets",
			attribution:  map[string]string{"tier": "free"},
			wantAttempts: 2,
			wantTrace: []routing.SelectorOutcome{
				{ID: "enterprise", Matched: false, Outcome: "not_matched"},
				{ID: "eu_pinned", Matched: false, Outcome: "not_matched"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := testSimulationState(t)
			if len(tc.pinned) > 0 {
				state.authority.ID = uuid.NewString()
				state.authority.Policy.AllowedAttributionKeys = []string{"tier"}
				state.authority.Policy.AttributionDefaults = tc.pinned
			}
			input := simulationInput{
				Operation: "generation",
				Request:   json.RawMessage(`{"model":"review","messages":[{"role":"user","content":"hello"}]}`),
				simulationOptions: simulationOptions{
					Surface:     "openai",
					Mode:        "unary",
					Attribution: tc.attribution,
				},
			}
			sim, err := s.newSimulation(state, snapshot, route, input)
			if err != nil {
				t.Fatal(err)
			}
			leg, err := sim.leg(route, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(leg.plan.Selectors, tc.wantTrace) {
				t.Fatalf("simulation selector trace = %+v, want %+v", leg.plan.Selectors, tc.wantTrace)
			}
			if len(leg.plan.Attempts) != tc.wantAttempts || (tc.wantTarget != "" && leg.plan.Attempts[0].TargetID != tc.wantTarget) {
				t.Fatalf("simulation selected %+v, want %d attempts (target %q)", leg.plan.Attempts, tc.wantAttempts, tc.wantTarget)
			}

			// Verify live gateway planning with the same resolved attribution produces the exact same trace.
			gatewayFeatures := routing.DescribeRequest("generation", "unary", nil, nil, sim.key.Attribution)
			gatewayPlan, err := routing.Select(snapshot, route.Slug, "generation", "openai", "unary", nil, routing.Options{
				Features: gatewayFeatures,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(gatewayPlan.Selectors, leg.plan.Selectors) {
				t.Fatalf("gateway selector trace %+v != simulation trace %+v", gatewayPlan.Selectors, leg.plan.Selectors)
			}
		})
	}
}
