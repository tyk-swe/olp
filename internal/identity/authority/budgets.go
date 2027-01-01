package authority

import (
	"cmp"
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

type AggregateAccount struct{ Level, Key, Value string }

type CostBoundary struct {
	Owner                     limits.Owner
	Lookup                    string
	Budget                    *limits.CostBudget
	Aggregate                 *AggregateAccount
	RequestsPerMinute         *int64
	TokensPerMinute           *int64
	MaxConcurrency            *int64
	Soft                      bool
	EnforcementMode           string
	ThrottlePercent           int
	ThrottleRequestsPerMinute *int64
	ThrottleTokensPerMinute   *int64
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

func NormalizedBudget(policy *BudgetPolicy) *BudgetPolicy {
	if !policy.Limited() {
		return nil
	}
	return policy
}

type aggregateLimit struct {
	account AggregateAccount
	policy  BudgetPolicy
}

func (a *Authority) aggregateLimits() []aggregateLimit {
	excluded := a.excluded | a.sharedExcluded
	var result []aggregateLimit
	for _, level := range [...]struct {
		name, subject string
		policy        *BudgetPolicy
	}{
		{"installation", a.InstallationID, a.InstallationBudget},
		{"organization", ptr.Value(a.OrganizationID), a.OrganizationBudget},
		{"project", ptr.Value(a.ProjectID), a.ProjectBudget},
	} {
		if excluded&Budgets == 0 && level.policy.CostBudgeted() {
			result = append(result, aggregateLimit{AggregateAccount{Level: level.name, Key: level.subject}, *level.policy})
		}
	}
	if len(a.ProjectAttributionBudgets) == 0 {
		return result
	}
	start := len(result)
	for key, value := range a.Attribution {
		if key == attribution.DelegationPairKey && a.DelegationPairDigest != "" {
			continue
		}
		policy := excluded.applyBudget(a.ProjectAttributionBudgets[key][value])
		if policy.Limited() {
			result = append(result, aggregateLimit{AggregateAccount{"attribution", key, value}, policy})
		}
	}
	if pair := a.DelegationPairDigest; pair != "" {
		policy := excluded.applyBudget(a.ProjectAttributionBudgets[attribution.DelegationPairKey][pair])
		if policy.Limited() {
			result = append(result, aggregateLimit{AggregateAccount{"attribution", attribution.DelegationPairKey, pair}, policy})
		}
	}
	slices.SortFunc(result[start:], func(a, b aggregateLimit) int { return cmp.Compare(a.account.Key, b.account.Key) })
	return result
}

func (l *ApplicableLimits) costBoundary(owner limits.Owner, lookup string, aggregate *AggregateAccount, p AdmissionLimits) CostBoundary {
	budget := limits.BudgetWithTotal(owner, p.DailyCostLimit, p.WeeklyCostLimit, p.MonthlyCostLimit, p.TotalCostLimit, p.BudgetDuration, l.increases[owner.ID])
	mode := p.EffectiveEnforcementMode()
	if budget != nil {
		budget.Soft = p.IsSoft()
		budget.EnforcementMode = mode
		budget.ThrottlePercent = ptr.Value(p.ThrottlePercent)
		budget.ThrottleRequestsPerMinute = p.ThrottleRequestsPerMinute
		budget.ThrottleTokensPerMinute = p.ThrottleTokensPerMinute
		budget.RolloverOverspend = p.RolloverOverspend
		budget.RolloverUnusedCap = p.RolloverUnusedCap
	}
	return CostBoundary{
		Owner:                     owner,
		Lookup:                    lookup,
		Aggregate:                 aggregate,
		Budget:                    budget,
		RequestsPerMinute:         p.RequestsPerMinute,
		TokensPerMinute:           p.TokensPerMinute,
		MaxConcurrency:            p.MaxConcurrency,
		Soft:                      p.IsSoft(),
		EnforcementMode:           mode,
		ThrottlePercent:           ptr.Value(p.ThrottlePercent),
		ThrottleRequestsPerMinute: p.ThrottleRequestsPerMinute,
		ThrottleTokensPerMinute:   p.ThrottleTokensPerMinute,
	}
}

func (l *ApplicableLimits) aggregateBoundary(b aggregateLimit) CostBoundary {
	p, account := b.policy, b.account
	var id string
	if account.Level == "attribution" {
		id = limits.AttributionBudgetID(ptr.Value(l.project), account.Key, account.Value)
	} else if account.Key != "" {
		id = limits.AggregateBudgetID(account.Level, account.Key)
	}
	owner := limits.Owner{ID: id, Kind: limits.OwnerAggregate, Basis: p.Basis()}
	return l.costBoundary(owner, limits.AggregateBudgetLookup(id), &account, p.admissionLimits())
}

func (l *ApplicableLimits) Aggregates(yield func(CostBoundary) bool) {
	for _, b := range l.aggregates {
		if !yield(l.aggregateBoundary(b)) {
			return
		}
	}
}

func (l *ApplicableLimits) debitCapped(scope Scope) bool {
	if l.digest == "" && (scope == KeyUser || scope == ProjectUser) {
		return false
	}
	return l.Policy(scope).CostBudgeted()
}

func (l *ApplicableLimits) ownersResolved() bool {
	if l.project == nil && (l.pair != "" || l.debitCapped(ProjectUser)) {
		return false
	}
	for _, b := range l.aggregates {
		if b.account.Level == "attribution" {
			if l.project == nil {
				return false
			}
		} else if b.account.Key == "" {
			return false
		}
	}
	return true
}

func (l ApplicableLimits) DebitStatus() (budgeted, resolved bool) {
	if !l.ownersResolved() {
		return false, false
	}
	for scope := range l.policies {
		if l.debitCapped(Scope(scope)) {
			return true, true
		}
	}
	for _, b := range l.aggregates {
		if b.policy.CostBudgeted() {
			return true, true
		}
	}
	return false, true
}

func (l ApplicableLimits) CostBoundaries() CostBoundaries {
	if !l.ownersResolved() {
		return CostBoundaries{}
	}
	result := []CostBoundary{l.Boundary(Key)}
	if l.delegated {
		result = append(result, l.Boundary(Agent))
	}
	for _, scope := range [...]Scope{Group, Route, Model} {
		if l.debitCapped(scope) {
			result = append(result, l.Boundary(scope))
		}
	}
	pairUncapped := l.pair != ""
	for b := range l.Aggregates {
		isPair := b.Aggregate.Level == "attribution" && b.Aggregate.Key == attribution.DelegationPairKey
		if isPair {
			pairUncapped = false
		}
		if b.Budget != nil || isPair {
			result = append(result, b)
		}
	}
	if pairUncapped {
		result = append(result, l.aggregateBoundary(aggregateLimit{account: AggregateAccount{"attribution", attribution.DelegationPairKey, l.pair}}))
	}
	for _, scope := range [...]Scope{ProjectUser, KeyUser} {
		if l.debitCapped(scope) {
			result = append(result, l.Boundary(scope))
		}
	}
	return CostBoundaries{Boundaries: result, Resolved: true}
}
