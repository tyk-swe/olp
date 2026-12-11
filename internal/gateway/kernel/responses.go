package kernel

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Server) responsesStateGate(ctx context.Context, x *Call, authority keyauthority.Authority, parsed *wire.Request) *fault.Error {
	route, found := x.Snapshot().LookupRoute(parsed.Route)
	state, failure := s.Refs.ResponseState(ctx, &authority, parsed, found && route.Strict())
	if failure != nil || !state.Retained {
		return failure
	}
	if state.Contract != nil {
		if _, _, failure := s.AdmitStoredResponse(ctx, x, authority, state.Previous, state.Contract, RetainedNewWork); failure != nil {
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

func (s *Server) pinAttempts(ctx context.Context, x *Call) *fault.Error {
	if x.pin == nil {
		return nil
	}
	p, historical, e := s.ResolveResource(ctx, x, x.authority, x.pin, x.family.Operation(), RetainedNewWork)
	if e != nil {
		return e
	}
	if x.generation.continuation != nil && x.generation.continuation.ParentState != nil {
		if e := s.authorizeContinuationPin(ctx, x, x.generation.continuation.Parent, x.generation.continuation.ParentState, p); e != nil {
			return e
		}
	}
	if !p.Provider.Supports(p.Model, x.family.Operation(), x.family.Surface(), x.mode) {
		return fault.ServerError(http.StatusConflict, "provider_resource_credential_unavailable",
			"The provider that owns this object can no longer serve this operation.")
	}
	// Preserve the historical provider and compiled route contract. Resolving
	// only a slot/attempt and then reading the current provider changes defaults,
	// endpoint or profile behind a retained response/continuation handle.
	current := x.request.release.Snapshot()
	if retained, slot, same := current.PinnedCurrent(*historical, p.Provider, p.Target, p.Slot, x.keyID, x.family.Surface(), x.mode); same {
		// The installed release was already validated and compiled at
		// publication. Reusing its immutable target template avoids compiling
		// the same strict contract again for every continuation turn.
		x.historicalSnapshot = retained
		route := retained.Route(historical.Slug)
		x.Route = &route
		x.attempts = []routing.Attempt{p.Attempt}
		x.budget = 1
		x.pinnedSlot = &slot
		return nil
	}
	historical.Targets = []routing.Target{p.Target}
	p.Provider.Slots = []routing.Slot{p.Slot}
	retained, err := current.Historical(p.Provider, *historical)
	if err != nil {
		return pinned.PinUnavailable()
	}
	x.historicalSnapshot = retained
	route := retained.Route(historical.Slug)
	x.Route = &route
	x.attempts = []routing.Attempt{p.Attempt}
	x.budget = 1
	x.pinnedSlot = &p.Slot
	return nil
}
