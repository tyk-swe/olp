package quota

import (
	"context"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

// ReserveModel enforces the API key's per-model limits for a resolved upstream
// model during attempt admission. It returns (nil, nil) when no per-model limit
// is configured for the target model.
func (a *Admission) ReserveModel(ctx context.Context, applicable keyauthority.ApplicableLimits, req KeyRequest) (*admission.Lease, *fault.Error) {
	selected := applicable.Without(req.Exclude)
	boundary, ok := req.modelBoundary(&selected)
	if !ok {
		return nil, nil
	}
	tracker := &pendingTracker{}
	return a.reserveCallerBoundary(ctx, applicable.KeyID(), boundary, tracker)
}

func (req KeyRequest) modelBoundary(l *keyauthority.ApplicableLimits) (callerBoundary, bool) {
	policy := l.Policy(keyauthority.Model)
	if !policy.Limited() {
		return callerBoundary{}, false
	}
	request, owner := req.reservation(l, keyauthority.Model, false)
	model := l.Model()
	boundary := newCallerBoundary(request, owner, "This request exceeds the API key token limit for model "+model+".", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry)
		param := "model_limits." + model
		failure.Param = &param
		failure.Message = "The API key limit for model " + model + " was exhausted."
		return failure
	})
	boundary.softCost = policy.IsSoft()
	boundary.tokenFirst = true
	return boundary, true
}
