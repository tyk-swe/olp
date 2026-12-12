package openai

import (
	"encoding/json"
	"net/http"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s surface) recoverContinuation(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.Chat, false)
	if !admitted {
		return
	}
	defer s.kernel.Gate.Release(r.Context())
	if values := r.Header.Values(refs.ContinuationHeader); len(values) != 1 || values[0] != interaction.ContinuationV1 {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("state_carrier", "Recovery requires the tested chat-anthropic-tools-v1 client contract.", nil))
		return
	}
	if !authority.Policy.AllowProviderState {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("policy_conflict", "Encrypted native continuation requires allow_provider_state on this API key.", nil))
		return
	}
	res, state, route, refusal := s.kernel.Refs.RecoverContinuation(r.Context(), &authority, x.Snapshot(), r.PathValue("submission"), r.PathValue("id"))
	if refusal != nil {
		s.kernel.Entry.Refuse(x, w, refusal)
		return
	}
	x.Route = route
	if e := s.kernel.Inference.AuthorizeContinuation(r.Context(), x, res, state); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if res.State != resources.StateReady || state.Interaction == nil {
		s.kernel.Entry.Refuse(x, w, refs.ContinuationError("continuation_outcome_unknown", "This submission reserved provider work but has no committed ready delivery; fresh inference will not run."))
		return
	}
	body, err := json.Marshal(map[string]any{"version": state.Version, "handle": res.ID, "state": "ready", "assistant": state.Interaction.Assistant, "delivery": state.Delivery})
	if err != nil {
		s.kernel.Entry.Refuse(x, w, refs.ContinuationError("continuation_unavailable", "The stored delivery could not be encoded."))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Should-Retry", "false")
	w.WriteHeader(http.StatusOK)
	deliveryErr := s.kernel.Inference.WriteContinuationPayload(w, x, append(body, '\n'))
	s.kernel.Settle.Finish(x, kernel.ContinuationDeliveryOutcome(deliveryErr), http.StatusOK)
}
