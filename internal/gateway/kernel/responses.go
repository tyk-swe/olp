package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Inference) responsesStateGate(ctx context.Context, x *Run, authority keyauthority.Authority, parsed *wire.Request) *fault.Error {
	route, found := x.Snapshot().LookupRoute(parsed.Route)
	state, failure := s.Refs.ResponseState(ctx, &authority, parsed, found && route.Strict())
	if failure != nil {
		return failure
	}
	if state.Request != nil {
		x.model.generation.parsed = state.Request
	}
	if !state.Retained {
		return nil
	}
	if state.Contract != nil {
		if _, _, failure := s.retained.AdmitStoredResponse(ctx, x, authority, state.Previous, state.Contract, pinned.RetainedNewWork); failure != nil {
			return failure
		}
		x.Bindings.serving = &state.Contract.Receipt.Serving
		x.Bindings.servingSlot = state.Previous.SlotID
		x.Bindings.servingBinding = state.Contract.Binding
	}
	x.Bindings.providerState = true
	if state.Previous != nil {
		x.Bindings.pin = state.Previous
	}
	return nil
}

func (s *Inference) pinAttempts(ctx context.Context, x *Run) *fault.Error {
	if x.Bindings.pin == nil {
		return nil
	}
	p, historical, e := s.retained.ResolveResource(ctx, x, x.Caller.authority, x.Bindings.pin, x.Identity.family.Operation(), pinned.RetainedNewWork)
	if e != nil {
		return e
	}
	if x.model.generation.continuation != nil && x.model.generation.continuation.ParentState != nil {
		if e := s.authorizeContinuationPin(ctx, x, x.model.generation.continuation.Parent, x.model.generation.continuation.ParentState, p); e != nil {
			return e
		}
	}
	view, slot, err := p.View(x.Identity.release.Snapshot(), historical, x.Caller.keyID, x.Identity.family.Operation(), x.Identity.family.Surface(), x.Input.mode)
	if err != nil {
		return err
	}
	route := view.Route(historical.Slug)
	x.Plan.historicalSnapshot = view
	x.Plan.Leg.Route = &route
	x.Plan.Leg.attempts = []routing.Attempt{p.Attempt}
	x.Plan.Leg.budget = 1
	x.Bindings.pinnedSlot = &slot
	return nil
}
