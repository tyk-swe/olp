package quota

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type quotaStore struct {
	outage, deny string
	costDenied   bool
	held         map[string]int
}

func (s *quotaStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		reply, err := s.Do(ctx, cmd...)
		if err != nil {
			return nil, err
		}
		replies[i] = reply
	}
	return replies, nil
}

func (s *quotaStore) Do(_ context.Context, a ...string) (any, error) {
	key := a[3]
	if s.outage != "" && strings.Contains(key, s.outage) {
		return nil, errors.New("offline")
	}
	if !strings.HasSuffix(key, ":rate") {
		if s.costDenied {
			return []any{int64(1), int64(0), string(limits.DimensionDailyCost), int64(2000), int64(1), int64(1)}, nil
		}
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(1)}, nil
	}
	if len(a[5:]) == 6 {
		s.held[key]--
		return int64(1), nil
	}
	if s.deny != "" && strings.Contains(key, s.deny) {
		return []any{int64(2), int64(0), "rpm", int64(1000), int64(1), int64(0)}, nil
	}
	s.held[key]++
	var expiry int64
	if a[8] != "0" {
		expiry = 1
	}
	return []any{int64(2), int64(1), "ok", int64(0), int64(1), expiry}, nil
}

func testAdmission(t *testing.T, store *quotaStore) *Admission {
	t.Helper()
	runner, err := scripts.NewRunner(store, "quota")
	if err != nil {
		t.Fatal(err)
	}
	return NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailOpen }, discard)
}

func TestCallerReservationsAndRollback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, deny, outage string
		holds              int
		open               int64
	}{
		{"both", "", "", 2, 0},
		{"key rejected", "keylookup", "", 1, 0},
		{"agent outage", "", "agentlookup", 1, 1},
		{"outage and rejection", "keylookup", "agentlookup", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &quotaStore{outage: tc.outage, deny: tc.deny, held: map[string]int{}}
			adm := testAdmission(t, store)
			caller := authority.Authority{
				ID:       uuid.NewString(),
				LookupID: "keylookup",
				Policy:   authority.KeyPolicy{RequestsPerMinute: new(int64(10))},
				DelegationAgentLimits: &authority.DelegationAgentLimits{
					ID:       uuid.NewString(),
					LookupID: "agentlookup",
					Limits:   authority.AdmissionLimits{RequestsPerMinute: new(int64(5))},
				},
			}
			lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), KeyRequest{TTL: time.Minute})
			if tc.deny != "" {
				if failure == nil || failure.Status != 429 || lease != nil {
					t.Fatal(lease, failure)
				}
			} else {
				if failure != nil || lease == nil {
					t.Fatal(lease, failure)
				}
				for key, n := range store.held {
					if n != 1 {
						t.Fatal(key, n)
					}
				}
				SettleKey(t.Context(), lease, false, nil, discard)
			}
			if len(store.held) != tc.holds || adm.FailOpenTotal() != tc.open {
				t.Fatal(store.held, adm.FailOpenTotal())
			}
			for key, n := range store.held {
				if n != 0 {
					t.Fatalf("unrefunded %s %d", key, n)
				}
			}
		})
	}
}

func TestBudgetNeverFailsOpen(t *testing.T) {
	t.Parallel()
	caller := authority.Authority{
		ID:          uuid.NewString(),
		LookupID:    "keylookup",
		Policy:      authority.KeyPolicy{DailyCostLimit: new("10")},
		BudgetGroup: authority.BudgetGroupPolicy{ID: new(uuid.NewString()), Limits: authority.AdmissionLimits{DailyCostLimit: new("20")}},
	}
	adm := testAdmission(t, &quotaStore{outage: "quota"})
	adm.PendingCostOwnersReady = func(_ context.Context, ids []string) error {
		if len(ids) != 2 || !slices.Contains(ids, caller.ID) || !slices.Contains(ids, *caller.BudgetGroup.ID) {
			t.Fatal(ids)
		}
		return errors.New("pending")
	}
	req := KeyRequest{TTL: time.Minute, Cost: CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"}}
	if _, e := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req); e == nil || e.Code != "cost_accounting_incomplete" {
		t.Fatal(e)
	}
	adm.PendingCostOwnersReady = nil
	if lease, e := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req); lease != nil || e == nil || e.Status != 503 || adm.FailOpenTotal() != 0 {
		t.Fatal(lease, e)
	}
}

