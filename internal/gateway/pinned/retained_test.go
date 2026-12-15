package pinned

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestRetainedFidelityChanges(t *testing.T) {
	t.Parallel()
	strict := routing.RouteFidelity{Mode: routing.FidelityStrict}
	transformed := routing.RouteFidelity{Mode: routing.FidelityTransformed}
	for _, tc := range []struct {
		kind       string
		old, live  routing.RouteFidelity
		read, work bool
	}{
		{resources.KindStrictResponse, strict, transformed, false, false},
		{resources.KindResponse, transformed, strict, true, false},
		{resources.KindInteraction, strict, transformed, false, false},
		{resources.KindInteraction, transformed, strict, true, false},
		{resources.KindInteraction, strict, strict, true, true},
	} {
		for use, allowed := range map[RetainedUse]bool{RetainedHousekeeping: true, RetainedRetrieval: tc.read, RetainedNewWork: tc.work} {
			e := retainedResourceContract(&resources.Resource{Kind: tc.kind}, tc.old, tc.live, use)
			if (e == nil) != allowed || e != nil && e.Status != 409 {
				t.Fatal(tc, use, e)
			}
		}
	}
}

func TestRetainedWorkIntersectsLiveAuthority(t *testing.T) {
	t.Parallel()
	historical := resources.ResolvedPin{
		Invocation: invoke.Target{
			Provider: routing.Provider{ID: "p", RevisionID: "original", Limits: &routing.Limits{TokensPerMinute: new(int64(70))}},
			Slot:     routing.Slot{ID: "s", Enabled: true, Limits: routing.Limits{RequestsPerMinute: new(int64(5))}},
		},
		Route: routing.Route{
			ID:             "r",
			Slug:           "route",
			OverallTimeout: 1000,
			MaxAttempts:    2,
			Behavior: routing.Behavior{
				CallerCostExempt: true,
				Budget:           &routing.CostLimits{DailyCostLimit: new("10"), MonthlyCostLimit: new("20")},
			},
		},
		Target: routing.Target{ProviderID: "p", ProviderModel: "model", Timeout: 800},
	}
	live := (&routing.Snapshot{
		Providers: map[string]routing.Provider{
			"p": {
				ID:         "p",
				RevisionID: "new",
				Enabled:    true,
				Limits:     &routing.Limits{TokensPerMinute: new(int64(80)), MaxConcurrency: new(int64(2))},
				Slots: []routing.Slot{
					{
						ID:             "s",
						Enabled:        true,
						AllowedAPIKeys: []string{"key"},
						Limits:         routing.Limits{RequestsPerMinute: new(int64(3))},
					},
				},
			},
		},
		Routes: map[string]routing.Route{
			"route": {
				ID:             "r",
				Slug:           "route",
				Operations:     []string{"generation"},
				OverallTimeout: 900,
				MaxAttempts:    4,
				Behavior:       routing.Behavior{Budget: &routing.CostLimits{DailyCostLimit: new("9"), MonthlyCostLimit: new("30")}},
				Targets:        []routing.Target{{ProviderID: "p", ProviderModel: "model", Timeout: 500}},
			},
		},
	}).ReadOnly()
	got, e := restrictRetainedWork(live, "key", historical, "generation")
	if e != nil {
		t.Fatal(e)
	}
	p, r := got.Invocation.Provider, got.Route
	if p.RevisionID != "original" ||
		*p.Limits.TokensPerMinute != 70 ||
		*p.Limits.MaxConcurrency != 2 ||
		*got.Invocation.Slot.RequestsPerMinute != 3 ||
		got.Target.Timeout != 500 ||
		r.CallerCostExempt ||
		r.OverallTimeout != 900 ||
		r.MaxAttempts != 2 ||
		*r.Budget.DailyCostLimit != "9" ||
		*r.Budget.MonthlyCostLimit != "20" {
		t.Fatalf("retained work %+v", got)
	}
	if _, e := restrictRetainedWork(live, "other", historical, "generation"); e == nil || e.Status != 409 {
		t.Fatal(e)
	}
	if _, e := restrictRetainedWork(live, "key", historical, "embeddings"); e == nil || e.Status != 409 {
		t.Fatal(e)
	}
}

