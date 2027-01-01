package authority

import (
	"slices"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

type Dimensions uint8

const (
	Requests Dimensions = 1 << iota
	Concurrency
	Tokens
	Budgets
)

func (a Authority) WithoutLimits(d Dimensions) Authority {
	next := a
	next.excluded |= d
	return next
}

func (a Authority) WithoutSharedRates() Authority {
	next := a
	next.sharedExcluded |= Requests | Concurrency
	return next
}

func (d Dimensions) apply(p AdmissionLimits) AdmissionLimits {
	if d == 0 {
		return p
	}
	selected := AdmissionLimits{
		CostBasis:                 p.CostBasis,
		EnforcementMode:           p.EnforcementMode,
		ThrottlePercent:           p.ThrottlePercent,
		ThrottleRequestsPerMinute: p.ThrottleRequestsPerMinute,
		ThrottleTokensPerMinute:   p.ThrottleTokensPerMinute,
		RolloverOverspend:         p.RolloverOverspend,
		RolloverUnusedCap:         p.RolloverUnusedCap,
	}
	if d&Requests == 0 {
		selected.RequestsPerMinute = p.RequestsPerMinute
	}
	if d&Concurrency == 0 {
		selected.MaxConcurrency = p.MaxConcurrency
	}
	if d&Tokens == 0 {
		selected.TokensPerMinute = p.TokensPerMinute
	}
	if d&Budgets == 0 {
		selected.DailyCostLimit = p.DailyCostLimit
		selected.WeeklyCostLimit = p.WeeklyCostLimit
		selected.MonthlyCostLimit = p.MonthlyCostLimit
		selected.TotalCostLimit = p.TotalCostLimit
		selected.BudgetDuration = p.BudgetDuration
	}
	return selected
}

// applyBudget is apply for an aggregate boundary, whose attribution entries may
// carry rates as well as cost caps.
func (d Dimensions) applyBudget(p BudgetPolicy) BudgetPolicy {
	if d&Requests != 0 {
		p.RequestsPerMinute = nil
	}
	if d&Concurrency != 0 {
		p.MaxConcurrency = nil
	}
	if d&Tokens != 0 {
		p.TokensPerMinute = nil
	}
	if d&Budgets != 0 {
		p.DailyCostLimit, p.WeeklyCostLimit, p.MonthlyCostLimit, p.TotalCostLimit, p.BudgetDuration = nil, nil, nil, nil, nil
	}
	return p
}

type Scope uint8

const (
	Key Scope = iota
	Agent
	Group
	Route
	Model
	ProjectUser
	KeyUser
	scopeCount
)

type ApplicableLimits struct {
	endUser                    EndUserStatus
	policies                   [scopeCount]AdmissionLimits
	key, lookup                string
	agent, agentLookup         string
	route, model, digest, pair string
	group, project             *string
	delegated                  bool
	increases                  map[string]string
	aggregates                 []aggregateLimit
	deferredThrottle           bool
}

func (a *Authority) LimitsFor(route string) ApplicableLimits {
	shared := a.excluded | a.sharedExcluded
	l := ApplicableLimits{
		key: a.ID, lookup: a.LimitsLookup(), route: route,
		digest: a.EndUserDigest, pair: a.DelegationPairDigest,
		group: a.BudgetGroup.ID, project: a.ProjectID, increases: a.BudgetIncreases,
	}
	l.policies[Key] = shared.apply(a.Policy.AdmissionLimits())
	if agent := a.DelegationAgentLimits; agent != nil {
		l.agent, l.agentLookup, l.delegated = agent.ID, agent.LookupID, true
		l.policies[Agent] = shared.apply(agent.Limits)
	}
	if a.BudgetGroup.ID != nil {
		l.policies[Group] = shared.apply(a.BudgetGroup.Limits)
	}
	if route != "" {
		l.policies[Route] = a.excluded.apply(a.Policy.RouteLimits[route])
	}
	projectUserLimits := a.ProjectEndUserPolicy.Limits(a.EndUserDigest)
	if resolved, ok := a.ProjectEndUsers.Lookup(a.EndUserDigest); ok {
		projectUserLimits = resolved
	}
	l.policies[ProjectUser] = shared.apply(projectUserLimits)
	l.policies[KeyUser] = shared.apply(a.Policy.EndUserPolicy.Limits(a.EndUserDigest))
	l.endUser = a.endUserStatus(a.EndUserDigest)
	l.aggregates = a.aggregateLimits()
	return l
}

func (a *Authority) LimitsForModel(route, model string) ApplicableLimits {
	l := a.LimitsFor(route)
	if model != "" {
		l.model = model
		policy := a.excluded.apply(a.Policy.ModelLimits[model])
		if policy.EnforcementMode == "" {
			policy.EnforcementMode = a.Policy.EnforcementMode
			if policy.EnforcementMode == "throttle" {
				if policy.ThrottlePercent == nil {
					policy.ThrottlePercent = a.Policy.ThrottlePercent
				}
				if policy.ThrottleRequestsPerMinute == nil {
					policy.ThrottleRequestsPerMinute = a.Policy.ThrottleRequestsPerMinute
				}
				if policy.ThrottleTokensPerMinute == nil {
					policy.ThrottleTokensPerMinute = a.Policy.ThrottleTokensPerMinute
				}
			}
		}
		l.policies[Model] = policy
	}
	return l
}

func (l *ApplicableLimits) KeyID() string          { return l.key }
func (l *ApplicableLimits) ProjectID() *string     { return l.project }
func (l *ApplicableLimits) Route() string          { return l.route }
func (l *ApplicableLimits) Model() string          { return l.model }
func (l *ApplicableLimits) EndUser() EndUserStatus { return l.endUser }

func (l *ApplicableLimits) Policy(s Scope) AdmissionLimits { return l.policies[s] }

func (l ApplicableLimits) CostBudgeted() bool {
	for _, p := range l.policies {
		if p.CostBudgeted() {
			return true
		}
	}
	for _, b := range l.aggregates {
		if b.policy.CostBudgeted() {
			return true
		}
	}
	return false
}

func (l ApplicableLimits) Without(d Dimensions) ApplicableLimits {
	if d == 0 {
		return l
	}
	selected := l
	for scope, p := range l.policies {
		selected.policies[scope] = d.apply(p)
	}
	selected.aggregates = nil
	for _, b := range l.aggregates {
		excluded := d
		if l.deferredThrottle && b.throttlesSharedRates() {
			excluded &^= Requests | Concurrency
		}
		if b.policy = excluded.applyBudget(b.policy); b.policy.Limited() {
			selected.aggregates = append(selected.aggregates, b)
		}
	}
	return selected
}

// DeferThrottled splits an admission made in two steps. A throttled boundary's
// rates depend on its cost, so first omits it and then keeps its request and
// concurrency limits for the step that judges the cost. deferred reports that
// work dispatched between the steps would run outside those limits.
func (l ApplicableLimits) DeferThrottled() (first, then ApplicableLimits, deferred bool) {
	first, then = l, l
	if slices.ContainsFunc(l.aggregates, aggregateLimit.throttlesSharedRates) {
		first.aggregates = slices.DeleteFunc(slices.Clone(l.aggregates), aggregateLimit.throttlesSharedRates)
		then.deferredThrottle, deferred = true, true
	}
	return first, then, deferred
}

func (b aggregateLimit) throttlesSharedRates() bool {
	return b.policy.IsThrottle() && b.policy.CostBudgeted() && (b.policy.RequestsPerMinute != nil || b.policy.MaxConcurrency != nil)
}

func (l ApplicableLimits) TokenBudgeted() bool {
	for _, p := range l.policies {
		if p.TokensPerMinute != nil {
			return true
		}
	}
	for _, b := range l.aggregates {
		if b.policy.TokensPerMinute != nil {
			return true
		}
	}
	return false
}

func (l *ApplicableLimits) identity(s Scope) (limits.Owner, string) {
	owner := limits.Owner{Basis: limits.Basis(l.policies[s].CostBasis)}
	switch s {
	case Key:
		owner.Kind, owner.ID = limits.OwnerKey, l.key
		return owner, l.lookup
	case Agent:
		owner.Kind, owner.ID = limits.OwnerKey, l.agent
		return owner, l.agentLookup
	case Group:
		owner.Kind, owner.ID = limits.OwnerGroup, ptr.Value(l.group)
		return owner, limits.BudgetGroupLookup(owner.ID)
	case Route:
		owner.Kind, owner.ID = limits.OwnerAggregate, limits.KeyRouteBudgetID(l.key, l.route)
		return owner, limits.AggregateBudgetLookup(owner.ID)
	case Model:
		owner.Kind, owner.ID = limits.OwnerAggregate, limits.KeyModelBudgetID(l.key, l.model)
		return owner, limits.AggregateBudgetLookup(owner.ID)
	case KeyUser:
		owner.Kind, owner.ID = limits.OwnerEndUser, limits.EndUserKeyID(l.key, l.digest)
	case ProjectUser:
		owner.Kind = limits.OwnerEndUser
		if l.project != nil {
			owner.ID = limits.EndUserProjectID(*l.project, l.digest)
		}
	}
	return owner, limits.EndUserLookup(owner.ID)
}

func (l *ApplicableLimits) Rate(s Scope) (lookup string, requests, concurrency *int64) {
	p := l.Policy(s)
	if p.RequestsPerMinute == nil && p.MaxConcurrency == nil {
		return "", nil, nil
	}
	_, id := l.identity(s)
	return id, p.RequestsPerMinute, p.MaxConcurrency
}

func (l ApplicableLimits) Boundary(s Scope) CostBoundary {
	p := l.policies[s]
	owner, lookup := l.identity(s)
	budget := limits.BudgetWithTotal(owner, p.DailyCostLimit, p.WeeklyCostLimit, p.MonthlyCostLimit, p.TotalCostLimit, p.BudgetDuration, l.increases[owner.ID])
	if budget != nil {
		budget.Soft = p.IsSoft()
		budget.EnforcementMode = p.EffectiveEnforcementMode()
		budget.ThrottlePercent = ptr.Value(p.ThrottlePercent)
		budget.ThrottleRequestsPerMinute = p.ThrottleRequestsPerMinute
		budget.ThrottleTokensPerMinute = p.ThrottleTokensPerMinute
		budget.RolloverOverspend = p.RolloverOverspend
		budget.RolloverUnusedCap = p.RolloverUnusedCap
	}
	return CostBoundary{
		Owner:                     owner,
		Lookup:                    lookup,
		Budget:                    budget,
		Soft:                      p.IsSoft(),
		EnforcementMode:           p.EffectiveEnforcementMode(),
		ThrottlePercent:           ptr.Value(p.ThrottlePercent),
		ThrottleRequestsPerMinute: p.ThrottleRequestsPerMinute,
		ThrottleTokensPerMinute:   p.ThrottleTokensPerMinute,
	}
}
