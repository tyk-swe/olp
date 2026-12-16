package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func planningFixture() (Snapshot, string, []string) {
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	s := Snapshot{Generation: Generation{ID: uuid.NewString()}, Providers: map[string]Provider{}, Routes: map[string]Route{}}
	routeID := uuid.NewString()
	route := Route{ID: routeID, Slug: "team-model", RoutingID: routeID, OverallTimeout: 3000, MaxAttempts: 3, Operations: []string{"generation"}, Fidelity: RouteFidelity{Mode: FidelityTransformed}}
	for i, id := range ids {
		target := uuid.NewString()
		s.Providers[id] = Provider{
			ID: id, Name: id, Enabled: true, RevisionID: uuid.NewString(),
			Identity:     config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
			Options:      config.Options[string]{VendorID: "openai"},
			Capabilities: []Capability{{Model: "wire-model", Operation: "generation", Surface: "openai", Mode: "unary"}},
		}
		route.Targets = append(route.Targets, Target{ID: target, RoutingID: target, ProviderID: id, ProviderModel: "wire-model", Weight: int64(i + 1), Timeout: 1000})
	}
	s.Routes[route.Slug] = route
	return s, route.Slug, ids
}
func TestPoliciesIntersectUnknownFactsAndPublishedLimits(t *testing.T) {
	s, slug, ids := planningFixture()
	now := time.Now()
	metadata, _ := json.Marshal(ModelMetadata{Region: new("eu"), ZeroDataRetention: new(true), DataCollection: new(false), Source: new("contract"), ObservedAt: &now, SupportedParameters: &[]string{"temperature"}})
	p := s.Providers[ids[0]]
	p.Models = map[string]json.RawMessage{"wire-model": metadata}
	s.Providers[p.ID] = p
	s.InstallationPolicy = &Policy{Constraints: Preferences{Regions: []string{"eu"}, RequireZeroDataRetention: new(true), RequireParameters: new(true)}}
	if err := s.Compile(); err != nil {
		t.Fatal(err)
	}
	plan, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), Options{Parameters: Listed([]string{"temperature"}), Now: now})
	if e != nil || len(plan.Attempts) != 1 || plan.Attempts[0].ProviderID != ids[0] {
		t.Fatalf("facts: %+v %v", plan, e)
	}
	plan, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), Options{Preferences: &Preferences{Only: []string{"provider:" + ids[1]}}, Now: now})
	if e != nil || len(plan.Attempts) != 0 {
		t.Fatalf("request expanded parent policy: %+v %v", plan, e)
	}
	if _, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), Options{Preferences: &Preferences{MaxAttempts: new(4)}}); e == nil {
		t.Fatal("expanded route attempt budget")
	}
	s.InstallationPolicy = &Policy{AllowedStrategies: []string{"weighted"}}
	if _, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), Options{Preferences: &Preferences{Strategy: new("price")}}); e == nil {
		t.Fatal("expanded strategy permission")
	}
	if parsed, e := ParsePreferences([]byte(`{"strategy":"price","deadline":9000,"max_price":{"input_per_million":"1.00","future_unit":"2.00"}}`)); e != nil || parsed.Strategy == nil || *parsed.Strategy != "price" {
		t.Fatalf("ParsePreferences rejected forward-compatible controls: %+v %v", parsed, e)
	}
	for _, payload := range []string{
		`{"only":["anything"]}`,
		`{"max_price":{"input_per_million":"1e9"}}`,
		`{"strategy":"price"} {}`,
		`null`,
	} {
		if _, e = ParsePreferences([]byte(payload)); e == nil {
			t.Fatalf("accepted invalid controls %s", payload)
		}
	}
}

func TestProviderSelectorsMatchEquivalentUUIDs(t *testing.T) {
	t.Parallel()
	s, slug, ids := planningFixture()
	selector := "provider:" + strings.ToUpper(strings.ReplaceAll(ids[1], "-", ""))
	preferences := &Preferences{Only: []string{selector}}
	plan, err := Select(&s, slug, "generation", "openai", "unary", nil, Options{Preferences: preferences})
	if err != nil || !slices.Equal(attemptProviders(plan), ids[1:2]) {
		t.Fatalf("selector %s chose %v, want %s, error %v", selector, attemptProviders(plan), ids[1], err)
	}
}

