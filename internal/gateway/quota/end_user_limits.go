package quota

import (
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func buildEndUserBoundaries(authority *keyauthority.Authority, estimate int64, ttl time.Duration, hold CostReservation) []callerBoundary {
	if authority.Policy.EndUserPolicy == nil && authority.ProjectEndUserPolicy == nil {
		return nil
	}
	if authority.EndUserDigest == "" {
		return []callerBoundary{{endUserFailure: fault.InvalidRequest("invalid_end_user", "An end-user identity is required by policy.", nil)}}
	}
	if authority.Policy.EndUserPolicy.Blocks(authority.EndUserDigest) || authority.ProjectEndUserPolicy.Blocks(authority.EndUserDigest) {
		return []callerBoundary{{endUserFailure: &fault.Error{Status: http.StatusForbidden, Type: "permission_error", Code: "end_user_blocked", Message: "This end user is blocked by policy."}}}
	}
	var boundaries []callerBoundary
	for _, b := range [...]struct {
		policy  *keyauthority.EndUserPolicy
		project bool
		name    string
		param   string
	}{
		{authority.ProjectEndUserPolicy, true, "project end-user", "end_user.project"},
		{authority.Policy.EndUserPolicy, false, "key end-user", "end_user.key"},
	} {
		policy := b.policy.Limits(authority.EndUserDigest)
		if !policy.Limited() {
			continue
		}
		owner := ""
		switch {
		case !b.project:
			owner = limits.EndUserKeyID(authority.ID, authority.EndUserDigest)
		case authority.ProjectID != nil:
			owner = limits.EndUserProjectID(*authority.ProjectID, authority.EndUserDigest)
		}
		request := hold.On(admission.Request{
			Lookup: limits.EndUserLookup(owner), LeaseTTL: ttl,
			Rate: admission.RateLimits{RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency, Tokens: estimate},
			Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerEndUser, Basis: limits.Basis(policy.CostBasis)},
				policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
		})
		boundary := newCallerBoundary(request, owner, "This request exceeds the end-user token limit.", func(ex *limits.ExceededError) *fault.Error {
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis), b.name, b.param)
		})
		boundary.missingOwner = b.project && authority.ProjectID == nil
		boundaries = append(boundaries, boundary)
	}
	return boundaries
}