func amount(t *testing.T, value string) rates.Cost {
	t.Helper()
	cost, ok := rates.ParseCost(value)
	if !ok {
		t.Fatal(value)
	}
	return cost
}

func TestCapGrowthIncludesDispatchedSpend(t *testing.T) {
	t.Parallel()
	store := &quotaStore{}
	adm := testAdmission(t, store)
	owner := uuid.NewString()
	caps := AttemptCaps(&routing.Route{ID: owner, Behavior: routing.Behavior{Budget: &routing.CostLimits{DailyCostLimit: new("10")}}}, &routing.Provider{}, &routing.Slot{})
	holds := new(Holds)
	id := uuid.NewString()
	reserve := func(value string) CapResult {
		return holds.Reserve(t.Context(), adm, caps, id, time.Now().Add(time.Minute), func() rates.Cost { return amount(t, value) })
	}
	initial := reserve("4")
	if !slices.Equal(initial.Owners, []string{owner}) {
		t.Fatalf("initial %+v", initial)
	}
	holds.Spend(initial.Owners, Bounds{Cost: amount(t, "3")})
	store.costDenied = true
	if got := reserve("1"); !slices.Equal(got.Owners, initial.Owners) {
		t.Fatal(got)
	}
	if got := reserve("2"); got.Quota != Route ||
		got.Refusal == nil ||
		got.Refusal.Dimension != limits.DimensionDailyCost ||
		got.Refusal.RetryAfter != 2*time.Second {
		t.Fatalf("growth %+v", got)
	}
}

func TestRouteWorstCaseAndSettledPricing(t *testing.T) {
	t.Parallel()
	attempts := []routing.Attempt{{TargetID: "a"}, {TargetID: "b"}}
	bounds := RouteBounds(attempts, 3, func(routing.Attempt) int { return 2 }, func(a routing.Attempt) Bounds {
		if a.TargetID == "a" {
			return Bounds{Cost: amount(t, "5"), Charge: amount(t, "1")}
		}
		return Bounds{Cost: amount(t, "2"), Charge: amount(t, "4")}
	})
	if bounds.Cost.Cmp(amount(t, "12")) != 0 || bounds.Charge.Cmp(amount(t, "9")) != 0 {
		t.Fatal(bounds)
	}
	price := rates.NewRoutingPrice(rates.RoutingPrice{
		Price: rates.Price{
			Operation:  "generation",
			TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("2")},
			PerRequest: new("3"),
		},
	})
	pricing := Pricing{Operation: "generation"}
	estimate := pricing.Attempt(routing.Provider{}, routing.Attempt{Price: price, Pricing: routing.TokenExposure(1000000, 500000)}, nil)
	if estimate.Cost.Cmp(amount(t, "5")) != 0 || estimate.Charge.Cmp(estimate.Cost) != 0 {
		t.Fatal(estimate)
	}
	fact := events.AttemptFact{
		Class:         events.ClassSuccess,
		Status:        200,
		UsageObserved: true,
		UsageComplete: true,
		Usage:         &wire.Usage{InputTokens: 1000000, OutputTokens: 500000},
		Price:         price,
		Budgets:       []string{"a"},
	}
	failed := fact
	failed.Class = "timeout"
	failed.Budgets = []string{"b"}
	exempt := fact
	exempt.BudgetExempt = true
	committed := fact
	committed.CommitmentPinned = true
	committed.Commitment = &routing.Commitment{}
	evidence := Evidence{Attempts: []events.AttemptFact{failed, exempt, committed, fact}, Operation: "generation"}
	total, ok := evidence.ResponseCost()
	if !ok ||
		total.Cmp(amount(t, "12")) != 0 ||
		evidence.Cost("a").Cmp(estimate.Cost) != 0 ||
		evidence.Cost("b").Cmp(amount(t, "2")) != 0 ||
		evidence.Charge().Cmp(amount(t, "7")) != 0 {
		t.Fatal(total, ok, evidence.Cost("a"), evidence.Cost("b"), evidence.Charge())
	}
	unknown := Evidence{Attempts: []events.AttemptFact{fact, {BillingUncertain: true, Class: events.ClassSuccess}}}
	if _, ok := unknown.ResponseCost(); ok {
		t.Fatal("reported partial response cost")
	}
	unknown.CacheHit = true
	if cost, ok := unknown.ResponseCost(); !ok || !cost.IsZero() {
		t.Fatal(cost, ok)
	}
}