func TestPageUpgradesFreeReadsBeforePaidWork(t *testing.T) {
	t.Parallel()
	key := authority.Authority{ID: uuid.NewString(), Policy: authority.KeyPolicy{DailyCostLimit: new("2")}}
	adm := &quota.Admission{CostAccountingReady: func(context.Context) error { return errors.New("incomplete") }}
	page := NewPage(adm, key, "openai", uuid.NewString())
	if _, e := page.Reserve(t.Context(), false, 0, time.Minute); e != nil {
		t.Fatal(e)
	}
	join := func(*admission.Lease) { t.Fatal("joined an unapproved reservation") }
	if e := page.AdmitRoute(t.Context(), "route", AdmissionPlan{Free: true}, false, time.Minute, join); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := page.AdmitRoute(t.Context(), "route", AdmissionPlan{}, false, time.Minute, join); e == nil || e.Code != "cost_accounting_incomplete" {
			t.Fatal(e)
		}
	}
}

func TestBatchSettlementPinsLinePricing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0).UTC()
	provider, revision := uuid.NewString(), uuid.NewString()
	price := rates.RoutingPrice{
		RevisionID: revision,
		Price:      rates.Price{ProviderKind: "openai_compatible", Model: "model", Operation: "generation", PerRequest: new("1")},
	}
	account := BatchAccount{
		Binding: &Binding{Provider: routing.Provider{ID: provider}, Model: "model"},
		Envelope: events.Envelope{
			AccountingID:        uuid.NewString(),
			KeyID:               uuid.NewString(),
			RuntimeGenerationID: uuid.NewString(),
			StartedAt:           now,
			CompletedAt:         now,
			Route:               "route",
			Status:              200,
		},
		Fact: events.AttemptFact{
			ProviderID:         provider,
			ProviderRevisionID: uuid.NewString(),
			UpstreamModel:      "model",
			StartedAt:          now,
			UsageObserved:      true,
			UsageComplete:      true,
		},
		Inputs: signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{price}}),
	}
	account.Binding.Provider.Kind = "openai_compatible"
	account.Binding.Provider.ProfileID = connectors.BedrockBatchProfile
	event, err := account.SettlementTemplate("openai", "generation")
	if err != nil {
		t.Fatal(err)
	}
	if !event.Committed || event.UsageComplete || event.Operation != "generation" || len(event.Attempts) != 1 {
		t.Fatalf("template %+v", event)
	}
	attempt := event.Attempts[0]
	if !attempt.Usage.Evidence.Uncertain() ||
		attempt.Usage.Evidence.Observed() ||
		attempt.Routing.PricingRevisionID == nil ||
		*attempt.Routing.PricingRevisionID != revision {
		t.Fatalf("usage %+v routing %+v", attempt.Usage, attempt.Routing)
	}
	var flags map[string]json.RawMessage
	if err := json.Unmarshal(*attempt.Routing.Policy, &flags); err != nil || string(flags["batch_aggregate_pricing_uncertain"]) != "true" {
		t.Fatal(flags, err)
	}
	var policy events.AttemptPolicy
	if err := json.Unmarshal(*attempt.Routing.Policy, &policy); err != nil || !policy.PricingPinned || !policy.RateCardPinned {
		t.Fatal(policy, err)
	}
	account.Inputs = signals.New(signals.Data{RefreshedAt: now.Add(-signals.PerformanceMaxAge - time.Second)})
	if event, err := account.SettlementTemplate("openai", "generation"); err == nil || event != nil {
		t.Fatal(event, err)
	}
}

func TestDurableExpiryUsesEarlierDeadline(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	service := &Service{now: func() time.Time { return now }}
	early, late := now.Add(time.Second), now.Add(2*resources.DurableLifetime)
	local := service.DurableExpiry(nil)
	if !local.Equal(now.Add(resources.DurableLifetime-time.Second)) || !service.DurableExpiry(&late).Equal(*local) || !service.DurableExpiry(&early).Equal(early) {
		t.Fatal(local)
	}
}

