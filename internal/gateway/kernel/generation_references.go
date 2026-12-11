package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Server) bindGenerationReferences(ctx context.Context, x *Call) *fault.Error {
	bindings, failure := s.Refs.Bind(ctx, refs.GenerationRequest{
		Parsed: x.generation.parsed, KeyID: x.keyID, AllowProviderState: x.authority.Policy.AllowProviderState,
		Pin: x.pin, Serving: x.serving,
		Authorize: func(ctx context.Context, resource *resources.Resource, doc *refs.DurableDocument) (refs.GenerationTarget, *fault.Error) {
			p, route, err := s.AdmitDurable(ctx, x, x.authority, resource, doc, "generation", pinned.RetainedNewWork)
			if err != nil {
				return refs.GenerationTarget{}, err
			}
			target := refs.GenerationTarget{Provider: p.Provider, Model: p.Model}
			if resource.Kind != "context_cache" {
				authority := x.authority.WithRequestContext(x.attribution, x.authority.EndUserDigest)
				target.BudgetError = s.UnboundedPinLimits(authority, p, route)
			}
			return target, nil
		},
	})
	if failure != nil || bindings == nil {
		return failure
	}
	x.pin = bindings.Pin
	x.serving, x.servingSlot, x.servingBinding = bindings.Serving, bindings.Slot, bindings.Model
	x.providerState = x.providerState || bindings.Conversation
	x.generation.parsed, x.generation.resources = bindings.Parsed, bindings
	return nil
}