func TestTokenSettlementAcrossRetriesAndCache(t *testing.T) {
	t.Parallel()
	facts := []events.AttemptFact{
		{BillingUncertain: true},
		{BillingUncertain: true, UsageObserved: true, Usage: &wire.Usage{InputTokens: 1}},
		{UsageObserved: true, Usage: &wire.Usage{InputTokens: 7, OutputTokens: 3}},
		{UsageObserved: true, Cache: &usage.CacheEvidence{}, Usage: &wire.Usage{InputTokens: 9}},
		{AdmissionRefused: true},
	}
	if got := SettledTokens(facts, 5, false); got == nil || *got != 20 {
		t.Fatal(got)
	}
	if got := SettledTokens(facts, 5, true); got == nil || *got != 29 {
		t.Fatal(got)
	}
}

func TestSoftBudgetAllowsRequestAndEmitsMetrics(t *testing.T) {
	t.Parallel()
	store := &quotaStore{costDenied: true, held: map[string]int{}}
	adm := testAdmission(t, store)
	projectID := uuid.NewString()
	caller := authority.Authority{
		ID:             uuid.NewString(),
		LookupID:       "keylookup",
		InstallationID: uuid.NewString(),
		ProjectID:      &projectID,
		ProjectBudget:  &authority.BudgetPolicy{DailyCostLimit: new("10"), EnforcementMode: "soft"},
	}
	req := KeyRequest{TTL: time.Minute, Cost: CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"}}
	lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
	if failure != nil || lease != nil {
		t.Fatalf("soft budget ReserveKey = (%v, %v), want (nil, nil)", lease, failure)
	}
	if got := adm.BudgetRejections(limits.DimensionDailyCost); got != 1 {
		t.Fatalf("daily budget exhaustion metric = %d, want 1", got)
	}
}

func TestHardSiblingStillRejectsWhenAnotherBoundaryIsSoft(t *testing.T) {
	t.Parallel()
	store := &quotaStore{costDenied: true, held: map[string]int{}}
	adm := testAdmission(t, store)
	projectID := uuid.NewString()
	caller := authority.Authority{
		ID:             uuid.NewString(),
		LookupID:       "keylookup",
		InstallationID: uuid.NewString(),
		ProjectID:      &projectID,
		ProjectBudget:  &authority.BudgetPolicy{DailyCostLimit: new("10"), EnforcementMode: "soft"},
		Policy:         authority.KeyPolicy{DailyCostLimit: new("5"), EnforcementMode: "hard"},
	}
	req := KeyRequest{TTL: time.Minute, Cost: CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"}}
	lease, failure := adm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
	if lease != nil || failure == nil || failure.Status != 429 || failure.Code != "budget_exhausted" {
		t.Fatalf("mixed soft+hard ReserveKey = (%v, %v), want 429 budget_exhausted", lease, failure)
	}
}

func TestSoftCostStillEnforcesHardRateLimitOnSameKey(t *testing.T) {
	t.Parallel()
	req := KeyRequest{TTL: time.Minute, Cost: CostReservation{RequestID: uuid.NewString(), Amount: "1", Charge: "1"}}
	caller := authority.Authority{
		ID:       uuid.NewString(),
		LookupID: "keylookup",
		Policy: authority.KeyPolicy{
			RequestsPerMinute: new(int64(10)),
			DailyCostLimit:    new("5"),
			EnforcementMode:   "soft",
		},
	}

	// Cost exceeded, RPM under limit -> succeeds and acquires rate lease.
	okStore := &quotaStore{costDenied: true, held: map[string]int{}}
	okAdm := testAdmission(t, okStore)
	lease, failure := okAdm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
	if failure != nil || lease == nil {
		t.Fatalf("soft cost + ok rate = (%v, %v), want lease and nil failure", lease, failure)
	}
	if okAdm.BudgetRejections(limits.DimensionDailyCost) != 1 {
		t.Fatalf("expected soft exhaustion metric to increment")
	}
	SettleKey(t.Context(), lease, false, nil, discard)

	// Cost exceeded AND RPM exceeded -> rejects with 429 rate_limit_exceeded.
	denyStore := &quotaStore{costDenied: true, deny: "keylookup", held: map[string]int{}}
	denyAdm := testAdmission(t, denyStore)
	lease, failure = denyAdm.ReserveKey(t.Context(), caller.LimitsFor(""), req)
	if lease != nil || failure == nil || failure.Status != 429 || failure.Code != "rate_limit_exceeded" {
		t.Fatalf("soft cost + denied rate = (%v, %v), want 429 rate_limit_exceeded", lease, failure)
	}
}

type supplyStore struct {
	record         bool
	lookups        []string
	usage          map[string][]any
	failKey        string
	exhaustedOwner string
}

func (s *supplyStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		reply, err := s.Do(ctx, cmd...)
		if err != nil {
			return nil, err
		}
		replies[i] = reply
	}
	return replies, nil
}

func (s *supplyStore) Do(_ context.Context, a ...string) (any, error) {
	key := a[3]
	if s.failKey != "" && strings.Contains(key, s.failKey) {
		return nil, errors.New("offline")
	}
	if strings.HasSuffix(key, ":rate") {
		if s.record {
			s.lookups = append(s.lookups, key)
		}
		if v, ok := s.usage[key]; ok {
			return v, nil
		}
		return []any{int64(10), int64(100), int64(0), int64(0), int64(0)}, nil
	}
	if s.exhaustedOwner != "" && strings.Contains(key, s.exhaustedOwner) {
		return []any{int64(1), int64(0), string(limits.DimensionDailyCost), int64(2000), int64(1), int64(1)}, nil
	}
	return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(1)}, nil
}

