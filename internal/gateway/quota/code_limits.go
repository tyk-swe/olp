package quota

import (
	"context"
	"errors"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
)

// ReserveCodeRate uses the shared request/token-rate/concurrency counters.
// Estimates here never become proven hard token bounds or subscription spend.
func (a *Admission) ReserveCodeRate(ctx context.Context, authority keyauthority.Authority, estimate int64, ttl time.Duration, route string) (*admission.Lease, *fault.Error) {
	rates := WithoutCostBudgets(authority)
	// Code forwarding preserves upstream allowance headers rather than adding
	// the synthetic API-key allowance of the inference surfaces.
	return a.ReserveKey(ctx, &rates, KeyRequest{Surface: "code", Route: route, Tokens: estimate, TTL: ttl})
}

// WithoutCostBudgets preserves rate, token, concurrency and identity controls.
func WithoutCostBudgets(authority keyauthority.Authority) keyauthority.Authority {
	return FilterAuthorityLimits(authority, LimitFilter{Requests: true, Concurrency: true, Tokens: true})
}

func (a *Admission) ReserveCodeProvider(ctx context.Context, providerID string, configuration routing.Configuration, demand TokenDemand, ttl time.Duration) (*admission.Lease, *fault.Error) {
	request := connectionRequest(&routing.Provider{ID: providerID, Limits: configuration.Options.Limits}, demand, ttl, "")
	if !request.HasHardLimits() {
		return nil, nil
	}
	if !a.Ready() {
		return nil, LimitsUnavailable()
	}
	ctx, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	lease, err := a.limiter.Reserve(ctx, request)
	if err == nil {
		return lease, nil
	}
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		return nil, RateLimited(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate)
	}
	return nil, LimitsUnavailable()
}
