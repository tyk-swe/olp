package refs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
)

type ResponseState struct {
	Retained bool
	Previous *resources.Resource
	Contract *StoredResponseContract
	Request  *wire.Request
}

func (s *Service) ResponseState(ctx context.Context, authority *keyauthority.Authority, parsed *wire.Request, strict bool) (ResponseState, *fault.Error) {
	root := parsed.OIF().Document().Root()
	previous, _ := wire.FieldString(root, "previous_response_id")
	background := wire.Field(root, "background").Raw() == "true"
	hasConversation := wire.Present(wire.Field(root, "conversation"))
	field := wire.Field(root, "store")
	omitted := !wire.Present(field)
	store := field.Raw() == "true" || omitted && strict && authority.Policy.AllowProviderState
	if store && !authority.Policy.AllowProviderState {
		return ResponseState{}, fault.InvalidRequest("policy_conflict", "This API key does not permit storing responses.", new("store"))
	}
	if strict && background && !store {
		return ResponseState{}, fault.InvalidRequest("state_carrier", "Background generation requires retained provider state.", new("store"))
	}
	if previous == "" && !background && !store && !hasConversation {
		if !omitted || authority.Policy.AllowProviderState {
			return ResponseState{}, nil
		}
		doc, err := oif.Apply(parsed.OIF().Document(), []oif.Change{{Pointer: "/store", Value: "false", Origin: oif.ExplicitTransform, Reason: "stateless Responses default"}})
		if err != nil {
			return ResponseState{}, fault.Request(err)
		}
		next, err := wire.NewRequest(parsed.Family, parsed.Route, parsed.Stream, doc)
		if err != nil {
			return ResponseState{}, fault.Request(err)
		}
		return ResponseState{Request: next}, nil
	}
	if !authority.Policy.AllowProviderState {
		if previous != "" {
			param := "previous_response_id"
			return ResponseState{}, fault.InvalidRequest("unsupported_stateful_reference", "The gateway does not hold prior responses; previous_response_id is not supported.", &param)
		}
		if background {
			param := "background"
			return ResponseState{}, fault.InvalidRequest("unsupported_parameter", "Background responses require stateful polling, which the gateway does not provide.", &param)
		}
		return ResponseState{}, fault.InvalidRequest("unsupported_stateful_reference", "Conversations require the allow_provider_state policy.", new("conversation"))
	}
	if s.store == nil {
		return ResponseState{}, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is not configured on this installation.")
	}
	if strict && !s.contracts.Encrypted() {
		return ResponseState{}, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Strict retained Responses requires encrypted resource authority.")
	}
	if previous == "" {
		return ResponseState{Retained: true, Request: parsed}, nil
	}
	res, contract, err := s.ReadResponseResource(ctx, authority.ID, previous)
	if errors.Is(err, resources.ErrNotFound) {
		param := "previous_response_id"
		return ResponseState{}, fault.InvalidRequest("invalid_previous_response_id", "previous_response_id must name a stored response owned by this key.", &param)
	}
	if err != nil {
		return ResponseState{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored response could not be read.")
	}
	// Wildcard resources need the historical target to recover the public
	// name. Bind checks it after resolving the pin, before provider dispatch.
	if res.RouteSlug != parsed.Route && !ids.IsWildcardRouteSlug(res.RouteSlug) {
		return ResponseState{}, previousModelMismatch()
	}
	encoded, err := json.Marshal(res.UpstreamID)
	if err != nil {
		return ResponseState{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored response could not be read.")
	}
	next, err := parsed.WithField("previous_response_id", encoded)
	if err != nil {
		return ResponseState{}, fault.Request(err)
	}
	return ResponseState{Retained: true, Previous: res, Contract: contract, Request: next}, nil
}

func previousModelMismatch() *fault.Error {
	return fault.InvalidRequest("invalid_previous_response_id", "previous_response_id must reference a response created under this model.", new("previous_response_id"))
}