func TestModelFactsFollowSnapshotRecompilation(t *testing.T) {
	snapshot, slug, ids := planningFixture()
	provider := snapshot.Providers[ids[0]]
	provider.Models = map[string]json.RawMessage{"wire-model": json.RawMessage(`{"context_length":2048,"max_output_tokens":1024,"supported_parameters":["response_format"]}`)}
	snapshot.Providers[ids[0]] = provider
	options := Options{Now: time.Unix(1700000000, 0), Preferences: &Preferences{Only: []string{"provider:" + ids[0]}}, TokenDemand: &TokenDemand{EstimatedInputTokens: 512}}
	before, err := Select(&snapshot, slug, "generation", "openai", "unary", []byte("seed"), options)
	if err != nil || len(before.Attempts) != 1 {
		t.Fatalf("initial plan %+v, error %v", before, err)
	}
	digest, err := snapshot.Digest()
	if err != nil {
		t.Fatal(err)
	}
	capabilityRoute := snapshot.Routes[slug]
	capabilityRoute.Targets = capabilityRoute.Targets[:1]
	capabilities := EffectiveCapabilities(&snapshot, capabilityRoute)
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	compiled, err := Select(&snapshot, slug, "generation", "openai", "unary", []byte("seed"), options)
	if err != nil || !reflect.DeepEqual(before, compiled) {
		t.Fatalf("compilation changed planning: %+v, error %v", compiled, err)
	}
	if got, err := snapshot.Digest(); err != nil || got != digest {
		t.Fatalf("compilation changed snapshot digest: %s, error %v", got, err)
	}
	if got := EffectiveCapabilities(&snapshot, capabilityRoute); !reflect.DeepEqual(got, capabilities) {
		t.Fatalf("compilation changed capabilities: %+v", got)
	}
	clone := snapshot.Clone()
	clone.Providers[ids[0]].Models["wire-model"] = json.RawMessage(`{"context_length":256,"input_modalities":[],"supported_parameters":[]}`)
	for _, compile := range []bool{false, true} {
		if compile {
			if err := clone.Compile(); err != nil {
				t.Fatal(err)
			}
		}
		changed, err := Select(clone, slug, "generation", "openai", "unary", []byte("seed"), options)
		decision := slices.IndexFunc(changed.Decisions, func(d Decision) bool { return d.ProviderID == ids[0] })
		if err != nil || len(changed.Attempts) != 0 || decision < 0 || changed.Decisions[decision].Reason == nil || *changed.Decisions[decision].Reason != "context_length_exceeded" {
			t.Fatalf("new model limit was ignored: %+v, error %v", changed, err)
		}
		facts, valid := clone.Providers[ids[0]].Metadata("wire-model")
		if !valid || facts.SupportedParameters == nil || len(*facts.SupportedParameters) != 0 {
			t.Fatal("new model parameter declaration was ignored")
		}
		got := EffectiveCapabilities(clone, capabilityRoute)
		if !reflect.DeepEqual(got.SupportedParameters, &[]string{}) || slices.Contains(got.Unknown, "supported_parameters") || !slices.Contains(got.Unknown, "input_modalities") {
			t.Fatalf("expected known empty parameters and unknown input modalities, got %+v", got)
		}
	}
	clone.Providers[ids[0]].Models["wire-model"] = provider.Models["wire-model"]
	if err := clone.Compile(); err != nil {
		t.Fatal(err)
	}
	for _, current := range []*Snapshot{&snapshot, clone} {
		plan, err := Select(current, slug, "generation", "openai", "unary", []byte("seed"), options)
		if err != nil || !reflect.DeepEqual(plan, before) {
			t.Fatalf("model facts leaked between snapshots or remained stale: %+v, error %v", plan, err)
		}
	}
}

func TestSnapshotRecompilationDropsRemovedCapabilities(t *testing.T) {
	t.Parallel()
	snapshot, slug, ids := planningFixture()
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	provider := snapshot.Providers[ids[0]]
	provider.Capabilities = nil
	snapshot.Providers[provider.ID] = provider
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	plan, err := Select(snapshot.ReadOnly(), slug, "generation", "openai", "unary", nil, Options{})
	if err != nil || len(plan.Attempts) != 2 || slices.Contains(attemptProviders(plan), provider.ID) {
		t.Fatalf("after removing capabilities for %s, attempts were %v, error %v", provider.ID, attemptProviders(plan), err)
	}
}

