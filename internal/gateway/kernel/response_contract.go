package kernel

import (
	"context"
	"encoding/json"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func responseResourceKind(x *Run) string {
	if x.Plan.Strict() {
		return resources.KindStrictResponse
	}
	return resources.KindResponse
}

func (x *Run) responseIdentity(fact *events.AttemptFact) resources.NativeIdentity {
	var credential *string
	if fact.CredentialID != "" {
		credential = &fact.CredentialID
	}
	return resources.NativeIdentity{Kind: responseResourceKind(x), APIKeyID: x.Caller.keyID,
		RouteSlug: x.Plan.Leg.Route.Slug, ProviderID: fact.ProviderID, ProviderRevisionID: fact.ProviderRevisionID,
		RouteRevisionID: x.Plan.Leg.Route.RevisionID, TargetID: fact.TargetID, SlotID: fact.SlotID,
		CredentialID: credential}
}

func (s *Settlement) responseBinding(x *Run, fact *events.AttemptFact) *refs.Response {
	if !x.Bindings.providerState {
		return nil
	}
	spec := refs.ResponseSpec{
		Identity: x.responseIdentity(fact), Model: fact.UpstreamModel, Previous: refs.PreviousResponse(x.Bindings.pin),
	}
	if x.Plan.Strict() {
		spec.Receipt = x.preparation().factEvidence(fact).receipt
	}
	if refs.BackgroundRequested(x.model.generation.parsed) {
		spec.Pending = func(current *events.AttemptFact) (*events.Deferred, json.RawMessage, error) {
			return s.pendingGeneration(x, current)
		}
	}
	return s.Refs.Response(x.model.generation.parsed, spec)
}

func (x *Accounting) bindResponseUsage(response *refs.Response, fact *events.AttemptFact) {
	if deferred := response.Deferred(); deferred != nil {
		x.deferred = deferred
		fact.GenerationUsageDeferred = true
	}
}

func (s *Settlement) mapStoredResponse(ctx context.Context, x *Run, body []byte) ([]byte, *fault.Error) {
	fact := x.Accounting.LastAttemptFact()
	if fact == nil {
		return body, nil
	}
	response := s.responseBinding(x, fact)
	mapped, failure := response.Store(ctx, body, fact)
	x.Accounting.bindResponseUsage(response, fact)
	if fact.GenerationUsageDeferred {
		fact.RecordEvidence(false)
	}
	return mapped, failure
}
