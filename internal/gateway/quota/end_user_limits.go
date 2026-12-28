package quota

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
)

func (req KeyRequest) endUserBoundaries(l *keyauthority.ApplicableLimits) []callerBoundary {
	switch l.EndUser() {
	case keyauthority.EndUserRequired:
		return []callerBoundary{{endUserFailure: fault.InvalidRequest("invalid_end_user", "An end-user identity is required by policy.", nil)}}
	case keyauthority.EndUserBlocked:
		return []callerBoundary{{endUserFailure: &fault.Error{Status: http.StatusForbidden, Type: "permission_error", Code: "end_user_blocked", Message: "This end user is blocked by policy."}}}
	}
	var boundaries []callerBoundary
	for _, b := range [...]struct {
		scope   keyauthority.Scope
		project bool
		name    string
		param   string
	}{
		{keyauthority.ProjectUser, true, "project end-user", "end_user.project"},
		{keyauthority.KeyUser, false, "key end-user", "end_user.key"},
	} {
		policy := l.Policy(b.scope)
		if !policy.Limited() {
			continue
		}
		request, owner := req.reservation(l, b.scope, false)
		boundary := newCallerBoundary(request, owner, "This request exceeds the end-user token limit.", func(ex *limits.ExceededError) *fault.Error {
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry), b.name, b.param)
		})
		boundary.softCost = policy.IsSoft()
		boundary.missingOwner = b.project && l.ProjectID() == nil
		boundaries = append(boundaries, boundary)
	}
	return boundaries
}
