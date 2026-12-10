package quota

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (a *Admission) ReserveRouteLimits(ctx context.Context, authority *keyauthority.Authority, route string, estimate int64, ttl time.Duration, hold CostReservation, costChecked *bool) (*admission.Lease, *fault.Error) {
	tracker := &pendingTracker{costChecked: *costChecked}
	boundary, ok := routeBoundary(authority, route, estimate, ttl, hold)
	if !ok {
		return nil, nil
	}
	lease, failure := a.reserveCallerBoundary(ctx, authority.ID, boundary, tracker)
	*costChecked = tracker.costChecked
	return lease, failure
}

func routeBoundary(authority *keyauthority.Authority, route string, estimate int64, ttl time.Duration, hold CostReservation) (callerBoundary, bool) {
	policy := authority.Policy.RouteLimits[route]
	if !policy.Limited() {
		return callerBoundary{}, false
	}
	owner := limits.KeyRouteBudgetID(authority.ID, route)
	request := hold.On(admission.Request{
		Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: ttl,
		Rate: admission.RateLimits{RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency, Tokens: estimate},
		Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: limits.Basis(policy.CostBasis)},
			policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
	})
	boundary := newCallerBoundary(request, owner, "This request exceeds the API key token limit for this route.", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
		param := "route_limits." + route
		failure.Param = &param
		failure.Message = "The API key limit for this route was exhausted."
		return failure
	})
	boundary.tokenFirst = true
	return boundary, true
}