func makeSupplyQueryFixture(slotCount int) routing.SupplyQuery {
	projectID := "project-1"
	provider := &routing.Provider{
		ID:                "provider-1",
		ProjectID:         &projectID,
		Limits:            &routing.Limits{RequestsPerMinute: new(int64(100))},
		SharedTokenQuotas: []routing.SharedTokenQuota{{Model: "wire-model", Group: "shared-a", TokensPerMinute: 1000}},
	}
	slots := make([]routing.SupplySlot, slotCount)
	for i := range slots {
		slots[i] = routing.SupplySlot{
			Provider: provider,
			Slot: routing.Slot{
				ID:     fmt.Sprintf("slot-%04d", i),
				Limits: routing.Limits{RequestsPerMinute: new(int64(100))},
			},
			Model: "wire-model",
		}
	}
	return routing.SupplyQuery{
		Slots: slots,
		Caps: []routing.SpendCap{
			{OwnerID: "route-1", Limits: routing.CostLimits{DailyCostLimit: new("100")}},
			{OwnerID: "provider-1", Limits: routing.CostLimits{DailyCostLimit: new("50")}},
		},
	}
}

func TestAdmissionReadSupplyDeduplicatesProbesAndComputesHeadroom(t *testing.T) {
	t.Parallel()
	query := makeSupplyQueryFixture(4)
	// Add a slot with no limits to verify it inherits connection+shared headroom without adding a slot probe.
	query.Slots[3].Slot.Limits = routing.Limits{}
	// Add a duplicate slot entry to verify slot lookup deduplication preserves order.
	query.Slots = append(query.Slots, query.Slots[0])

	connKey := "quota:{" + limits.ConnectionLookup("provider-1") + "}:rate"
	sharedGroupID := routing.SharedTokenQuotaGroupID("project-1", "shared-a")
	sharedKey := "quota:{" + limits.SharedQuotaLookup(sharedGroupID) + "}:rate"
	slot0Key := "quota:{" + limits.SlotLookup("slot-0000") + "}:rate"
	slot1Key := "quota:{" + limits.SlotLookup("slot-0001") + "}:rate"
	slot2Key := "quota:{" + limits.SlotLookup("slot-0002") + "}:rate"

	store := &supplyStore{
		record: true,
		usage: map[string][]any{
			// connection RPM: 20/100 used -> 0.80 headroom
			connKey: {int64(20), int64(0), int64(0), int64(0), int64(0)},
			// shared TPM: 300/1000 used -> 0.70 headroom
			sharedKey: {int64(0), int64(300), int64(0), int64(0), int64(0)},
			// slot-0000 RPM: 50/100 used -> 0.50 headroom (tightest)
			slot0Key: {int64(50), int64(0), int64(0), int64(0), int64(0)},
			// slot-0001 RPM: 10/100 used -> 0.90 headroom (shared 0.70 is tighter)
			slot1Key: {int64(10), int64(0), int64(0), int64(0), int64(0)},
			// slot-0002 RPM: 100/100 used -> 0.00 headroom
			slot2Key: {int64(100), int64(0), int64(0), int64(0), int64(0)},
		},
		exhaustedOwner: "provider-1",
	}
	runner, err := scripts.NewRunner(store, "quota")
	if err != nil {
		t.Fatal(err)
	}
	adm := NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailOpen }, discard)

	state := adm.ReadSupply(t.Context(), query)
	wantLookups := []string{connKey, sharedKey, slot0Key, slot1Key, slot2Key}
	if !slices.Equal(store.lookups, wantLookups) {
		t.Fatalf("probe lookup order = %v, want %v", store.lookups, wantLookups)
	}
	wantHeadroom := map[routing.SlotModel]float64{
		{Slot: "slot-0000", Model: "wire-model"}: 0.5,
		{Slot: "slot-0001", Model: "wire-model"}: 0.7,
		{Slot: "slot-0002", Model: "wire-model"}: 0.0,
		{Slot: "slot-0003", Model: "wire-model"}: 0.7,
	}
	for key, want := range wantHeadroom {
		got, ok := state.Headroom[key]
		if !ok || got != want {
			t.Fatalf("headroom[%v] = (%v, %v), want (%v, true)", key, got, ok, want)
		}
	}
	if state.Spend["route-1"] != routing.SpendAvailable {
		t.Fatalf("route-1 spend = %v, want SpendAvailable", state.Spend["route-1"])
	}
	if state.SpendRetryAfter["route-1"] != 0 {
		t.Fatalf("route-1 retry after = %v, want 0", state.SpendRetryAfter["route-1"])
	}
	if state.Spend["provider-1"] != routing.SpendExhausted {
		t.Fatalf("provider-1 spend = %v, want SpendExhausted", state.Spend["provider-1"])
	}
	if state.SpendRetryAfter["provider-1"] != 2*time.Second {
		t.Fatalf("provider-1 retry after = %v, want 2s", state.SpendRetryAfter["provider-1"])
	}
}