func TestPricePriorityFallbackAndPerformanceShareOneOrdering(t *testing.T) {
	s, slug, ids := planningFixture()
	now := time.Now()
	inputs := signals.Data{RefreshedAt: now, Performance: map[string]signals.Performance{}}
	for i, id := range ids[:2] {
		amount := []string{"0.000000000002", "0.000000000001"}[i]
		inputs.Prices = append(inputs.Prices, *rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderID: &id, ProviderKind: "openai", Model: "wire-model", Operation: "generation", TokenRates: rates.TokenRates{InputPerMillion: &amount, OutputPerMillion: &amount}, Currency: "USD"}, RevisionID: uuid.NewString(), Revision: 1, EffectiveAt: now.Add(-time.Hour)}))
	}
	options := Options{Inputs: signals.New(inputs), Now: now, Preferences: &Preferences{Strategy: new("price")}}
	plan, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), options)
	if e != nil || len(plan.Attempts) != 3 || plan.Attempts[0].ProviderID != ids[1] || plan.Attempts[2].ProviderID != ids[2] {
		t.Fatalf("exact prices: %+v %v", plan, e)
	}
	t.Run("equivalent prices keep rendezvous order", func(t *testing.T) {
		tied := signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{
			inputs.Prices[0],
			*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderID: &ids[1], ProviderKind: "openai", Model: "wire-model", Operation: "generation", TokenRates: rates.TokenRates{InputPerMillion: new("0.0000000000010"), OutputPerMillion: new("0.00000000000300")}, Currency: "USD"}, EffectiveAt: now.Add(-time.Hour)}),
		}})
		for _, seed := range []string{"a", "b", "c", "d"} {
			weighted, err := Select(&s, slug, "generation", "openai", "unary", []byte(seed), Options{Now: now})
			if err != nil {
				t.Fatal(err)
			}
			want := slices.DeleteFunc(attemptProviders(weighted), func(id string) bool { return id == ids[2] })
			plan, err := Select(&s, slug, "generation", "openai", "unary", []byte(seed), Options{Inputs: tied, Now: now, Preferences: options.Preferences})
			if err != nil || !slices.Equal(attemptProviders(plan), append(want, ids[2])) {
				t.Fatalf("seed %q: price attempts %v, weighted attempts %v, error %v", seed, attemptProviders(plan), attemptProviders(weighted), err)
			}
		}
	})
	route := s.Routes[slug]
	route.Targets[0].Priority = -1
	s.Routes[slug] = route
	plan, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), options)
	if e != nil || plan.Attempts[0].ProviderID != ids[0] {
		t.Fatal("strategy escaped priority tier")
	}
	options.Preferences = &Preferences{Order: []string{"provider:" + ids[2]}, AllowFallbacks: new(false)}
	plan, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), options)
	if e != nil || len(plan.Attempts) != 1 || plan.Attempts[0].ProviderID != ids[2] {
		t.Fatal("explicit fallback boundary ignored")
	}
	route.Targets[0].Priority = 0
	s.Routes[slug] = route
	inputs.Performance[signals.PerformanceKey(ids[1], "wire-model", "generation", "unary")] = signals.Performance{SampleCount: 20, LatencyMS: 5, ObservedAt: now}
	options.Inputs = signals.New(inputs)
	options.Preferences = &Preferences{Strategy: new("latency")}
	plan, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), options)
	if e != nil || plan.Attempts[0].ProviderID != ids[1] {
		t.Fatalf("performance: %+v %v", plan, e)
	}
	options.Now = now.Add(61 * time.Second)
	plan, e = Select(&s, slug, "generation", "openai", "unary", []byte("seed"), options)
	if e != nil {
		t.Fatal(e)
	}
	for _, decision := range plan.Decisions {
		if decision.Performance != nil {
			t.Fatal("stale metric used")
		}
	}
}

func TestDecisionPriceStrategyUsesTokenRates(t *testing.T) {
	s, slug, ids := planningFixture()
	route := s.Routes[slug]
	route.Operations = []string{"decision"}
	s.Routes[slug] = route
	for id, p := range s.Providers {
		p.Capabilities[0].Operation = "decision"
		s.Providers[id] = p
	}
	now := time.Now()
	inputs := signals.Data{RefreshedAt: now}
	for i, id := range ids[:2] {
		amount := []string{"2", "1"}[i]
		inputs.Prices = append(inputs.Prices, *rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderID: &id, ProviderKind: "openai", Model: "wire-model", Operation: "decision", TokenRates: rates.TokenRates{InputPerMillion: &amount, OutputPerMillion: &amount}, Currency: "USD"}, EffectiveAt: now.Add(-time.Hour)}))
	}
	if cheap, expensive := inputs.Prices[1].Scalar("decision"), inputs.Prices[0].Scalar("decision"); cheap == nil || expensive == nil || cheap.Cmp(expensive) >= 0 {
		t.Fatal("decision token rates did not produce ordered scalar prices")
	}
	plan, err := Select(&s, slug, "decision", "openai", "unary", []byte("seed"), Options{Inputs: signals.New(inputs), Now: now, Preferences: &Preferences{Strategy: new("price")}})
	if err != nil || len(plan.Attempts) != 3 || plan.Attempts[0].ProviderID != ids[1] || plan.Attempts[2].ProviderID != ids[2] {
		t.Fatalf("decision token-price order: %+v %v", plan, err)
	}
}

func TestThroughputStrategyOrdersProvidersByMeasuredThroughput(t *testing.T) {
	snapshot, slug, ids := planningFixture()
	now := time.Now()
	inputs := signals.New(signals.Data{
		RefreshedAt: now,
		Performance: map[string]signals.Performance{
			signals.PerformanceKey(ids[0], "wire-model", "generation", "unary"): {SampleCount: 20, LatencyMS: 5, Throughput: new(10.0), ObservedAt: now},
			signals.PerformanceKey(ids[1], "wire-model", "generation", "unary"): {SampleCount: 20, LatencyMS: 5, Throughput: new(20.0), ObservedAt: now},
		},
	})
	plan, err := Select(&snapshot, slug, "generation", "openai", "unary", []byte("seed"), Options{
		Inputs: inputs, Now: now, Preferences: &Preferences{Strategy: new("throughput")},
	})
	if err != nil || len(plan.Attempts) != 3 || plan.Attempts[0].ProviderID != ids[1] || plan.Attempts[1].ProviderID != ids[0] || plan.Attempts[2].ProviderID != ids[2] {
		t.Fatalf("throughput order: %+v %v", plan, err)
	}
}

