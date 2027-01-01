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
	softCost               bool
	throttleCost           bool
	throttlePercent        int
	throttleRPM            *int64
	throttleTPM            *int64
	isKey                  bool
	tokenLimitMessage      string
	onExceeded             func(*limits.ExceededError) *fault.Error
	onThrottledExceeded    func(*limits.ExceededError) *fault.Error
	outageKeyID            string
	tokenFirst             bool
	missingOwner           bool
	missingSequentialOwner bool
	endUserFailure         *fault.Error
}

func (b callerBoundary) throttledExceeded(ex *limits.ExceededError) *fault.Error {
	if b.onThrottledExceeded != nil {
		return b.onThrottledExceeded(ex)
	}
	return b.onExceeded(ex)
}

func (b *callerBoundary) setEnforcement(p keyauthority.AdmissionLimits) {
	b.softCost = p.IsSoft()
	b.throttleCost = p.IsThrottle()
	if p.ThrottlePercent != nil {
		b.throttlePercent = *p.ThrottlePercent
	}
	b.throttleRPM = p.ThrottleRequestsPerMinute
	b.throttleTPM = p.ThrottleTokensPerMinute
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

func (req KeyRequest) callerBoundaries(applicable *keyauthority.ApplicableLimits) []callerBoundary {
	var boundaries []callerBoundary
	if applicable.Policy(keyauthority.Agent).Limited() {
		boundaries = append(boundaries, req.keyBoundary(applicable, keyauthority.Agent, false))
	}
	boundaries = append(boundaries, buildAggregateBoundaries(applicable, req.TTL, req.Cost, req.Tokens)...)
	boundaries = append(boundaries, req.endUserBoundaries(applicable)...)
	if boundary, ok := req.routeBoundary(applicable); ok {
		boundaries = append(boundaries, boundary)
	}
	if applicable.Policy(keyauthority.Group).Limited() {
		request, owner := req.reservation(applicable, keyauthority.Group, false)
		boundary := newCallerBoundary(request, owner, "This request exceeds the budget group token limit.", func(ex *limits.ExceededError) *fault.Error {
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry), "budget group", "budget_group")
		})
		boundary.setEnforcement(applicable.Policy(keyauthority.Group))
		boundary.tokenFirst = true
		boundaries = append(boundaries, boundary)
	}
	if applicable.Policy(keyauthority.Key).Limited() {
		boundary := req.keyBoundary(applicable, keyauthority.Key, fault.ReportsRate(req.Surface))
		boundary.isKey = true
		boundaries = append(boundaries, boundary)
	}
	return boundaries
}

func (req KeyRequest) reservation(l *keyauthority.ApplicableLimits, scope keyauthority.Scope, report bool) (admission.Request, string) {
	p := l.Policy(scope)
	b := l.Boundary(scope)
	return req.Cost.On(admission.Request{Lookup: b.Lookup, LeaseTTL: req.TTL, Cost: b.Budget, Rate: admission.RateLimits{
		RequestsPerMinute: p.RequestsPerMinute, TokensPerMinute: p.TokensPerMinute, MaxConcurrency: p.MaxConcurrency, Tokens: req.Tokens, Report: report,
	}}), b.Owner.ID
}

func (req KeyRequest) keyBoundary(l *keyauthority.ApplicableLimits, scope keyauthority.Scope, report bool) callerBoundary {
	request, owner := req.reservation(l, scope, report)
	boundary := newCallerBoundary(request, owner, "This request needs more tokens than the API key tokens per minute limit allows.", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry)
		failure.Rate = ex.Rate
		return failure
	})
	boundary.setEnforcement(l.Policy(scope))
	boundary.outageKeyID = owner
	boundary.tokenFirst = true
	return boundary
}
