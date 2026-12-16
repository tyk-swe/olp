package quota

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestCodeRatesShareCallerCountersWithoutSpendingBudgets(t *testing.T) {
	t.Parallel()
	policy := authority.AdmissionLimits{RequestsPerMinute: new(int64(10)), MaxConcurrency: new(int64(2)), TokensPerMinute: new(int64(100)), DailyCostLimit: new("1")}
	a := authority.Authority{
		ID: uuid.NewString(), LookupID: "keylookup", ProjectID: new(uuid.NewString()), EndUserDigest: "user-1",
		DelegationAgentLimits: &authority.DelegationAgentLimits{ID: uuid.NewString(), LookupID: "agentlookup", Limits: policy},
		BudgetGroup:           authority.BudgetGroupPolicy{ID: new(uuid.NewString()), Limits: policy},
		Policy: authority.KeyPolicy{RequestsPerMinute: policy.RequestsPerMinute, DailyCostLimit: policy.DailyCostLimit,
			RouteLimits:   authority.RouteLimits{"default": policy},
			EndUserPolicy: &authority.EndUserPolicy{Overrides: map[string]authority.AdmissionLimits{"user-1": policy}}},
		ProjectEndUserPolicy: &authority.EndUserPolicy{Defaults: policy},
		InstallationBudget:   &authority.BudgetPolicy{DailyCostLimit: policy.DailyCostLimit},
	}
	store := &quotaStore{costDenied: true, held: map[string]int{}}
	adm := testAdmission(t, store)
	lease, failure := adm.ReserveCodeRate(t.Context(), a, 12, time.Minute, "default")
	if failure != nil || lease == nil || len(store.held) != 6 {
		t.Fatal(failure, store.held)
	}
	SettleKey(t.Context(), lease, false, nil, discard)
	for key, count := range store.held {
		if count != 0 {
			t.Fatal(key, count)
		}
	}
	store.deny = "keylookup"
	if lease, failure := adm.ReserveCodeRate(t.Context(), a, 12, time.Minute, "default"); failure == nil || failure.Status != 429 || lease != nil {
		t.Fatal(failure, lease)
	}
	for key, count := range store.held {
		if count != 0 {
			t.Fatal("leaked reservation", key, count)
		}
	}
	if _, failure := adm.ReserveKey(t.Context(), a.LimitsFor("default"), KeyRequest{TTL: time.Minute}); failure == nil || failure.Code != "distributed_limits_unavailable" {
		t.Fatal("lost aggregate owner check", failure)
	}
}