func TestLatencyStrategyOrdersProvidersByMeasuredLatency(t *testing.T) {
	snapshot, slug, _ := planningFixture()
	now := time.Now()
	weighted, err := Select(&snapshot, slug, "generation", "openai", "unary", []byte("seed"), Options{Now: now})
	if err != nil || len(weighted.Attempts) != 3 {
		t.Fatalf("weighted plan: %+v %v", weighted, err)
	}
	slow, fast, unknown := weighted.Attempts[0].ProviderID, weighted.Attempts[1].ProviderID, weighted.Attempts[2].ProviderID
	inputs := signals.New(signals.Data{
		RefreshedAt: now,
		Performance: map[string]signals.Performance{
			signals.PerformanceKey(slow, "wire-model", "generation", "unary"): {SampleCount: 20, LatencyMS: 10, ObservedAt: now},
			signals.PerformanceKey(fast, "wire-model", "generation", "unary"): {SampleCount: 20, LatencyMS: 5, ObservedAt: now},
		},
	})
	plan, err := Select(&snapshot, slug, "generation", "openai", "unary", []byte("seed"), Options{
		Inputs: inputs, Now: now, Preferences: &Preferences{Strategy: new("latency")},
	})
	if err != nil || len(plan.Attempts) != 3 || plan.Attempts[0].ProviderID != fast || plan.Attempts[1].ProviderID != slow || plan.Attempts[2].ProviderID != unknown {
		t.Fatalf("latency order: %+v %v", plan, err)
	}
}

func TestPublishedRoutingOwnsConfigurationAndReturnedValues(t *testing.T) {
	snapshot, slug, ids := planningFixture()
	provider := snapshot.Providers[ids[0]]
	provider.Models = map[string]json.RawMessage{"wire-model": json.RawMessage(`{"context_length":2048,"max_output_tokens":1024,"supported_parameters":["response_format"]}`)}
	snapshot.Providers[ids[0]] = provider
	published, err := snapshot.CompiledView()
	if err != nil {
		t.Fatal(err)
	}
	options := Options{Preferences: &Preferences{Only: []string{"provider:" + ids[0]}}, TokenDemand: &TokenDemand{EstimatedInputTokens: 512}}
	before, err := Select(published, slug, "generation", "openai", "unary", []byte("seed"), options)
	if err != nil || len(before.Attempts) != 1 {
		t.Fatalf("initial plan %+v, error %v", before, err)
	}
	snapshot.Providers[ids[0]].Models["wire-model"] = json.RawMessage(`{"context_length":1}`)
	snapshot.Routes[slug].Targets[0].ProviderID = "missing"
	providerView, ok := published.LookupProvider(ids[0])
	if !ok {
		t.Fatal("missing published provider")
	}
	borrowed := providerView.Clone()
	borrowed.Models["wire-model"] = json.RawMessage(`{"context_length":1}`)
	borrowed.Capabilities[0].Operation = "unsupported"
	facts, ok := borrowed.Metadata("wire-model")
	if !ok {
		t.Fatal("published model facts are unavailable")
	}
	*facts.ContextLength = 1
	routeView, ok := published.LookupRoute(slug)
	if !ok {
		t.Fatal("missing published route")
	}
	routeView.Clone().Targets[0].ProviderID = "missing"
	after, err := Select(published, slug, "generation", "openai", "unary", []byte("seed"), options)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("borrowed values changed published routing, plan %+v, error %v", after, err)
	}
}

func TestWithRouteDetachesConfiguration(t *testing.T) {
	snapshot, slug, _ := planningFixture()
	published := snapshot.ReadOnly()
	route := published.Route(slug)
	route.Toolsets = []string{"original"}
	route.RunLimits = &limits.WorkflowBounds{MaxToolCalls: new(int64(3))}
	derived := published.WithRoute(route)

	route.Toolsets[0] = "changed"
	*route.RunLimits.MaxToolCalls = 1
	found, ok := derived.FindRoute(slug)
	if !ok || found.Toolsets[0] != "original" || *found.RunLimits.MaxToolCalls != 3 {
		t.Fatalf("replacing the route retained mutable input: %+v", found.Behavior)
	}
}

func boundedCostOptions(now time.Time, prices map[string][2]string, demand TokenDemand, preferences Preferences) Options {
	inputs := signals.Data{RefreshedAt: now}
	for id, rate := range prices {
		input, output := rate[0], rate[1]
		inputs.Prices = append(inputs.Prices, *rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderID: &id, ProviderKind: "openai", Model: "wire-model", Operation: "generation", TokenRates: rates.TokenRates{InputPerMillion: &input, OutputPerMillion: &output}, Currency: "USD"}, RevisionID: uuid.NewString(), Revision: 1, EffectiveAt: now.Add(-time.Hour)}))
	}
	return Options{Inputs: signals.New(inputs), Now: now, TokenDemand: &demand, EstimateCost: true, Preferences: &preferences}
}

func attemptProviders(plan Plan) []string {
	providers := make([]string, 0, len(plan.Attempts))
	for _, attempt := range plan.Attempts {
		providers = append(providers, attempt.ProviderID)
	}
	return providers
}

func decisionFor(plan Plan, provider string) Decision {
	for _, decision := range plan.Decisions {
		if decision.ProviderID == provider {
			return decision
		}
	}
	return Decision{}
}

