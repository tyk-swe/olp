package authority

import (
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

type BudgetGroupPolicy struct {
	ID            *string
	LimitTemplate *string
	Limits        AdmissionLimits
}

func (a Authority) BudgetAttribution() map[string]string {
	if a.DelegationPairDigest == "" {
		return a.Attribution
	}
	return maps.Collect(func(yield func(string, string) bool) {
		for key, value := range a.Attribution {
			if key != attribution.DelegationPairKey && !yield(key, value) {
				return
			}
		}
		yield(attribution.DelegationPairKey, a.DelegationPairDigest)
	})
}

type AggregateAccount struct{ Level, Key, Value string }

type CostBoundary struct {
	Owner     limits.Owner
	Lookup    string
	Budget    *limits.CostBudget
	Aggregate *AggregateAccount
}

type costLimits struct{ daily, weekly, monthly *string }

func (a Authority) costBoundary(owner limits.Owner, lookup string, l costLimits) CostBoundary {
	return CostBoundary{
		Owner: owner, Lookup: lookup,
		Budget: limits.Budget(owner, l.daily, l.weekly, l.monthly, a.BudgetIncreases[owner.ID]),
	}
}

func (a Authority) aggregateBoundary(account AggregateAccount, owner string, basis limits.Basis, l costLimits) CostBoundary {
	boundary := a.costBoundary(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: basis}, limits.AggregateBudgetLookup(owner), l)
	return CostBoundary{Owner: boundary.Owner, Lookup: boundary.Lookup, Budget: boundary.Budget, Aggregate: &account}
}

func (a Authority) KeyCostBoundary() CostBoundary {
	return a.costBoundary(limits.Owner{ID: a.ID, Kind: limits.OwnerKey, Basis: limits.Basis(a.Policy.CostBasis)}, a.LimitsLookup(),
		costLimits{a.Policy.DailyCostLimit, a.Policy.WeeklyCostLimit, a.Policy.MonthlyCostLimit})
}

func (a Authority) delegationAgentBoundary() []CostBoundary {
	agent := a.DelegationAgentLimits
	if agent == nil {
		return nil
	}
	return []CostBoundary{a.costBoundary(limits.Owner{ID: agent.ID, Kind: limits.OwnerKey, Basis: limits.Basis(agent.Limits.CostBasis)}, agent.LookupID,
		costLimits{agent.Limits.DailyCostLimit, agent.Limits.WeeklyCostLimit, agent.Limits.MonthlyCostLimit})}
}

func (a Authority) groupBoundary() []CostBoundary {
	group := a.BudgetGroup
	if group.ID == nil || !group.Limits.CostBudgeted() {
		return nil
	}
	return []CostBoundary{a.costBoundary(limits.Owner{ID: *group.ID, Kind: limits.OwnerGroup, Basis: limits.Basis(group.Limits.CostBasis)}, limits.BudgetGroupLookup(*group.ID),
		costLimits{group.Limits.DailyCostLimit, group.Limits.WeeklyCostLimit, group.Limits.MonthlyCostLimit})}
}

func (p *BudgetPolicy) costLimits() costLimits {
	return costLimits{p.DailyCostLimit, p.WeeklyCostLimit, p.MonthlyCostLimit}
}

func (a Authority) aggregateBoundaries() ([]CostBoundary, bool) {
	boundaries := []CostBoundary{}
	for _, level := range [...]struct {
		name, subject string
		policy        *BudgetPolicy
	}{
		{"installation", a.InstallationID, a.InstallationBudget},
		{"organization", ptr.Value(a.OrganizationID), a.OrganizationBudget},
		{"project", ptr.Value(a.ProjectID), a.ProjectBudget},
	} {
		if !level.policy.Limited() {
			continue
		}
		if level.subject == "" {
			return nil, false
		}
		boundaries = append(boundaries, a.aggregateBoundary(AggregateAccount{Level: level.name, Key: level.subject},
			limits.AggregateBudgetID(level.name, level.subject), level.policy.Basis(), level.policy.costLimits()))
	}
	return boundaries, true
}

func (a Authority) attributionBoundary(key, value string, basis limits.Basis, l costLimits) CostBoundary {
	return a.aggregateBoundary(AggregateAccount{Level: "attribution", Key: key, Value: value},
		limits.AttributionBudgetID(*a.ProjectID, key, value), basis, l)
}

func (a Authority) attributionBoundaries() ([]CostBoundary, bool) {
	boundaries := []CostBoundary{}
	labels := a.BudgetAttribution()
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		policy, found := a.ProjectAttributionBudgets[key][labels[key]]
		if !found || !policy.Limited() {
			continue
		}
		if a.ProjectID == nil {
			return nil, false
		}
		boundaries = append(boundaries, a.attributionBoundary(key, labels[key], policy.Basis(), policy.costLimits()))
	}
	pairPolicy, hasPairPolicy := a.ProjectAttributionBudgets[attribution.DelegationPairKey][a.DelegationPairDigest]
	if a.DelegationPairDigest == "" || hasPairPolicy && pairPolicy.Limited() {
		return boundaries, true
	}
	if a.ProjectID == nil {
		return nil, false
	}
	return append(boundaries, a.attributionBoundary(attribution.DelegationPairKey, a.DelegationPairDigest, limits.BasisCost, costLimits{})), true
}

