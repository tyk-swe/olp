package kernel

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

// System work has no key/group/end-user spend but shares aggregate invoice caps.
func (s *Admission) reserveSystemBudgets(ctx context.Context, x *Run) *fault.Error {
	source := s.budgetAuthority
	if source == nil {
		return nil
	}
	authority, err := source.BudgetAuthority(x.Plan.Leg.Route.ProjectID)
	if err != nil {
		return quota.LimitsUnavailable()
	}
	x.Caller.authority.BudgetIncreases = authority.BudgetIncreases
	x.Caller.authority.OrganizationID = authority.OrganizationID
	x.Caller.authority.OrganizationBudget = authority.OrganizationBudget
	x.Caller.authority.InstallationID = authority.InstallationID
	x.Caller.authority.InstallationBudget = authority.InstallationBudget
	x.Caller.authority.ProjectBudget = authority.ProjectBudget
	x.Caller.authority.ProjectAttributionBudgets = authority.ProjectAttributionBudgets
	authority = authority.WithRequestContext(x.Caller.attribution, authority.EndUserDigest)

	if x.CallerCostExempt() {
		authority = authority.WithoutLimits(keyauthority.Budgets)
	}
	applicable := authority.LimitsFor(x.limitRoute())
	costChecked := applicable.CostBudgeted()
	if costChecked {
		if failure := s.Quota.CheckCostAccounting(ctx); failure != nil {
			return failure
		}
	}
	// Shadows and probes arrive unsized, and an attribution token rate needs a size.
	if x.Input.estimate == 0 && applicable.TokenBudgeted() {
		x.Input.estimate = requestEstimate(x)
	}
	var failure *fault.Error
	x.Accounting.lease, failure = s.Quota.ReserveAggregateBudgets(ctx, applicable, time.Duration(x.Plan.Leg.Route.OverallTimeout)*time.Millisecond, s.plan.costReservation(x, applicable), x.Input.estimate, costChecked)
	return failure
}

func (x *Run) AdmissionAuthority(authority keyauthority.Authority) keyauthority.Authority {
	if x == nil {
		return authority
	}
	current := authority.WithRequestContext(x.Caller.attribution, authority.EndUserDigest)
	if x.Bindings.retainedAdmission != nil {
		return x.Bindings.retainedAdmission.Authority(current, x.CallerCostExempt())
	}
	if (x.Caller.actor == "api_key_resource" && x.Bindings.unpricedRetainedControl()) || x.CallerCostExempt() {
		return current.WithoutLimits(keyauthority.Budgets)
	}
	return current
}

func (x *Run) admissionLimits(authority keyauthority.Authority) keyauthority.ApplicableLimits {
	admitted := x.AdmissionAuthority(authority)
	return admitted.LimitsFor(x.limitRoute())
}

func (x *Run) admissionLimitsForModel(authority keyauthority.Authority, model string) keyauthority.ApplicableLimits {
	admitted := x.AdmissionAuthority(authority)
	return admitted.LimitsForModel(x.limitRoute(), model)
}

// limitRoute matches the route used by request accounting. Collection reads have
// no single route; collection readers admit each represented route separately.
func (x *Run) limitRoute() string {
	if route := x.Plan.named(); route != nil {
		return route.Slug
	}
	return ""
}

func (x *Run) keyRequest(tokens int64, ttl time.Duration, cost quota.CostReservation) quota.KeyRequest {
	return quota.KeyRequest{Surface: x.Identity.clientSurface(), Tokens: tokens, TTL: ttl, Cost: cost}
}

// requestEstimate covers any provider the pinned route may select. Connection
// defaults affect what is actually sent, even when the client omitted a bound.
// Each attempt is priced once, for its own provider and model, so the cost
// grows with the targets of a route and not with their square.
func requestEstimate(x *Run) int64 {
	var reserved int64
	for _, attempt := range x.Plan.Leg.attempts {
		provider, _ := x.attemptProvider(attempt)
		reserved = max(reserved, x.preparation().attemptReservation(attempt, &provider))
	}
	return max(reserved, 1)
}

// settledTokens accounts for every attempted provider, not just the last one.
// Uncertain attempts retain an estimate rather than refunding unknown work.
func (x *Run) settledTokens() *int64 {
	return x.Accounting.settledTokensFor(x.Accounting.facts, x.Input.estimate)
}

func (x *Accounting) settledTokensFor(facts []events.AttemptFact, estimate int64) *int64 {
	return quota.SettledTokens(facts, estimate, x.cache == nil || x.cache.CountsTokens())
}

func (s *Admission) ReserveRouteKey(ctx context.Context, x *Run, authority keyauthority.Authority) *fault.Error {
	overall := time.Duration(x.Plan.primary.OverallTimeout) * time.Millisecond
	var e *fault.Error
	admitted := x.admissionLimits(authority)
	x.Accounting.lease, e = s.Quota.ReserveKey(ctx, admitted, x.keyRequest(x.Input.estimate, overall, quota.CostReservation{}))
	return e
}

func (s *Admission) ReserveAttemptKeyCosted(ctx context.Context, x *Run, authority keyauthority.Authority, attempt routing.Attempt) *fault.Error {
	overall := time.Duration(x.Plan.Leg.Route.OverallTimeout) * time.Millisecond
	admitted := x.admissionLimits(authority)
	var e *fault.Error
	x.Accounting.lease, e = s.Quota.ReserveKey(ctx, admitted, x.keyRequest(x.Input.estimate, overall, x.attemptCostReservation(admitted, attempt)))
	return e
}

func (s *Admission) AdmitKeyRequest(parent context.Context, x *Run, authority keyauthority.Authority, ttl time.Duration) (context.Context, func(), *fault.Error) {
	x.Caller.budgetGroupID = authority.BudgetGroup.ID
	ctx, cancel := context.WithTimeout(parent, ttl)
	var e *fault.Error
	admitted := x.admissionLimits(authority)
	x.Accounting.lease, e = s.Quota.ReserveKey(ctx, admitted, x.keyRequest(quota.ResourceEstimate, ttl, quota.CostReservation{}))
	if e != nil {
		cancel()
		return nil, nil, e
	}
	return ctx, func() {
		s.settle.SettleAdmission(ctx, x)
		cancel()
	}, nil
}