func TestSelectorSavingsCompareOnlyAvailableAlternatives(t *testing.T) {
	t.Parallel()
	s, slug, ids := planningFixture()
	route := s.Routes[slug]
	route.Targets[0].Tags = []string{"small"}
	route.Selectors = []Selector{{ID: "choose", Tags: []string{"small"}}}
	s.Routes[slug] = route
	for _, id := range ids {
		provider := s.Providers[id]
		provider.Slots = []Slot{{ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: new(uuid.NewString())}}
		s.Providers[id] = provider
	}
	prices := map[string][2]string{ids[0]: {"1", "1"}, ids[1]: {"2", "2"}, ids[2]: {"3", "3"}}
	for _, tc := range []struct {
		name    string
		slot    Slot
		maxCost *string
	}{
		{"different route", Slot{AllowedRoutes: []string{"other"}}, nil},
		{"exhausted budget", Slot{Limits: Limits{Supply: Supply{DailyCostLimit: new("10")}}}, nil},
		{"cost ceiling", Slot{}, new("0.00002")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := boundedCostOptions(time.Now(), prices, TokenDemand{MaxOutputTokens: new(int64(10))}, Preferences{MaxCost: tc.maxCost})
			options.CheckSlots, options.Features = true, &Features{}
			slot := tc.slot
			slot.ID, slot.Enabled, slot.Weight, slot.CredentialID = uuid.NewString(), true, 1, new(uuid.NewString())
			s.Providers[ids[2]].Slots[0] = slot
			options.Supply = supplyFunc(func(SupplyQuery) *SupplyState {
				return &SupplyState{Spend: map[string]Spend{slot.ID: SpendExhausted}}
			})
			plan, err := Select(&s, slug, "generation", "openai", "unary", nil, options)
			if err != nil || !slices.Equal(attemptProviders(plan), ids[:1]) || plan.Baseline == nil || plan.Baseline.ProviderID != ids[1] {
				t.Fatalf("attempts %v, baseline %+v, want alternative %s, error %v", attemptProviders(plan), plan.Baseline, ids[1], err)
			}
		})
	}
}

func TestBoundedCostOrdersByUpperEstimateWithinTier(t *testing.T) {
	s, slug, ids := planningFixture()
	now := time.Now()
	prices := map[string][2]string{ids[0]: {"1", "10"}, ids[1]: {"4", "2"}}
	for _, mix := range []struct {
		name          string
		input, output int64
		order         []string
		maximums      [2]string
	}{
		{"long prompt", 10000, 1000, []string{ids[0], ids[1], ids[2]}, [2]string{"0.02", "0.042"}},
		{"long answer", 1000, 10000, []string{ids[1], ids[0], ids[2]}, [2]string{"0.101", "0.024"}},
	} {
		plan, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), boundedCostOptions(now, prices, TokenDemand{EstimatedInputTokens: mix.input, MaxOutputTokens: &mix.output}, Preferences{Strategy: new("bounded_cost")}))
		if e != nil || !slices.Equal(attemptProviders(plan), mix.order) {
			t.Fatalf("%s order: %v %v", mix.name, attemptProviders(plan), e)
		}
		for i, maximum := range mix.maximums {
			got := decisionFor(plan, ids[i])
			if got.EstimatedCost == nil || got.EstimatedCost.Maximum != maximum || *got.EstimatedCost.PricedInputTokens != mix.input || *got.EstimatedCost.ReservedOutputTokens != mix.output || got.BoundedCostFallbackReason != nil || got.MaxCost != nil {
				t.Fatalf("%s ranked decision: %+v", mix.name, got)
			}
		}
		if unknown := decisionFor(plan, ids[2]); unknown.BoundedCostFallbackReason == nil || *unknown.BoundedCostFallbackReason != "cost_bound_unknown" {
			t.Fatalf("%s unpriced decision: %+v", mix.name, unknown)
		}
	}
	price, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), boundedCostOptions(now, prices, TokenDemand{EstimatedInputTokens: 10000, MaxOutputTokens: new(int64(1000))}, Preferences{Strategy: new("price")}))
	if e != nil || attemptProviders(price)[0] != ids[1] {
		t.Fatalf("price strategy order: %v %v", attemptProviders(price), e)
	}
	route := s.Routes[slug]
	route.Targets[1].Priority = -1
	s.Routes[slug] = route
	tiered, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), boundedCostOptions(now, prices, TokenDemand{EstimatedInputTokens: 10000, MaxOutputTokens: new(int64(1000))}, Preferences{Strategy: new("bounded_cost")}))
	if e != nil || attemptProviders(tiered)[0] != ids[1] {
		t.Fatalf("bounded cost escaped priority tier: %v %v", attemptProviders(tiered), e)
	}
	if reason := decisionFor(tiered, ids[1]).BoundedCostFallbackReason; reason != nil {
		t.Fatalf("singleton priority tier: unexpected fallback %q", *reason)
	}
	for _, id := range []string{ids[0], ids[2]} {
		reason := decisionFor(tiered, id).BoundedCostFallbackReason
		if reason == nil || *reason != "insufficient_cost_bounds" {
			t.Fatalf("provider %s: expected insufficient cost bounds, got %+v", id, decisionFor(tiered, id))
		}
	}
}

