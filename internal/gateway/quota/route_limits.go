package quota

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (a *Admission) ReserveRouteRead(ctx context.Context, applicable keyauthority.ApplicableLimits, ttl time.Duration, costChecked *bool) (*admission.Lease, *fault.Error) {
	tracker := &pendingTracker{costChecked: *costChecked}
	req := KeyRequest{Tokens: ResourceEstimate, TTL: ttl}
	boundary, ok := req.routeBoundary(&applicable)
	if !ok {
		return nil, nil
	}
	lease, failure := a.reserveCallerBoundary(ctx, applicable.KeyID(), boundary, tracker)
	*costChecked = tracker.costChecked
	return lease, failure
}

func (req KeyRequest) routeBoundary(l *keyauthority.ApplicableLimits) (callerBoundary, bool) {
	policy := l.Policy(keyauthority.Route)
	if !policy.Limited() {
		return callerBoundary{}, false
	}
	request, owner := req.reservation(l, keyauthority.Route, false)
	route := l.Route()
	boundary := newCallerBoundary(request, owner, "This request exceeds the API key token limit for this route.", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry)
		param := "route_limits." + route
		failure.Param = &param
		failure.Message = "The API key limit for this route was exhausted."
		return failure
	})
	boundary.softCost = policy.IsSoft()
	boundary.tokenFirst = true
	return boundary, true
}
