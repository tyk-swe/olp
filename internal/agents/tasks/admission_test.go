package tasks

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
)

func TestRateRequestsMergeByLookup(t *testing.T) {
	t.Parallel()

	a := authority.Authority{ID: "ab-cd", LookupID: "key"}
	base := rateRequests(a)
	if len(base) != 1 || base[0].Lookup != "a2a_abcd" || *base[0].Rate.RequestsPerMinute != 60 || base[0].Rate.MaxConcurrency != nil {
		t.Fatalf("default %+v", base)
	}
	a.Policy.RequestsPerMinute = new(int64(20))
	a.Policy.MaxConcurrency = new(int64(2))
	a.DelegationAgentLimits = &authority.DelegationAgentLimits{LookupID: "key"}
	a.DelegationAgentLimits.Limits.RequestsPerMinute = new(int64(10))
	a.DelegationAgentLimits.Limits.MaxConcurrency = new(int64(4))
	a.BudgetGroup.ID = new("group")
	a.BudgetGroup.Limits.MaxConcurrency = new(int64(3))
	got := rateRequests(a)
	if len(got) != 3 {
		t.Fatalf("duplicate or missing limits %+v", got)
	}
	seen := map[string]bool{}
	for _, r := range got {
		if seen[r.Lookup] || r.LeaseTTL <= time.Hour {
			t.Errorf("duplicate or short lease %+v", r)
		}
		seen[r.Lookup] = true
		switch r.Lookup {
		case "key":
			if *r.Rate.RequestsPerMinute != 10 || *r.Rate.MaxConcurrency != 2 {
				t.Error("did not take strictest limits independently")
			}
		case limits.BudgetGroupLookup("group"):
			if r.Rate.RequestsPerMinute != nil || *r.Rate.MaxConcurrency != 3 {
				t.Error("incorrect group limits")
			}
		case "a2a_abcd":
			if r.Rate.RequestsPerMinute == nil || *r.Rate.RequestsPerMinute != 60 || r.Rate.MaxConcurrency != nil {
				t.Error("other policies changed task ceiling")
			}
		default:
			t.Errorf("unexpected lookup %q", r.Lookup)
		}
	}
}
