package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Inference) bindGenerationReferences(ctx context.Context, x *Run) *fault.Error {
	bindings, failure := s.Refs.Bind(ctx, refs.GenerationRequest{
		Parsed: x.model.generation.parsed, KeyID: x.Caller.keyID, AllowProviderState: x.Caller.authority.Policy.AllowProviderState,
		Pin: x.Bindings.pin, Serving: x.Bindings.serving,
	}, func(ctx context.Context, resource *resources.Resource, doc *refs.DurableDocument) (refs.GenerationTarget, *fault.Error) {
		p, route, err := s.retained.AdmitDurable(ctx, x, x.Caller.authority, resource, doc, "generation", pinned.RetainedNewWork)
		if err != nil {
			return refs.GenerationTarget{}, err
		}
		target := refs.GenerationTarget{Provider: p.Provider, Model: p.Model}
		if resource.Kind != "context_cache" {
			authority := x.Caller.authority.WithRequestContext(x.Caller.attribution, x.Caller.authority.EndUserDigest)
			target.BudgetError = s.services.UnboundedPinLimits(authority, p, route)
		}
		return target, nil
	})
	if failure != nil || bindings == nil {
		return failure
	}
	x.Bindings.pin = bindings.Pin
	x.Bindings.serving, x.Bindings.servingSlot, x.Bindings.servingBinding = bindings.Serving, bindings.Slot, bindings.Model
	x.Bindings.providerState = x.Bindings.providerState || bindings.Conversation
	x.model.generation.parsed, x.model.generation.resources = bindings.Parsed, bindings
	return nil
}