func (a Authority) endUserBoundaries() ([]CostBoundary, bool) {
	boundaries := []CostBoundary{}
	if a.EndUserDigest == "" {
		return boundaries, true
	}
	projectPolicy, keyPolicy := a.ProjectEndUserPolicy.Limits(a.EndUserDigest), a.Policy.EndUserPolicy.Limits(a.EndUserDigest)
	if projectPolicy.CostBudgeted() {
		if a.ProjectID == nil {
			return nil, false
		}
		boundaries = append(boundaries, a.endUserBoundary(limits.EndUserProjectID(*a.ProjectID, a.EndUserDigest), projectPolicy))
	}
	if keyPolicy.CostBudgeted() {
		boundaries = append(boundaries, a.endUserBoundary(limits.EndUserKeyID(a.ID, a.EndUserDigest), keyPolicy))
	}
	return boundaries, true
}

type CostBoundaries struct {
	Boundaries []CostBoundary
	Resolved   bool
}

func (r CostBoundaries) CostBudgeted() bool {
	return slices.ContainsFunc(r.Boundaries, func(b CostBoundary) bool { return b.Budget != nil })
}

func (r CostBoundaries) Owners() []limits.Owner {
	owners := make([]limits.Owner, 0, len(r.Boundaries))
	for _, boundary := range r.Boundaries {
		owners = append(owners, boundary.Owner)
	}
	return owners
}

func (r CostBoundaries) Admissions() []limits.Boundary {
	admissions := make([]limits.Boundary, 0, len(r.Boundaries))
	for _, boundary := range r.Boundaries {
		admissions = append(admissions, limits.Boundary{Owner: boundary.Owner, Budget: boundary.Budget})
	}
	return admissions
}

func (a Authority) routeBoundary(route string) []CostBoundary {
	policy := a.Policy.RouteLimits[route]
	if route == "" || !policy.CostBudgeted() {
		return nil
	}
	owner := limits.KeyRouteBudgetID(a.ID, route)
	return []CostBoundary{a.costBoundary(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: limits.Basis(policy.CostBasis)}, limits.AggregateBudgetLookup(owner),
		costLimits{policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit})}
}

func (a Authority) CostBoundaries(route string) CostBoundaries {
	aggregates, resolved := a.aggregateBoundaries()
	if !resolved {
		return CostBoundaries{}
	}
	attributed, resolved := a.attributionBoundaries()
	if !resolved {
		return CostBoundaries{}
	}
	endUsers, resolved := a.endUserBoundaries()
	if !resolved {
		return CostBoundaries{}
	}
	return CostBoundaries{
		Boundaries: slices.Concat([]CostBoundary{a.KeyCostBoundary()}, a.delegationAgentBoundary(), a.groupBoundary(), a.routeBoundary(route), aggregates, attributed, endUsers),
		Resolved:   true,
	}
}

func (a Authority) endUserBoundary(owner string, policy AdmissionLimits) CostBoundary {
	return a.costBoundary(limits.Owner{ID: owner, Kind: limits.OwnerEndUser, Basis: limits.Basis(policy.CostBasis)}, limits.EndUserLookup(owner),
		costLimits{policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit})
}

func (a *Authority) CostBudgetedForRoute(route string) bool {
	return a.Policy.AdmissionLimits().CostBudgeted() ||
		a.DelegationAgentLimits != nil && a.DelegationAgentLimits.Limits.CostBudgeted() ||
		a.BudgetGroup.ID != nil && a.BudgetGroup.Limits.CostBudgeted() ||
		a.Policy.RouteLimits[route].CostBudgeted() ||
		a.Policy.EndUserPolicy.Limits(a.EndUserDigest).CostBudgeted() ||
		a.ProjectEndUserPolicy.Limits(a.EndUserDigest).CostBudgeted() ||
		a.InstallationBudget.Limited() || a.OrganizationBudget.Limited() || a.ProjectBudget.Limited() ||
		a.ProjectAttributionBudgets.Matches(a.BudgetAttribution())
}

func (a *Authority) TokenBudgeted(route string) bool {
	return a.Policy.TokensPerMinute != nil ||
		a.DelegationAgentLimits != nil && a.DelegationAgentLimits.Limits.TokensPerMinute != nil ||
		a.BudgetGroup.ID != nil && a.BudgetGroup.Limits.TokensPerMinute != nil ||
		a.Policy.RouteLimits[route].TokensPerMinute != nil ||
		a.Policy.EndUserPolicy.Limits(a.EndUserDigest).TokensPerMinute != nil ||
		a.ProjectEndUserPolicy.Limits(a.EndUserDigest).TokensPerMinute != nil
}

// UnboundedWorkBudgeted reports caps that need a provider-enforced output bound.
// Caller-paid exemptions waive cost caps, never token caps.
func (a *Authority) UnboundedWorkBudgeted(route string, costExempt bool) bool {
	return !costExempt && a.CostBudgetedForRoute(route) || a.TokenBudgeted(route)
}

func NormalizedBudget(policy *BudgetPolicy) *BudgetPolicy {
	if !policy.Limited() {
		return nil
	}
	return policy
}
