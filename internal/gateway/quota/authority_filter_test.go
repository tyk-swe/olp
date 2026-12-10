package quota

import (
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
)

func fullTestAuthority() authority.Authority {
	limits := authority.AdmissionLimits{
		RequestsPerMinute: new(int64(10)),
		TokensPerMinute:   new(int64(1000)),
		MaxConcurrency:    new(int64(2)),
		DailyCostLimit:    new("1.00"),
		WeeklyCostLimit:   new("5.00"),
		MonthlyCostLimit:  new("20.00"),
	}
	endUser := func() *authority.EndUserPolicy {
		return &authority.EndUserPolicy{
			Defaults: limits,
			Overrides: map[string]authority.AdmissionLimits{
				"user-1": limits,
			},
		}
	}
	return authority.Authority{
		ID: "key-1",
		DelegationAgentLimits: &authority.DelegationAgentLimits{
			ID:               "agent-1",
			LookupID:         "agent-lookup",
			WorkloadIssuerID: new("issuer-1"),
			WorkloadDigest:   "digest-1",
			WorkloadRevision: "rev-1",
			WorkloadMapping:  "map-1",
			Limits:           limits,
		},
		Policy: authority.KeyPolicy{
			RequestsPerMinute: new(int64(10)),
			TokensPerMinute:   new(int64(1000)),
			MaxConcurrency:    new(int64(2)),
			DailyCostLimit:    new("1.00"),
			WeeklyCostLimit:   new("5.00"),
			MonthlyCostLimit:  new("20.00"),
			RouteLimits: authority.RouteLimits{
				"default": limits,
			},
			EndUserPolicy: endUser(),
		},
		ProjectEndUserPolicy: endUser(),
		BudgetGroup: authority.BudgetGroupPolicy{Limits: authority.AdmissionLimits{
			RequestsPerMinute: new(int64(20)),
			TokensPerMinute:   new(int64(2000)),
			MaxConcurrency:    new(int64(4)),
			DailyCostLimit:    new("2.00"),
			WeeklyCostLimit:   new("10.00"),
			MonthlyCostLimit:  new("40.00"),
		}},
		InstallationBudget: &authority.BudgetPolicy{DailyCostLimit: new("100.00")},
		OrganizationBudget: &authority.BudgetPolicy{DailyCostLimit: new("50.00")},
		ProjectBudget:      &authority.BudgetPolicy{DailyCostLimit: new("25.00")},
		ProjectAttributionBudgets: authority.AttributionBudgets{
			"team": {"core": {DailyCostLimit: new("15.00")}},
		},
	}
}

func assertAdmissionLimitsFiltered(t *testing.T, label string, got authority.AdmissionLimits, keep LimitFilter) {
	t.Helper()
	if (got.RequestsPerMinute != nil) != keep.Requests {
		t.Fatalf("%s: RequestsPerMinute presence = %v, want %v", label, got.RequestsPerMinute != nil, keep.Requests)
	}
	if (got.MaxConcurrency != nil) != keep.Concurrency {
		t.Fatalf("%s: MaxConcurrency presence = %v, want %v", label, got.MaxConcurrency != nil, keep.Concurrency)
	}
	if (got.TokensPerMinute != nil) != keep.Tokens {
		t.Fatalf("%s: TokensPerMinute presence = %v, want %v", label, got.TokensPerMinute != nil, keep.Tokens)
	}
	for name, val := range map[string]*string{
		"DailyCostLimit":   got.DailyCostLimit,
		"WeeklyCostLimit":  got.WeeklyCostLimit,
		"MonthlyCostLimit": got.MonthlyCostLimit,
	} {
		if (val != nil) != keep.Budgets {
			t.Fatalf("%s: %s presence = %v, want %v", label, name, val != nil, keep.Budgets)
		}
	}
}

