package quota

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (a *Admission) ReserveRouteRead(ctx context.Context, authority *keyauthority.Authority, slug string, ttl time.Duration, costChecked *bool) (*admission.Lease, *fault.Error) {
	tracker := &pendingTracker{costChecked: *costChecked}
	req := KeyRequest{Route: slug, Tokens: ResourceEstimate, TTL: ttl}
	boundary, ok := req.routeBoundary(authority)
	if !ok {
		return nil, nil
	}
	lease, failure := a.reserveCallerBoundary(ctx, authority.ID, boundary, tracker)
	*costChecked = tracker.costChecked
	return lease, failure
}

func (req KeyRequest) routeBoundary(authority *keyauthority.Authority) (callerBoundary, bool) {
	policy := authority.Policy.RouteLimits[req.Route]
	if !policy.Limited() {
		return callerBoundary{}, false
	}
	owner := limits.KeyRouteBudgetID(authority.ID, req.Route)
	request := req.Cost.On(admission.Request{
		Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: req.TTL,
		Rate: admission.RateLimits{RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency, Tokens: req.Tokens},
		Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: limits.Basis(policy.CostBasis)},
			policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
	})
	boundary := newCallerBoundary(request, owner, "This request exceeds the API key token limit for this route.", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
		param := "route_limits." + req.Route
		failure.Param = &param
		failure.Message = "The API key limit for this route was exhausted."
		return failure
	})
	boundary.tokenFirst = true
	return boundary, true
}
