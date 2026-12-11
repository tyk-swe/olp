package kernel

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func (s *Server) GateRetainedSlot(ctx context.Context, x *Call, p *Pin, route *routing.Route) *fault.Error {
	if p.Hold != nil {
		return nil
	}
	// Bound work crosses the same spend-cap boundary as a fresh attempt:
	// gateSlot alone would reserve token quota but never the route,
	// provider, or credential-slot spend caps pinned on the attempt.
	// Spend caps are evaluated against the attempt's route, which some
	// collection handlers carry only as this argument.
	if x.Route == nil {
		x.Route = route
	}
	provider, slot := &p.Provider, &p.Slot
	if x.freeRetainedControl() {
		copyProvider := p.Provider
		copyProvider.SharedTokenQuotas = nil
		copySlot := p.Slot
		copySlot.TokensPerMinute = nil
		copySlot.InputTokensPerMinute = nil
		copySlot.OutputTokensPerMinute = nil
		if p.Provider.Limits != nil {
			copyLimits := *p.Provider.Limits
			copyLimits.TokensPerMinute = nil
			copyLimits.InputTokensPerMinute = nil
			copyLimits.OutputTokensPerMinute = nil
			copyProvider.Limits = &copyLimits
		}
		provider, slot = &copyProvider, &copySlot
	}
	gate := s.gateAttempt(ctx, x, p.attempt, provider, slot, quota.CombinedDemand(max(quota.ResourceEstimate, x.estimate)), s.Now().Add(time.Duration(route.OverallTimeout)*time.Millisecond))
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

// Retained controls require durable credential identity and known, unpriced
// execution because this contract has no model usage observations.
func (s *Server) RetainedControlPolicy(x *Call, p *Pin, route *routing.Route) *fault.Error {
	if p.Provider.CredentialSource == "caller" {
		return PolicyUnavailable("unsupported_provider_credentials", "Agent resources require managed provider credentials.")
	}
	if x.routingInputs == nil && s.deps.Runtime != nil {
		x.routingInputs = s.deps.Runtime.RoutingInputs()
	}
	if x.routingInputs == nil || x.request.startedAt.Sub(x.routingInputs.RefreshedAt()) > signals.PerformanceMaxAge {
		return fault.ServerError(http.StatusServiceUnavailable, "pricing_unavailable", "Current resource pricing is unavailable; retry shortly.")
	}
	if p.attempt.Price == nil {
		p.attempt.Price = x.routingInputs.Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, x.OperationName(), x.request.startedAt)
	}
	if p.attempt.Price != nil || x.AttemptCardRevisionForRoute(p.Provider.ID, route, x.request.startedAt) != nil {
		return PolicyUnavailable("unsupported_pricing", "Agent resource control does not support priced execution. Use an unpriced resource route.")
	}
	return nil
}

func SameCredential(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