func TestRateLimitedBasisNonResettingLifetimeBudget(t *testing.T) {
	t.Parallel()

	permanent := RateLimitedBasis(limits.DimensionTotalCost, 0, false, limits.BasisCost, true)
	if permanent.Status != 429 || permanent.Code != "budget_exhausted" || !permanent.NoRetry || permanent.RetryAfter != 0 {
		t.Fatalf("permanent lifetime fault = %+v, want 429 budget_exhausted NoRetry=true RetryAfter=0", permanent)
	}

	pending := RateLimitedBasis(limits.DimensionTotalCost, time.Second, true, limits.BasisCost, false)
	if pending.Status != 429 || pending.Code != "budget_exhausted" || pending.NoRetry || pending.RetryAfter != time.Second {
		t.Fatalf("pending-lease lifetime fault = %+v, want 429 budget_exhausted NoRetry=false RetryAfter=1s", pending)
	}

	resetting := RateLimitedBasis(limits.DimensionTotalCost, time.Hour, false, limits.BasisCost, false)
	if resetting.Status != 429 || resetting.Code != "budget_exhausted" || resetting.NoRetry || resetting.RetryAfter != time.Hour {
		t.Fatalf("resetting total_cost fault = %+v, want 429 budget_exhausted NoRetry=false RetryAfter=1h", resetting)
	}
}

func BenchmarkAdmissionReadSupply(b *testing.B) {
	for _, size := range []int{10, 100, 500} {
		b.Run(fmt.Sprintf("slots=%d", size), func(b *testing.B) {
			query := makeSupplyQueryFixture(size)
			store := &supplyStore{}
			runner, err := scripts.NewRunner(store, "quota")
			if err != nil {
				b.Fatal(err)
			}
			adm := NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailOpen }, discard)
			ctx := b.Context()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				state := adm.ReadSupply(ctx, query)
				if len(state.Headroom) != size {
					b.Fatalf("got %d headroom entries, want %d", len(state.Headroom), size)
				}
			}
		})
	}
}
