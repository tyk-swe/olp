package kernel

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Server) ReserveGeneration(ctx context.Context, x *Call, authority keyauthority.Authority, bodyBytes int, route *routing.Route) *fault.Error {
	x.SizedBody(bodyBytes)
	var e *fault.Error
	x.lease, e = s.deps.Admission.ReserveKey(ctx, x.AdmissionAuthority(authority), x.clientSurface(), x.estimate, time.Duration(route.OverallTimeout)*time.Millisecond, x.limitRoute())
	return e
}

func (s *Server) GatePinnedGeneration(ctx context.Context, x *Call, p *Pin, operation string, replyBound int64) *fault.Error {
	x.pinnedSlot = &p.Slot
	p.attempt.Price = s.deps.Runtime.RoutingInputs().Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, operation, s.Now())
	p.attempt.Discount = s.deps.Runtime.RoutingInputs().Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, s.Now())
	deadline, _ := ctx.Deadline()
	gate := s.gateAttempt(ctx, x, p.attempt, &p.Provider, &p.Slot, quota.GenerationDemand(x.estimate, replyBound, 1), deadline)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	x.attempts, x.budget = []routing.Attempt{p.attempt}, 1
	return nil
}

func (s *Server) ReleaseLease(ctx context.Context, x *Call) {
	quota.SettleKey(ctx, x.lease, false, nil, s.Log)
}

func (s *Server) SettlePinnedRequest(ctx context.Context, x *Call, p *Pin) {
	actual := x.settledTokens()
	s.SettlePinnedHold(ctx, p.Hold)
	s.recordCost(x)
	quota.SettleKey(ctx, x.lease, x.dispatched, actual, s.Log)
}

func (s *Server) ReserveRetrieval(ctx context.Context, x *Call, authority keyauthority.Authority, route *routing.Route) *fault.Error {
	if e := s.ReserveState(ctx, x, authority, time.Duration(route.OverallTimeout)*time.Millisecond); e != nil {
		return e
	}
	x.estimate = quota.ResourceEstimate
	return nil
}

func (s *Server) GatePinnedRetrieval(ctx context.Context, x *Call, p *Pin) *fault.Error {
	x.pinnedSlot = &p.Slot
	deadline, _ := ctx.Deadline()
	gate := s.gateSlot(ctx, &p.Provider, &p.Slot, quota.CombinedDemand(quota.ResourceEstimate), deadline, "", "", 0)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

func (s *Server) SettleRetrieval(ctx context.Context, x *Call, p *Pin) {
	if p != nil {
		s.SettlePinnedHold(ctx, p.Hold)
	}
	quota.SettleKey(ctx, x.lease, x.dispatched, x.settledTokens(), s.Log)
}

func ClassFailure(class string) *fault.Error {
	return (&AttemptFailure{class: class}).Fault()
}

func (e *PinnedExchange) AcceptUnfinished() {
	fact := e.Fact()
	fact.Class = ClassSuccess
	fact.ObserveUsage(fact.Usage, false)
	e.end()
}
