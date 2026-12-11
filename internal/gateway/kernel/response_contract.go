package kernel

import (
	"context"
	"encoding/json"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func responseResourceKind(x *Call) string {
	if x.Strict() {
		return resources.KindStrictResponse
	}
	return resources.KindResponse
}

func (x *Call) responseIdentity(fact *events.AttemptFact) resources.NativeIdentity {
	var credential *string
	if fact.CredentialID != "" {
		credential = &fact.CredentialID
	}
	return resources.NativeIdentity{Kind: responseResourceKind(x), APIKeyID: x.keyID,
		RouteSlug: x.Route.Slug, ProviderID: fact.ProviderID, ProviderRevisionID: fact.ProviderRevisionID,
		RouteRevisionID: x.Route.RevisionID, TargetID: fact.TargetID, SlotID: fact.SlotID,
		CredentialID: credential}
}

func (s *Server) responseBinding(x *Call, fact *events.AttemptFact) *refs.Response {
	if !x.providerState {
		return nil
	}
	spec := refs.ResponseSpec{
		Identity: x.responseIdentity(fact), Model: fact.UpstreamModel, Previous: refs.PreviousResponse(x.pin),
	}
	if x.Strict() {
		spec.Receipt = x.preparation().factEvidence(fact).receipt
	}
	if refs.BackgroundRequested(x.generation.parsed) {
		spec.Pending = func(current *events.AttemptFact) (*events.Deferred, json.RawMessage, error) {
			return s.pendingGeneration(x, current)
		}
	}
	return s.Refs.Response(x.generation.parsed, spec)
}

func (x *Call) bindResponseUsage(response *refs.Response, fact *events.AttemptFact) {
	if deferred := response.Deferred(); deferred != nil {
		x.generation.generationHTTP = deferred
		fact.GenerationUsageDeferred = true
	}
}

func (s *Server) mapStoredResponse(ctx context.Context, x *Call, body []byte) ([]byte, *fault.Error) {
	fact := x.LastAttemptFact()
	if fact == nil {
		return body, nil
	}
	response := s.responseBinding(x, fact)
	mapped, failure := response.Store(ctx, body, fact)
	x.bindResponseUsage(response, fact)
	if fact.GenerationUsageDeferred {
		fact.RecordEvidence(false)
	}
	return mapped, failure
}
