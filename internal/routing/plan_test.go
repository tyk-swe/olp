package routing

import (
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

func attemptProviders(plan Plan) []string {
	providers := make([]string, 0, len(plan.Attempts))
	for _, attempt := range plan.Attempts {
		providers = append(providers, attempt.ProviderID)
	}
	return providers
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

func makeSupplyFixture(slotCount int) (Route, []rankedCandidate) {
	route := Route{
		ID:       "route-1",
		Behavior: Behavior{Budget: &CostLimits{DailyCostLimit: new("100")}},
	}
	projectID := "project-1"
	slots := make([]Slot, slotCount)
	for i := range slots {
		slots[i] = Slot{
			ID:                fmt.Sprintf("slot-%04d", i),
			Name:              fmt.Sprintf("Slot %d", i),
			Enabled:           true,
			Priority:          i % 3,
			Weight:            1,
			CredentialID:      new(fmt.Sprintf("cred-%04d", i)),
			CredentialVersion: new(1),
			AllowedModels:     []string{"wire-model", "wire-model-alt"},
			Limits: Limits{
				RequestsPerMinute: new(int64(100)),
				TokensPerMinute:   new(int64(10000)),
			},
		}
	}
	capabilities := make([]Capability, 16)
	for i := range capabilities {
		capabilities[i] = Capability{Model: fmt.Sprintf("model-%d", i), Operation: "generation", Surface: "openai", Mode: "unary"}
	}
	provider := Provider{
		ID:                "provider-1",
		Name:              "Provider 1",
		Enabled:           true,
		ProjectID:         &projectID,
		Capabilities:      capabilities,
		Limits:            &Limits{RequestsPerMinute: new(int64(1000)), Supply: Supply{DailyCostLimit: new("50")}},
		SharedTokenQuotas: []SharedTokenQuota{{Model: "wire-model", Group: "shared-a", TokensPerMinute: 50000}},
		Slots:             slots,
	}
	rows := []rankedCandidate{
		{
			provider: provider,
			slots:    slots,
			attempt:  Attempt{ProviderID: provider.ID, UpstreamModel: "wire-model"},
			decision: Decision{Eligible: true},
		},
	}
	return route, rows
}

func TestSupplyQueryIsolatesPublishedLimits(t *testing.T) {
	t.Parallel()
	route, rows := makeSupplyFixture(2)
	query := supplyQuery(route, rows, true)
	*query.Slots[0].Provider.Limits.RequestsPerMinute = 1
	*query.Slots[0].Slot.RequestsPerMinute = 2
	if *rows[0].provider.Limits.RequestsPerMinute != 1000 || *rows[0].slots[0].RequestsPerMinute != 100 {
		t.Fatal("supply reader mutated published quota limits")
	}
}

func TestSupplyQueryPreservesSlotsAndCapsAcrossRowReorder(t *testing.T) {
	t.Parallel()
	route, rows := makeSupplyFixture(12)
	rows[0].slots[0].DailyCostLimit = new("10")
	// Add a second eligible candidate to verify row reordering does not alias rows[i].provider.
	second := rows[0]
	second.provider.ID = "provider-2"
	second.attempt.ProviderID = "provider-2"
	second.attempt.UpstreamModel = "wire-model-2"
	second.slots = []Slot{{ID: "slot-second-0", Enabled: true, Limits: Limits{RequestsPerMinute: new(int64(50))}}}
	second.provider.Slots = second.slots
	rows = append(rows, second)

	query := supplyQuery(route, rows, true)
	if len(query.Slots) != 13 {
		t.Fatalf("got %d supply slots, want 13", len(query.Slots))
	}
	// Route cap + provider-1 cap + slot-0000 cap + provider-2 cap.
	if len(query.Caps) != 4 {
		t.Fatalf("got %d spend caps, want 4: %+v", len(query.Caps), query.Caps)
	}
	// Reorder rows after supplyQuery and confirm SupplySlot.Provider still refers to original providers.
	rows[0], rows[1] = rows[1], rows[0]
	for i := range 12 {
		if query.Slots[i].Provider != query.Slots[0].Provider {
			t.Fatalf("slot %d did not reuse candidate provider pointer", i)
		}
		if query.Slots[i].Provider.ID != "provider-1" || query.Slots[i].Slot.ID != fmt.Sprintf("slot-%04d", i) || query.Slots[i].Model != "wire-model" {
			t.Fatalf("slot %d corrupted after row reorder: %+v", i, query.Slots[i])
		}
	}
	if query.Slots[12].Provider.ID != "provider-2" || query.Slots[12].Slot.ID != "slot-second-0" || query.Slots[12].Model != "wire-model-2" {
		t.Fatalf("second candidate slot corrupted after row reorder: %+v", query.Slots[12])
	}

	nonCapacity := supplyQuery(route, rows, false)
	if len(nonCapacity.Slots) != 0 {
		t.Fatalf("expected no supply slots when capacity=false, got %d", len(nonCapacity.Slots))
	}
	if len(nonCapacity.Caps) != 4 {
		t.Fatalf("expected spend caps when capacity=false, got %d", len(nonCapacity.Caps))
	}
}

func TestArrangeSlotsOrderUnknownAndDuplicateFirstMatch(t *testing.T) {
	t.Parallel()
	for _, size := range []int{4, 8, 9, 32} {
		t.Run(fmt.Sprintf("size=%d", size), func(t *testing.T) {
			t.Parallel()
			slots := make([]Slot, size)
			for i := range slots {
				slots[i] = Slot{ID: fmt.Sprintf("s-%02d", i), Name: fmt.Sprintf("first-%02d", i)}
			}
			// Inject a duplicate ID at the end with a distinct Name to verify first-match semantics.
			dupID := slots[1].ID
			slots[size-1] = Slot{ID: dupID, Name: "duplicate-last"}

			order := []string{slots[size-2].ID, "missing-1", dupID, slots[0].ID, "missing-2"}
			got := ArrangeSlots(slots, order)
			wantIDs := []string{slots[size-2].ID, dupID, slots[0].ID}
			if len(got) != len(wantIDs) {
				t.Fatalf("got %d slots, want %d: %+v", len(got), len(wantIDs), got)
			}
			for i, wantID := range wantIDs {
				if got[i].ID != wantID {
					t.Fatalf("index %d: got ID %q, want %q", i, got[i].ID, wantID)
				}
			}
			if got[1].Name != "first-01" {
				t.Fatalf("duplicate ID matched %q, want first match %q", got[1].Name, "first-01")
			}

			empty := ArrangeSlots(slots, nil)
			if empty == nil || len(empty) != 0 {
				t.Fatalf("empty order returned %#v, want empty non-nil slice", empty)
			}
		})
	}
}

func BenchmarkSupplyQuery(b *testing.B) {
	for _, size := range []int{10, 100, 500} {
		b.Run(fmt.Sprintf("slots=%d", size), func(b *testing.B) {
			route, rows := makeSupplyFixture(size)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				q := supplyQuery(route, rows, true)
				if len(q.Slots) != size {
					b.Fatalf("got %d slots, want %d", len(q.Slots), size)
				}
			}
		})
	}
}

func BenchmarkArrangeSlots(b *testing.B) {
	for _, size := range []int{10, 100, 500} {
		b.Run(fmt.Sprintf("slots=%d", size), func(b *testing.B) {
			_, rows := makeSupplyFixture(size)
			slots := rows[0].slots
			order := make([]string, size)
			for i := range size {
				order[i] = slots[size-1-i].ID
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				arranged := ArrangeSlots(slots, order)
				if len(arranged) != size {
					b.Fatalf("got %d slots, want %d", len(arranged), size)
				}
			}
		})
	}
}
