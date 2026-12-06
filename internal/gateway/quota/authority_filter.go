package quota

import (
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"maps"
)

type LimitFilter struct {
	Requests    bool
	Concurrency bool
	Tokens      bool
	Budgets     bool
}

func FilterAuthorityLimits(authority keyauthority.Authority, keep LimitFilter) keyauthority.Authority {
	if authority.DelegationAgentLimits != nil {
		agent := *authority.DelegationAgentLimits
		agent.Limits = filterAdmissionLimits(agent.Limits, keep)
		authority.DelegationAgentLimits = &agent
	}
	if !keep.Requests {
		authority.Policy.RequestsPerMinute = nil
		authority.BudgetGroupRPM = nil
	}
	if !keep.Concurrency {
		authority.Policy.MaxConcurrency = nil
		authority.BudgetGroupConcurrency = nil
	}
	if !keep.Tokens {
		authority.Policy.TokensPerMinute = nil
		authority.BudgetGroupTPM = nil
	}
	if !keep.Budgets {
		authority.Policy.DailyCostLimit = nil
		authority.Policy.WeeklyCostLimit = nil
		authority.Policy.MonthlyCostLimit = nil
		authority.BudgetGroupDailyCostLimit = nil
		authority.BudgetGroupWeeklyCostLimit = nil
		authority.BudgetGroupMonthlyCostLimit = nil
		authority.InstallationBudget = nil
		authority.OrganizationBudget = nil
		authority.ProjectBudget = nil
		authority.ProjectAttributionBudgets = nil
	}
	if authority.Policy.RouteLimits != nil {
		routes := maps.Clone(authority.Policy.RouteLimits)
		for slug, limits := range routes {
			routes[slug] = filterAdmissionLimits(limits, keep)
		}
		authority.Policy.RouteLimits = routes
	}
	authority.Policy.EndUserPolicy = filterEndUserPolicy(authority.Policy.EndUserPolicy, keep)
	authority.ProjectEndUserPolicy = filterEndUserPolicy(authority.ProjectEndUserPolicy, keep)
	return authority
}

func filterAdmissionLimits(limits keyauthority.AdmissionLimits, keep LimitFilter) keyauthority.AdmissionLimits {
	if !keep.Requests {
		limits.RequestsPerMinute = nil
	}
	if !keep.Concurrency {
		limits.MaxConcurrency = nil
	}
	if !keep.Tokens {
		limits.TokensPerMinute = nil
	}
	if !keep.Budgets {
		limits.DailyCostLimit = nil
		limits.WeeklyCostLimit = nil
		limits.MonthlyCostLimit = nil
	}
	return limits
}

func filterEndUserPolicy(policy *keyauthority.EndUserPolicy, keep LimitFilter) *keyauthority.EndUserPolicy {
	if policy == nil {
		return nil
	}
	filtered := *policy
	filtered.Defaults = filterAdmissionLimits(policy.Defaults, keep)
	if policy.Overrides != nil {
		overrides := maps.Clone(policy.Overrides)
		for digest, limits := range overrides {
			overrides[digest] = filterAdmissionLimits(limits, keep)
		}
		filtered.Overrides = overrides
	}
	return &filtered
}
