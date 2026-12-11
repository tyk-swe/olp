package refs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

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
	var previous string
	if raw := parsed.Field("previous_response_id"); raw != nil {
		_ = json.Unmarshal(raw, &previous)
	}
	var background, store bool
	if raw := parsed.Field("background"); raw != nil {
		_ = json.Unmarshal(raw, &background)
	}
	if raw := parsed.Field("store"); raw != nil {
		_ = json.Unmarshal(raw, &store)
	}
	conversation := parsed.Field("conversation")
	hasConversation := conversation != nil && !bytes.Equal(bytes.TrimSpace(conversation), []byte("null"))
	if strict {
		if parsed.Field("store") == nil || bytes.Equal(bytes.TrimSpace(parsed.Field("store")), []byte("null")) {
			// Native Responses omission requests provider retention. Strict admission
			// cannot silently inject store:false to avoid the caller's state policy.
			store = true
		}
		if background && !store {
			param := "store"
			return ResponseState{}, fault.InvalidRequest("state_carrier", "Background generation requires retained provider state.", &param)
		}
		if !authority.Policy.AllowProviderState && (store || previous != "" || hasConversation) {
			param := "store"
			if previous != "" {
				param = "previous_response_id"
			}
			return ResponseState{}, fault.InvalidRequest("policy_conflict", "The native invocation retains provider state but this API key does not permit it.", &param)
		}
	}
	if previous == "" && !background && !store && !hasConversation {
		return ResponseState{}, nil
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
		param := "store"
		return ResponseState{}, fault.InvalidRequest("unsupported_parameter", "Storing responses at the provider requires the allow_provider_state policy.", &param)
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
	if res.RouteSlug != parsed.Route {
		param := "previous_response_id"
		return ResponseState{}, fault.InvalidRequest("invalid_previous_response_id", "previous_response_id must reference a response created under this model.", &param)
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
