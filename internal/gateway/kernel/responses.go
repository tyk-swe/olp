package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Inference) responsesStateGate(ctx context.Context, x *Call, authority keyauthority.Authority, parsed *wire.Request) *fault.Error {
	route, found := x.Snapshot().LookupRoute(parsed.Route)
	state, failure := s.Refs.ResponseState(ctx, &authority, parsed, found && route.Strict())
	if failure != nil || !state.Retained {
		return failure
	}
	if state.Contract != nil {
		if _, _, failure := s.retained.AdmitStoredResponse(ctx, x, authority, state.Previous, state.Contract, pinned.RetainedNewWork); failure != nil {
			return failure
		}
		x.serving = &state.Contract.Receipt.Serving
		x.servingSlot = state.Previous.SlotID
		x.servingBinding = state.Contract.Binding
	}
	x.providerState = true
	if state.Previous != nil {
		x.pin = state.Previous
		x.generation.parsed = state.Request
	}
	return nil
}

func (s *Inference) pinAttempts(ctx context.Context, x *Call) *fault.Error {
	if x.pin == nil {
		return nil
	}
	p, historical, e := s.retained.ResolveResource(ctx, x, x.authority, x.pin, x.request.family.Operation(), pinned.RetainedNewWork)
	if e != nil {
		return e
	}
	if x.generation.continuation != nil && x.generation.continuation.ParentState != nil {
		if e := s.authorizeContinuationPin(ctx, x, x.generation.continuation.Parent, x.generation.continuation.ParentState, p); e != nil {
			return e
		}
	}
	view, slot, err := p.View(x.request.release.Snapshot(), historical, x.keyID, x.request.family.Operation(), x.request.family.Surface(), x.mode)
	if err != nil {
		return err
	}
	route := view.Route(historical.Slug)
	x.historicalSnapshot = view
	x.Route = &route
	x.attempts = []routing.Attempt{p.Attempt}
	x.budget = 1
	x.pinnedSlot = &slot
	return nil
}
