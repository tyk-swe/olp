package kernel

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Retained) ReserveGeneration(ctx context.Context, x *Run, authority keyauthority.Authority, bodyBytes int, route *routing.Route) *fault.Error {
	x.Input.SizedBody(bodyBytes)
	var e *fault.Error
	admitted := x.AdmissionAuthority(authority)
	x.Accounting.lease, e = s.Admission.ReserveKey(ctx, &admitted, x.keyRequest(x.Input.estimate, time.Duration(route.OverallTimeout)*time.Millisecond, quota.CostReservation{}))
	return e
}

func (s *Retained) GatePinnedGeneration(ctx context.Context, x *Run, p *Pin, operation string, replyBound int64) *fault.Error {
	x.Bindings.pinnedSlot = &p.Slot
	p.Attempt.Price = s.Runtime.RoutingInputs().Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, operation, s.Now())
	p.Attempt.Discount = s.Runtime.RoutingInputs().Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, s.Now())
	deadline, _ := ctx.Deadline()
	gate := s.executor.gateAttempt(ctx, x, p.Attempt, &p.Provider, &p.Slot, quota.GenerationDemand(x.Input.estimate, replyBound, 1), deadline)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	x.Plan.Leg.attempts, x.Plan.Leg.budget = []routing.Attempt{p.Attempt}, 1
	return nil
}

func (s *Retained) ReserveRetrieval(ctx context.Context, x *Run, authority keyauthority.Authority, route *routing.Route) *fault.Error {
	if e := s.ReserveState(ctx, x, authority, time.Duration(route.OverallTimeout)*time.Millisecond); e != nil {
		return e
	}
	x.Input.estimate = quota.ResourceEstimate
	return nil
}

func (s *Retained) GatePinnedRetrieval(ctx context.Context, x *Run, p *Pin) *fault.Error {
	x.Bindings.pinnedSlot = &p.Slot
	deadline, _ := ctx.Deadline()
	gate := s.executor.gateSlot(ctx, &p.Provider, &p.Slot, quota.CombinedDemand(quota.ResourceEstimate), deadline, "", "", 0)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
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
