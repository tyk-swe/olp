package quota

import (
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

func (req KeyRequest) callerBoundaries(authority *keyauthority.Authority) []callerBoundary {
	var boundaries []callerBoundary
	if agent := authority.DelegationAgentLimits; agent != nil {
		principal := keyauthority.Authority{ID: agent.ID, LookupID: agent.LookupID, BudgetIncreases: authority.BudgetIncreases, Policy: keyauthority.KeyPolicy{
			RequestsPerMinute: agent.Limits.RequestsPerMinute, TokensPerMinute: agent.Limits.TokensPerMinute, MaxConcurrency: agent.Limits.MaxConcurrency,
			DailyCostLimit: agent.Limits.DailyCostLimit, WeeklyCostLimit: agent.Limits.WeeklyCostLimit, MonthlyCostLimit: agent.Limits.MonthlyCostLimit, CostBasis: agent.Limits.CostBasis,
		}}
		if keyHasHardLimits(&principal.Policy) {
			boundary := req.keyBoundary(principal, false)
			boundary.outageKeyID = agent.ID
			boundaries = append(boundaries, boundary)
		}
	}
	boundaries = append(boundaries, buildAggregateBoundaries(authority, req.TTL, req.Cost)...)
	boundaries = append(boundaries, req.endUserBoundaries(authority)...)
	if boundary, ok := req.routeBoundary(authority); ok {
		boundary.skipOwnerPrecheck = req.Route == ""
		boundaries = append(boundaries, boundary)
	}
	if request := req.groupRequest(authority); request != nil {
		boundary := newCallerBoundary(req.Cost.On(*request), *authority.BudgetGroup.ID, "This request exceeds the budget group token limit.", func(ex *limits.ExceededError) *fault.Error {
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis), "budget group", "budget_group")
		})
		boundary.tokenFirst = true
		boundaries = append(boundaries, boundary)
	}
	if keyHasHardLimits(&authority.Policy) {
		boundary := req.keyBoundary(*authority, fault.ReportsRate(req.Surface))
		boundary.isKey = true
		boundaries = append(boundaries, boundary)
	}
	return boundaries
}

func (req KeyRequest) keyBoundary(authority keyauthority.Authority, report bool) callerBoundary {
	policy := authority.Policy
	request := req.Cost.On(admission.Request{
		Lookup: authority.LimitsLookup(), LeaseTTL: req.TTL,
		Rate: admission.RateLimits{
			RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency,
			Tokens: req.Tokens, Report: report,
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

func (req KeyRequest) groupRequest(authority *keyauthority.Authority) *admission.Request {
	group := authority.BudgetGroup
	if group.ID == nil {
		return nil
	}
	owner := limits.Owner{ID: *group.ID, Kind: limits.OwnerGroup, Basis: limits.Basis(group.Limits.CostBasis)}
	request := admission.Request{
		Lookup: limits.BudgetGroupLookup(owner.ID), LeaseTTL: req.TTL,
		Rate: admission.RateLimits{
			RequestsPerMinute: group.Limits.RequestsPerMinute, TokensPerMinute: group.Limits.TokensPerMinute, MaxConcurrency: group.Limits.MaxConcurrency,
			Tokens: req.Tokens,
		},
		Cost: limits.Budget(owner, group.Limits.DailyCostLimit, group.Limits.WeeklyCostLimit, group.Limits.MonthlyCostLimit, authority.BudgetIncreases[owner.ID]),
	}
	if !request.HasHardLimits() {
		return nil
	}
	return &request
}