func TestHousekeepingExemptionRequiresZeroChargeAndCost(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	pricing := Pricing{Inputs: signals.New(signals.Data{RefreshedAt: now}), StartedAt: now}
	limits := routing.Limits{RequestsPerMinute: new(int64(5)), TokensPerMinute: new(int64(100)), MaxConcurrency: new(int64(2))}
	binding := Binding{Provider: routing.Provider{Limits: &limits}, Slot: routing.Slot{Limits: limits}}
	one, ok := rates.ParseCost("1")
	if !ok {
		t.Fatal("invalid amount")
	}
	for _, tc := range []struct {
		use    RetainedUse
		bounds quota.Bounds
		free   bool
	}{
		{RetainedHousekeeping, quota.Bounds{}, true},
		{RetainedHousekeeping, quota.Bounds{Charge: one}, false},
		{RetainedHousekeeping, quota.Bounds{Cost: one}, false},
		{RetainedNewWork, quota.Bounds{}, false},
	} {
		plan, e := binding.Plan(pricing, tc.use, func(routing.Attempt) quota.Bounds { return tc.bounds })
		if e != nil || plan.Free != tc.free {
			t.Fatal(tc, plan, e)
		}
		provider, slot := binding.Supply(plan.Free)
		if (provider.Limits.TokensPerMinute == nil) != tc.free ||
			(slot.TokensPerMinute == nil) != tc.free ||
			*provider.Limits.RequestsPerMinute != 5 ||
			*slot.MaxConcurrency != 2 {
			t.Fatal(tc, provider, slot)
		}
	}
	if _, e := binding.Plan(Pricing{}, RetainedHousekeeping, nil); e == nil || e.Code != "pricing_unavailable" {
		t.Fatal(e)
	}
}

type pageBudget struct {
	scripts.Commander
	available bool
}

func (s *pageBudget) Do(context.Context, ...string) (any, error) {
	if !s.available {
		return nil, errors.New("unavailable")
	}
	return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(1)}, nil
}

func TestPaidPageUpgradesCallerAndEachRouteOnce(t *testing.T) {
	t.Parallel()
	store := &pageBudget{available: true}
	runner, err := scripts.NewRunner(store, "page")
	if err != nil {
		t.Fatal(err)
	}
	adm := quota.NewAdmission(admission.NewDurable(runner, nil), nil, nil, slog.New(slog.DiscardHandler))
	key := authority.Authority{ID: uuid.NewString(), LookupID: "lookupid", Policy: authority.KeyPolicy{
		DailyCostLimit: new("2"), RouteLimits: authority.RouteLimits{"a": {DailyCostLimit: new("1")}, "b": {DailyCostLimit: new("1")}},
	}}
	page := NewPage(adm, key, "openai", uuid.NewString())
	if _, e := page.Reserve(t.Context(), false, 0, time.Minute); e != nil {
		t.Fatal(e)
	}
	var owners []string
	join := func(lease *admission.Lease) { owners = append(owners, lease.CostOwnerIDs()...) }
	for _, free := range []bool{true, false} {
		if e := page.AdmitRoute(t.Context(), "a", AdmissionPlan{Free: free}, false, time.Minute, join); e != nil {
			t.Fatal(e)
		}
	}
	store.available = false
	if e := page.AdmitRoute(t.Context(), "a", AdmissionPlan{}, false, time.Minute, join); e != nil {
		t.Fatal(e)
	}
	if e := page.AdmitRoute(t.Context(), "b", AdmissionPlan{}, false, time.Minute, join); e == nil || e.Status != 503 {
		t.Fatal(e)
	}
	store.available = true
	if e := page.AdmitRoute(t.Context(), "b", AdmissionPlan{}, false, time.Minute, join); e != nil {
		t.Fatal(e)
	}
	if len(owners) != 1 || owners[0] != key.ID {
		t.Fatal(owners)
	}
}

func TestDeferredWorkRespectsNewlyInstalledBudgets(t *testing.T) {
	t.Parallel()
	binding := Binding{Provider: routing.Provider{ID: "p"}, Slot: routing.Slot{ID: "s"}}
	route := &routing.Route{Slug: "r"}
	current := func(id string) *routing.View {
		slot := routing.Slot{ID: id, Limits: routing.Limits{Supply: routing.Supply{DailyCostLimit: new("1")}}}
		return (&routing.Snapshot{Providers: map[string]routing.Provider{"p": {Slots: []routing.Slot{slot}}}}).ReadOnly()
	}
	for _, operation := range []string{"fine_tuning", "generation"} {
		if e := binding.DeferredLimits(authority.Authority{}, route, current("s"), operation); e == nil || e.Code != "unbounded_work_budget" {
			t.Fatal(operation, e)
		}
		if e := binding.DeferredLimits(authority.Authority{}, route, current("other"), operation); e != nil {
			t.Fatal(operation, e)
		}
	}
}