func TestFilterAuthorityLimitsCoversEveryScopeIncludingDelegationAgent(t *testing.T) {
	cases := []struct {
		name string
		keep LimitFilter
		call func(authority.Authority) authority.Authority
	}{
		{
			name: "WithoutCostBudgets",
			keep: LimitFilter{Requests: true, Concurrency: true, Tokens: true},
			call: WithoutCostBudgets,
		},
		{
			name: "RequestRateAuthorityWork",
			keep: LimitFilter{Requests: true, Concurrency: true},
			call: func(a authority.Authority) authority.Authority { return RequestRateAuthority(a, false) },
		},
		{
			name: "RequestRateAuthorityControl",
			keep: LimitFilter{Requests: true},
			call: func(a authority.Authority) authority.Authority { return RequestRateAuthority(a, true) },
		},
		{
			name: "BudgetsOnly",
			keep: LimitFilter{Budgets: true},
			call: func(a authority.Authority) authority.Authority {
				return FilterAuthorityLimits(a, LimitFilter{Budgets: true})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := fullTestAuthority()
			got := tc.call(orig)

			if got.DelegationAgentLimits == nil {
				t.Fatalf("DelegationAgentLimits dropped")
			}
			if got.DelegationAgentLimits.WorkloadDigest != "digest-1" || got.DelegationAgentLimits.WorkloadIssuerID == nil {
				t.Fatalf("DelegationAgentLimits metadata lost: %+v", got.DelegationAgentLimits)
			}
			assertAdmissionLimitsFiltered(t, "DelegationAgentLimits", got.DelegationAgentLimits.Limits, tc.keep)
			assertAdmissionLimitsFiltered(t, "RouteLimits[default]", got.Policy.RouteLimits["default"], tc.keep)
			assertAdmissionLimitsFiltered(t, "EndUser.Defaults", got.Policy.EndUserPolicy.Defaults, tc.keep)
			assertAdmissionLimitsFiltered(t, "EndUser.Overrides", got.Policy.EndUserPolicy.Overrides["user-1"], tc.keep)
			assertAdmissionLimitsFiltered(t, "ProjectEndUser.Defaults", got.ProjectEndUserPolicy.Defaults, tc.keep)
			assertAdmissionLimitsFiltered(t, "ProjectEndUser.Overrides", got.ProjectEndUserPolicy.Overrides["user-1"], tc.keep)

			if (got.Policy.RequestsPerMinute != nil) != tc.keep.Requests || (got.BudgetGroup.Limits.RequestsPerMinute != nil) != tc.keep.Requests {
				t.Fatalf("key/group RPM mismatch")
			}
			if (got.Policy.MaxConcurrency != nil) != tc.keep.Concurrency || (got.BudgetGroup.Limits.MaxConcurrency != nil) != tc.keep.Concurrency {
				t.Fatalf("key/group concurrency mismatch")
			}
			if (got.Policy.TokensPerMinute != nil) != tc.keep.Tokens || (got.BudgetGroup.Limits.TokensPerMinute != nil) != tc.keep.Tokens {
				t.Fatalf("key/group TPM mismatch")
			}
			if (got.InstallationBudget != nil) != tc.keep.Budgets || (got.OrganizationBudget != nil) != tc.keep.Budgets ||
				(got.ProjectBudget != nil) != tc.keep.Budgets || (len(got.ProjectAttributionBudgets) > 0) != tc.keep.Budgets {
				t.Fatalf("aggregate budgets mismatch")
			}

			// Verify original authority was not mutated.
			assertAdmissionLimitsFiltered(t, "orig.DelegationAgentLimits", orig.DelegationAgentLimits.Limits, LimitFilter{Requests: true, Concurrency: true, Tokens: true, Budgets: true})
			assertAdmissionLimitsFiltered(t, "orig.RouteLimits", orig.Policy.RouteLimits["default"], LimitFilter{Requests: true, Concurrency: true, Tokens: true, Budgets: true})
			assertAdmissionLimitsFiltered(t, "orig.EndUser", orig.Policy.EndUserPolicy.Overrides["user-1"], LimitFilter{Requests: true, Concurrency: true, Tokens: true, Budgets: true})
		})
	}
}