func TestBoundedCostReportsCeilingApartFromEstimate(t *testing.T) {
	s, slug, ids := planningFixture()
	prices := map[string][2]string{ids[0]: {"1", "10"}, ids[1]: {"4", "2"}}
	plan, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), boundedCostOptions(time.Now(), prices, TokenDemand{EstimatedInputTokens: 10000, MaxOutputTokens: new(int64(1000))}, Preferences{Strategy: new("bounded_cost"), MaxCost: new("0.025")}))
	if e != nil || !slices.Equal(attemptProviders(plan), []string{ids[0]}) {
		t.Fatalf("ceiling attempts: %v %v", attemptProviders(plan), e)
	}
	unknown := decisionFor(plan, ids[2])
	if unknown.Eligible || unknown.Reason == nil || *unknown.Reason != "cost_limit_exceeded" || unknown.EstimatedCost != nil {
		t.Fatalf("unknown price admitted or estimated: %+v", unknown)
	}
	excluded := decisionFor(plan, ids[1])
	if excluded.Reason == nil || *excluded.Reason != "cost_limit_exceeded" || excluded.EstimatedCost == nil || excluded.EstimatedCost.Maximum != "0.042" {
		t.Fatalf("excluded decision: %+v", excluded)
	}
	for _, decision := range plan.Decisions {
		if decision.MaxCost == nil || *decision.MaxCost != "0.025" {
			t.Fatalf("effective ceiling missing: %+v", decision)
		}
	}
}

func TestPreparedUsageDrivesEstimateCeilingAndOrder(t *testing.T) {
	t.Parallel()
	s, slug, ids := planningFixture()
	prices := map[string][2]string{ids[0]: {"1", "1"}, ids[1]: {"2", "2"}, ids[2]: {"3", "3"}}
	options := boundedCostOptions(time.Now(), prices, TokenDemand{EstimatedInputTokens: 4}, Preferences{Strategy: new("bounded_cost"), MaxCost: new("0.002")})
	options.Prepare = func(provider Provider, _ Target) (*CandidatePreparation, error) {
		output := map[string]int64{ids[0]: 3000, ids[1]: 500, ids[2]: 100}[provider.ID]
		return &CandidatePreparation{Demand: &TokenDemand{EstimatedInputTokens: 2}, Pricing: TokenExposure(4, output)}, nil
	}
	for _, preview := range []bool{true, false} {
		request := options
		request.EstimateCost = preview
		plan, err := Select(&s, slug, "generation", "openai", "unary", nil, request)
		if err != nil || !slices.Equal(attemptProviders(plan), []string{ids[2], ids[1]}) {
			t.Fatalf("preview %v ordered %v, error %v", preview, attemptProviders(plan), err)
		}
		refused := decisionFor(plan, ids[0])
		if refused.Reason == nil || *refused.Reason != "cost_limit_exceeded" {
			t.Fatalf("expected prepared request to exceed ceiling, got %+v", refused)
		}
		if preview && (refused.EstimatedCost == nil || refused.EstimatedCost.Minimum != "0.000002" || refused.EstimatedCost.Maximum != "0.003004") {
			t.Fatalf("expected the effective input floor and full exposure on refusal, got %+v", refused.EstimatedCost)
		}
	}
}

func TestSearchCeilingUsesFixedRequestPrice(t *testing.T) {
	t.Parallel()
	s, slug, ids := planningFixture()
	route := s.Routes[slug]
	route.Operations = []string{"search"}
	s.Routes[slug] = route
	for _, id := range ids {
		p := s.Providers[id]
		p.Capabilities = []Capability{{Model: "wire-model", Operation: "search", Surface: "openai", Mode: "unary"}}
		s.Providers[id] = p
	}
	now := time.Now()
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: "openai", Model: "wire-model", Operation: "search", PerRequest: new("0.1"), Currency: "USD"}, RevisionID: uuid.NewString(), Revision: 1, EffectiveAt: now.Add(-time.Hour)})
	inputs := signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{*price}})
	for _, ceiling := range []string{"0.1", "0.09"} {
		plan, err := Select(&s, slug, "search", "openai", "unary", nil, Options{Inputs: inputs, Now: now, EstimateCost: true, Preferences: &Preferences{MaxCost: &ceiling}})
		if err != nil || len(plan.Decisions) != len(ids) {
			t.Fatalf("search planning: %+v %v", plan, err)
		}
		for _, d := range plan.Decisions {
			if d.Eligible != (ceiling == "0.1") || d.EstimatedCost == nil || d.EstimatedCost.Minimum != "0.1" || d.EstimatedCost.Maximum != "0.1" || d.EstimatedCost.ReservedOutputTokens != nil {
				t.Fatalf("ceiling %s: eligible %v, estimate %+v", ceiling, d.Eligible, d.EstimatedCost)
			}
		}
	}
}

