package code

import (
	"context"
	"net/http"
	"sync"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/sessions"
)

func (f *Forwarder) authorizeRunner(req codeRequest, permit sessions.Permit, target codeTarget) error {
	account, attempt := permit.Account, permit.Attempt
	if account.ID == "" || account.ID != account.ProviderID || account.Principal == "" || account.CredentialID != "" ||
		attempt.ID == "" || attempt.AccountID != account.ID || attempt.RouteRevisionID != req.route.RevisionID ||
		attempt.Model != permit.Pin.TargetModel || attempt.BindingID == "" || attempt.BindingID != permit.Binding.ID || permit.Binding.RootID == "" {
		return code.Refuse(503, "code_binding_invalid")
	}
	if f.runner == nil || f.runner.AuthorizeRunner(req.r.Context(), account, target.dispatchDescriptor(), req.route.RevisionID) != nil {
		return code.Refuse(503, "code_account_unavailable")
	}
	return nil
}

func runnerHeaders(protocol code.Protocol) http.Header {
	headers := http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}}
	if protocol == code.ProtocolMessages {
		headers.Set("Anthropic-Version", anthropicMessagesVersion)
	}
	return headers
}

func (a *codeAttempt) forwardRunner(w http.ResponseWriter, req codeRequest, payload codePayload) error {
	ctx := req.r.Context()
	if err := a.dispatch(ctx); err != nil {
		return err
	}
	protocol := a.endpoint.Protocol
	headers := runnerHeaders(protocol)
	switch {
	case a.endpoint.Target == adapter.TargetGemini && payload.stream:
		headers.Set("Accept", "text/event-stream")
	case a.endpoint.Target == adapter.TargetGemini:
		headers.Set("Accept", "application/json")
	}
	response, err := a.forwarder.runner.FetchRunner(ctx, a.permit.Attempt, protocol, a.permit.Binding.RootID, headers, payload.body)
	if err != nil || response == nil || response.Body == nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		a.transportFailed(ctx, err)
		return code.Refuse(502, "code_upstream_unavailable")
	}
	closeBody := sync.OnceFunc(func() { _ = response.Body.Close() })
	defer closeBody()
	stop := context.AfterFunc(ctx, closeBody)
	defer stop()
	safe, failure := a.end.runnerResponse(ctx, a, response)
	if failure != nil {
		return failure
	}
	deliverCodeResponse(ctx, w, req.r, a, &safe, req.observation, req.inbound, payload, nil)
	return nil
}
