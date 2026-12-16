package quota

import (
	"context"
	"errors"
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

func TestTargetRejectionRefundsConnectionAndReportsSlot(t *testing.T) {
	t.Parallel()
	provider := routing.Provider{ID: uuid.NewString(), Limits: &routing.Limits{RequestsPerMinute: new(int64(10))}}
	slot := routing.Slot{ID: uuid.NewString(), Limits: routing.Limits{RequestsPerMinute: new(int64(2))}}
	store := &quotaStore{held: map[string]int{}, deny: limits.SlotLookup(slot.ID)}
	adm := testAdmission(t, store)
	reserve := func() (*TargetReservation, *TargetRefusal, bool) {
		return adm.ReserveTarget(t.Context(), &provider, &slot, TokenDemand{}, time.Minute, "", "model", 1)
	}
	reservation, rejection, skip := reserve()
	if reservation != nil || skip || rejection == nil || rejection.Quota != Slot || rejection.Dimension != limits.DimensionRequests || rejection.RetryAfter != time.Second {
		t.Fatal(reservation, rejection, skip)
	}
	for key, n := range store.held {
		if n != 0 {
			t.Fatal(key, n)
		}
	}
	store.deny = ""
	reservation, rejection, skip = reserve()
	if reservation == nil || rejection != nil || skip || len(store.held) != 2 {
		t.Fatal(reservation, rejection, skip, store.held)
	}
	reservation.Settle(t.Context(), false, nil)
	for key, n := range store.held {
		if n != 0 {
			t.Fatal(key, n)
		}
	}
	store.outage = "quota"
	if reservation, rejection, skip := reserve(); reservation != nil || rejection != nil || !skip || adm.FailOpenTotal() != 0 {
		t.Fatal(reservation, rejection, skip)
	}
}