func TestBoundedCostKeepsWeightedOrderWithoutTwoBounds(t *testing.T) {
	s, slug, ids := planningFixture()
	now := time.Now()
	demand := TokenDemand{EstimatedInputTokens: 10000, MaxOutputTokens: new(int64(1000))}
	for _, prices := range []map[string][2]string{{}, {ids[0]: {"1", "10"}}} {
		weighted, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), boundedCostOptions(now, prices, demand, Preferences{Strategy: new("weighted")}))
		if e != nil {
			t.Fatal(e)
		}
		plan, e := Select(&s, slug, "generation", "openai", "unary", []byte("seed"), boundedCostOptions(now, prices, demand, Preferences{Strategy: new("bounded_cost")}))
		if e != nil || !slices.Equal(attemptProviders(plan), attemptProviders(weighted)) {
			t.Fatalf("%d bounds: bounded %v weighted %v %v", len(prices), attemptProviders(plan), attemptProviders(weighted), e)
		}
		for _, decision := range plan.Decisions {
			if decision.BoundedCostFallbackReason == nil || *decision.BoundedCostFallbackReason != "insufficient_cost_bounds" {
				t.Fatalf("%d bounds fallback unexplained: %+v", len(prices), decision)
			}
		}
	}
	tied := map[string][2]string{ids[0]: {"1", "10"}, ids[1]: {"1", "10"}, ids[2]: {"1", "10"}}
	for _, seed := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		weighted, e := Select(&s, slug, "generation", "openai", "unary", []byte(seed), boundedCostOptions(now, tied, demand, Preferences{Strategy: new("weighted")}))
		if e != nil {
			t.Fatal(e)
		}
		plan, e := Select(&s, slug, "generation", "openai", "unary", []byte(seed), boundedCostOptions(now, tied, demand, Preferences{Strategy: new("bounded_cost")}))
		if e != nil || !slices.Equal(attemptProviders(plan), attemptProviders(weighted)) {
			t.Fatalf("tie on seed %s: bounded %v weighted %v %v", seed, attemptProviders(plan), attemptProviders(weighted), e)
		}
	}
}

