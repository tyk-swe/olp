package quota

import (
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

type callerBoundary struct {
	request                admission.Request
	costOwner              string
	tokenOwner             string
	costBudgeted           bool
	isKey                  bool
	tokenLimitMessage      string
	onExceeded             func(*limits.ExceededError) *fault.Error
	outageKeyID            string
	tokenFirst             bool
	skipOwnerPrecheck      bool
	missingOwner           bool
	missingSequentialOwner bool
	endUserFailure         *fault.Error
}

func newCallerBoundary(request admission.Request, owner, tokenLimitMessage string, onExceeded func(*limits.ExceededError) *fault.Error) callerBoundary {
	boundary := callerBoundary{request: request, costBudgeted: request.Cost != nil, tokenLimitMessage: tokenLimitMessage, onExceeded: onExceeded}
	if request.Cost != nil {
		boundary.costOwner = request.Cost.Owner.ID
	}
	if request.Rate.TokensPerMinute != nil {
		boundary.tokenOwner = owner
	}
	return boundary
}

func (b callerBoundary) validate() *fault.Error {
	if b.endUserFailure != nil {
		return b.endUserFailure
	}
	if b.missingOwner {
		return LimitsUnavailable()
	}
	rate := b.request.Rate
	if rate.TokensPerMinute != nil && rate.Tokens > *rate.TokensPerMinute {
		return fault.InvalidRequest("request_exceeds_token_limit", b.tokenLimitMessage, nil)
	}
	return nil
}

func buildCallerBoundaries(authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, route string) []callerBoundary {
	var boundaries []callerBoundary
	if agent := authority.DelegationAgentLimits; agent != nil {
		principal := keyauthority.Authority{ID: agent.ID, LookupID: agent.LookupID, BudgetIncreases: authority.BudgetIncreases, Policy: keyauthority.KeyPolicy{
			RequestsPerMinute: agent.Limits.RequestsPerMinute, TokensPerMinute: agent.Limits.TokensPerMinute, MaxConcurrency: agent.Limits.MaxConcurrency,
			DailyCostLimit: agent.Limits.DailyCostLimit, WeeklyCostLimit: agent.Limits.WeeklyCostLimit, MonthlyCostLimit: agent.Limits.MonthlyCostLimit, CostBasis: agent.Limits.CostBasis,
		}}
		if keyHasHardLimits(&principal.Policy) {
			boundary := keyBoundary(principal, false, estimate, ttl, hold)
			boundary.outageKeyID = agent.ID
			boundaries = append(boundaries, boundary)
		}
	}
	boundaries = append(boundaries, buildAggregateBoundaries(authority, ttl, hold)...)
	boundaries = append(boundaries, buildEndUserBoundaries(authority, estimate, ttl, hold)...)
	if boundary, ok := routeBoundary(authority, route, estimate, ttl, hold); ok {
		boundary.skipOwnerPrecheck = route == ""
		boundaries = append(boundaries, boundary)
	}
	if request := groupRequest(authority, estimate, ttl); request != nil {
		boundary := newCallerBoundary(hold.On(*request), *authority.BudgetGroup.ID, "This request exceeds the budget group token limit.", func(ex *limits.ExceededError) *fault.Error {
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis), "budget group", "budget_group")
		})
		boundary.tokenFirst = true
		boundaries = append(boundaries, boundary)
	}
	if keyHasHardLimits(&authority.Policy) {
		boundary := keyBoundary(*authority, fault.ReportsRate(surface), estimate, ttl, hold)
		boundary.isKey = true
		boundaries = append(boundaries, boundary)
	}
	return boundaries
}

func keyBoundary(authority keyauthority.Authority, report bool, estimate int64, ttl time.Duration, hold CostReservation) callerBoundary {
	policy := authority.Policy
	request := hold.On(admission.Request{
		Lookup: authority.LimitsLookup(), LeaseTTL: ttl,
		Rate: admission.RateLimits{
			RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency,
			Tokens: estimate, Report: report,
		},
		Cost: authority.KeyCostBoundary().Budget,
	})
	boundary := newCallerBoundary(request, authority.ID, "This request needs more tokens than the API key tokens per minute limit allows.", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
		failure.Rate = ex.Rate
		return failure
	})
	boundary.tokenFirst = true
	return boundary
}

func groupRequest(authority *keyauthority.Authority, estimate int64, ttl time.Duration) *admission.Request {
	group := authority.BudgetGroup
	if group.ID == nil {
		return nil
	}
	owner := limits.Owner{ID: *group.ID, Kind: limits.OwnerGroup, Basis: limits.Basis(group.Limits.CostBasis)}
	request := admission.Request{
		Lookup: limits.BudgetGroupLookup(owner.ID), LeaseTTL: ttl,
		Rate: admission.RateLimits{
			RequestsPerMinute: group.Limits.RequestsPerMinute, TokensPerMinute: group.Limits.TokensPerMinute, MaxConcurrency: group.Limits.MaxConcurrency,
			Tokens: estimate,
		},
		Cost: limits.Budget(owner, group.Limits.DailyCostLimit, group.Limits.WeeklyCostLimit, group.Limits.MonthlyCostLimit, authority.BudgetIncreases[owner.ID]),
	}
	if !request.HasHardLimits() {
		return nil
	}
	return &request
}
