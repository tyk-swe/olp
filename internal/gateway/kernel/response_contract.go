package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func responseResourceKind(x *Call) string {
	if x.Strict() {
		return resources.KindStrictResponse
	}
	return resources.KindResponse
}

func responseNativeIdentity(x *Call, fact *events.AttemptFact, upstream string) resources.NativeIdentity {
	var credential *string
	if fact.CredentialID != "" {
		credential = &fact.CredentialID
	}
	return resources.NativeIdentity{Kind: responseResourceKind(x), APIKeyID: x.keyID,
		RouteSlug: x.Route.Slug, ProviderID: fact.ProviderID, ProviderRevisionID: fact.ProviderRevisionID,
		RouteRevisionID: x.Route.RevisionID, TargetID: fact.TargetID, SlotID: fact.SlotID,
		CredentialID: credential, UpstreamID: upstream}
}
func (s *Server) putStrictResponse(ctx context.Context, x *Call, fact *events.AttemptFact, upstream, state string, metadata []byte, providerExpiry *time.Time) (*resources.Resource, error) {
	provider, ok := x.Snapshot().FindProvider(fact.ProviderID)
	if !ok {
		return nil, resources.ErrContract
	}
	prepared, err := x.generationRequest(&provider, fact.TargetID, fact.UpstreamModel)
	if err != nil || prepared.plan == nil || prepared.plan.Obligations().Continuation != "native_response_resource" {
		return nil, resources.ErrContract
	}
	existing, err := s.deps.Resources.GetByUpstream(ctx, responseNativeIdentity(x, fact, upstream))
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, resources.ErrNotFound) {
		return nil, err
	}
	expires := s.Now().Add(resources.ContinuationLifetime - time.Second)
	if providerExpiry != nil && providerExpiry.Before(expires) {
		expires = *providerExpiry
	}
	version := refs.ResponseContractVersion
	var credential *string
	if fact.CredentialID != "" {
		credential = &fact.CredentialID
	}
	// Retrieval projects only the response and prior-response identities. Keep
	// that binding, not the caller's input or native end-user identifiers.
	previousID := ""
	if previous, present := x.generation.parsed.OIF().Document().Lookup("/previous_response_id"); present && previous.Kind() != oif.Null {
		var valid bool
		previousID, valid = previous.Text()
		if !valid || previousID == "" {
			return nil, resources.ErrContract
		}
	}
	payload, err := json.Marshal(refs.StoredResponseContract{Version: version, Receipt: prepared.plan.Receipt(), Binding: fact.UpstreamModel, PreviousUpstreamID: previousID})
	if err != nil {
		return nil, err
	}
	// Keep only the non-secret serving index and the content-free deferred
	// accounting template. Provider identity bindings remain encrypted.
	var billing map[string]json.RawMessage
	if json.Unmarshal(metadata, &billing) != nil {
		return nil, resources.ErrContract
	}
	metadata, _ = json.Marshal(billing)
	r := &resources.Resource{Kind: resources.KindStrictResponse, APIKeyID: x.keyID, RouteSlug: x.Route.Slug, ProviderID: fact.ProviderID, ProviderRevisionID: fact.ProviderRevisionID, RouteRevisionID: x.Route.RevisionID, TargetID: fact.TargetID, SlotID: fact.SlotID, CredentialID: credential, UpstreamID: upstream, State: state, Metadata: metadata, ExpiresAt: &expires, ContractVersion: &version}
	if previous := x.previousResponse(); previous != nil {
		r.ParentID = &previous.UUID
	}
	return s.deps.Contracts.PutContract(ctx, r, payload)
}