func TestResolvePolicyDigestAndSortedJSONRoundTrip(t *testing.T) {
	empty, err := resolvePolicy(nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rawEmpty, err := json.Marshal([]any{nil, nil, nil, nil})
	if err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256(rawEmpty)
	if want := hex.EncodeToString(wantHash[:]); empty.Digest != want {
		t.Fatalf("empty policy digest = %q, want %q", empty.Digest, want)
	}
	policy := Policy{
		AllowedStrategies: []string{"bounded_cost", "weighted"},
		Constraints: Preferences{
			Regions:                  []string{"us"},
			Ignore:                   []string{"p1"},
			DenyDataCollection:       new(true),
			RequireParameters:        new(true),
			RequireZeroDataRetention: new(true),
			MaxCost:                  new("0.10"),
		},
		Defaults: Preferences{
			Strategy:                 new("bounded_cost"),
			AllowFallbacks:           new(true),
			DenyDataCollection:       new(false),
			Order:                    []string{"p2"},
			Only:                     []string{"p2"},
			Ignore:                   []string{},
			Quantizations:            []string{"fp16"},
			Regions:                  []string{"eu"},
			PreferredMinThroughput:   new(int64(100)),
			RequireParameters:        new(false),
			RequireZeroDataRetention: new(false),
			MaxPrice:                 json.RawMessage(`{"output_per_million":"2.0","input_per_million":"1.5"}`),
			MaxCost:                  new("0.05"),
			MaxAttempts:              new(3),
			Priority:                 new("high"),
		},
	}
	encoded, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Policy
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	reencoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(reencoded) != string(encoded) {
		t.Fatalf("policy JSON round-trip mismatch:\ngot:  %s\nwant: %s", reencoded, encoded)
	}
	var asMap map[string]any
	if err := json.Unmarshal(encoded, &asMap); err != nil {
		t.Fatal(err)
	}
	sorted, err := json.Marshal(asMap)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != string(sorted) {
		t.Fatalf("policy JSON is not canonically sorted:\ngot:  %s\nwant: %s", encoded, sorted)
	}
	first, err := resolvePolicy(nil, nil, nil, &Preferences{MaxPrice: json.RawMessage(`{"output_per_million":"2.0","input_per_million":"1.5"}`)})
	if err != nil {
		t.Fatal(err)
	}
	second, err := resolvePolicy(nil, nil, nil, &Preferences{MaxPrice: json.RawMessage(`{"input_per_million":"1.5","output_per_million":"2.0"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if first.Digest != second.Digest {
		t.Fatalf("equivalent max_price key orders produced different digests: %q vs %q", first.Digest, second.Digest)
	}
}

func TestCheckPreparedAndInvalidCeilingsFailClosed(t *testing.T) {
	provider := Provider{
		ID: "p1",
		Options: config.Options[string]{
			Models: map[string]json.RawMessage{
				"m1": json.RawMessage(`{"context_length":100,"max_output_tokens":50,"supported_parameters":["temperature"]}`),
			},
		},
	}
	reqParams := true
	policy, err := resolvePolicy(nil, &Policy{Constraints: Preferences{RequireParameters: &reqParams}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reason := CheckPrepared(policy, provider, "m1", nil, &CandidatePreparation{
		Demand: &TokenDemand{EstimatedInputTokens: 120},
	}); reason != "context_length_exceeded" {
		t.Fatalf("CheckPrepared context overflow = %q, want context_length_exceeded", reason)
	}
	if reason := CheckPrepared(policy, provider, "m1", nil, &CandidatePreparation{
		Demand:     &TokenDemand{EstimatedInputTokens: 10},
		Parameters: Listed([]string{"top_k"}),
	}); reason != "parameter_not_supported" {
		t.Fatalf("CheckPrepared unsupported param = %q, want parameter_not_supported", reason)
	}

	invalidPricePolicy, err := resolvePolicy(nil, &Policy{Constraints: Preferences{MaxPrice: json.RawMessage(`{"input_per_million":"not-a-number"}`)}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	price := &rates.RoutingPrice{Price: rates.Price{TokenRates: rates.TokenRates{InputPerMillion: new("1.0"), OutputPerMillion: new("1.0")}}}
	if reason := constraintReason(invalidPricePolicy, provider, ModelMetadata{}, price, nil); reason != "price_ceiling_exceeded_or_unknown" {
		t.Fatalf("invalid MaxPrice reason = %q, want price_ceiling_exceeded_or_unknown", reason)
	}
	if lessOrEqualRat(new("1.0"), parseRat(new("invalid"))) {
		t.Fatal("invalid MaxCost ceiling failed open")
	}
}

func TestSelectionCallbacksAndPlansDoNotEditPublishedInputs(t *testing.T) {
	t.Parallel()
	snapshot, slug, providers := planningFixture()
	id := providers[0]
	provider := snapshot.Providers[id]
	provider.Models = map[string]json.RawMessage{"wire-model": json.RawMessage(`{"context_length":8192}`)}
	snapshot.Providers[id] = provider
	route := snapshot.Routes[slug]
	route.Targets[0].Tags = []string{"chosen"}
	route.Selectors = []Selector{{ID: "pick", Tags: []string{"chosen"}, When: Predicate{Plugin: &PluginPredicate{Digest: strings.Repeat("a", 64)}}}}
	route.Policy = &Policy{AllowedStrategies: []string{"weighted"}, Defaults: Preferences{Order: []string{"provider:" + id}}}
	snapshot.Routes[slug] = route
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
	view := snapshot.ReadOnly()
	selectOnce := func(options Options) Plan {
		t.Helper()
		result, err := Select(view, slug, "generation", "openai", "unary", []byte("affinity"), options)
		if err != nil || len(result.Attempts) != 1 || result.Attempts[0].ProviderID != id || result.Selected() != "pick" {
			t.Fatalf("selection changed: %+v, %v", result, err)
		}
		return result
	}
	digest, err := view.Digest()
	if err != nil {
		t.Fatal(err)
	}
	options := Options{Features: &Features{}, Evaluate: func(s Selector) PredicateResult { return PredicateResult{Matched: true} }}
	want := selectOnce(options)
	mutating := options
	mutating.Evaluate = func(selector Selector) PredicateResult {
		selector.Tags[0] = "wrong"
		selector.When.Plugin.Digest = "wrong"
		return PredicateResult{Matched: true}
	}
	mutating.Prepare = func(provider Provider, target Target) (*CandidatePreparation, error) {
		provider.Capabilities[0].Operation = "invalid"
		provider.Models["wire-model"][0] = '!'
		target.Tags[0] = "wrong"
		return nil, nil
	}
	plan := selectOnce(mutating)
	plan.Policy.Allowed[0] = "invalid"
	plan.Policy.Preferences.Order[0] = "invalid"
	for _, decision := range plan.Decisions {
		if decision.Selector != nil {
			*decision.Selector = "invalid"
		}
		if decision.ContextLength != nil {
			*decision.ContextLength = 0
		}
	}
	snapshot.Routes[slug].Policy.Defaults.Order[0] = "invalid"
	if got := selectOnce(options); !reflect.DeepEqual(got, want) {
		t.Fatalf("next plan %+v, want %+v", got, want)
	}
	if current, err := view.Digest(); err != nil || current != digest {
		t.Fatalf("publication was changed by a selector: %v", err)
	}
}

func BenchmarkGuardrailSnapshot(b *testing.B) {
	for _, size := range []int{1000, 2000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, slug, _ := planningFixture()
			base := s.Routes[slug]
			delete(s.Routes, slug)
			for i := range 10 {
				r := base
				r.ID, r.Slug, r.ProjectID = uuid.NewString(), fmt.Sprintf("team-%d", i), new("project")
				s.Routes[r.Slug] = r
			}
			s.Guardrails = &guardrails.Registry{
				Definitions: map[string]guardrails.Revision{"revision": {ID: "revision", GuardrailID: "g", ProjectID: "project", Type: "builtin.keywords", Configuration: json.RawMessage(`{"words":["private"]}`), TimeoutMS: 100, OnError: guardrail.FailClosed}},
				Policies:    map[string]guardrails.PolicyRevision{"policy": {ID: "policy", ProjectID: "project", Entries: []guardrails.Entry{{RevisionID: "revision", GuardrailID: "g", Phase: guardrail.Input, Action: guardrail.Block}}}},
			}
			for range size {
				s.Guardrails.Attachments = append(s.Guardrails.Attachments, guardrails.Attachment{ID: uuid.NewString(), Scope: guardrail.KeyScope, ScopeID: uuid.NewString(), PolicyRevisionID: "policy"})
			}
			for b.Loop() {
				if err := s.Compile(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
