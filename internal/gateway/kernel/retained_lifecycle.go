package kernel

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Retained) GateRetainedSlot(ctx context.Context, x *Run, p *Pin, route *routing.Route) *fault.Error {
	if p.Hold != nil {
		return nil
	}
	// Bound work crosses the same spend-cap boundary as a fresh attempt:
	// gateSlot alone would reserve token quota but never the route,
	// provider, or credential-slot spend caps pinned on the attempt.
	// Spend caps are evaluated against the attempt's route, which some
	// collection handlers carry only as this argument.
	if x.Plan.Leg.Route == nil {
		x.Plan.Leg.Route = route
	}
	provider, slot := p.Supply(x.Bindings.freeRetainedControl())
	gate := s.executor.gateAttempt(ctx, x, p.Attempt, provider, slot, quota.CombinedDemand(max(quota.ResourceEstimate, x.Input.estimate)), s.Now().Add(time.Duration(route.OverallTimeout)*time.Millisecond))
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

func (s *Retained) RetainedControlPolicy(x *Run, p *Pin, route *routing.Route) *fault.Error {
	pricing := s.retainedPricing(x)
	return p.ControlPolicy(pricing, x.AttemptCardRevisionForRoute(p.Provider.ID, route, x.Identity.startedAt))
}
