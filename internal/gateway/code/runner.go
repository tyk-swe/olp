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
	protocol := a.endpoint.Protocol
	headers := runnerHeaders(protocol)
	switch {
	case a.endpoint.Target == adapter.TargetGemini && payload.stream:
		headers.Set("Accept", "text/event-stream")
	case a.endpoint.Target == adapter.TargetGemini:
		headers.Set("Accept", "application/json")
	}
	request := runnerRequest{attempt: a.permit.Attempt, rootID: a.permit.Binding.RootID, protocol: protocol, headers: headers, body: payload.body}
	return a.forwarder.fetchRunnerResponse(ctx, &a.end.attemptResult, a, request, func(safe *http.Response) error {
		deliverCodeResponse(ctx, w, req.r, a, safe, req.observation, req.inbound, payload, nil)
		return nil
	})
}

type paidRunner struct {
	attempt   code.Attempt
	rootID    string
	completed bool
}

func newPaidRunner(target code.PaidTarget, permit sessions.PaidPermit) *paidRunner {
	if target.RunnerID == "" {
		return nil
	}
	attempt := permit.Attempt
	attempt.AccountID = target.RunnerID
	return &paidRunner{attempt: attempt, rootID: permit.RootID}
}

func (a *paidAttempt) executeRunner(w http.ResponseWriter, req codeRequest, body []byte) error {
	ctx := req.r.Context()
	if a.forwarder.runner == nil || a.runner.rootID == "" {
		return code.Refuse(503, "code_paid_target_unavailable")
	}
	protocol := req.inbound.protocol
	request := runnerRequest{attempt: a.runner.attempt, rootID: a.runner.rootID, protocol: protocol, headers: runnerHeaders(protocol), body: body}
	return a.forwarder.fetchRunnerResponse(ctx, &a.end, a, request, func(safe *http.Response) error {
		return a.deliverPaid(w, req, safe)
	})
}

type runnerRequest struct {
	attempt  code.Attempt
	rootID   string
	protocol code.Protocol
	headers  http.Header
	body     []byte
}

func (f *Forwarder) fetchRunnerResponse(ctx context.Context, end *attemptResult, observer nativeResponseObserver, req runnerRequest, deliver func(*http.Response) error) error {
	if err := end.dispatch(ctx, f.admitter, req.attempt.ID); err != nil {
		return err
	}
	response, err := f.runner.FetchRunner(ctx, req.attempt, req.protocol, req.rootID, req.headers, req.body)
	if response != nil && response.Body != nil {
		closeBody := sync.OnceFunc(func() { _ = response.Body.Close() })
		defer closeBody()
		stop := context.AfterFunc(ctx, closeBody)
		defer stop()
	}
	if err != nil || response == nil || response.Body == nil {
		observer.transportFailed(ctx, err)
		return code.Refuse(502, "code_upstream_unavailable")
	}
	safe, failure := end.runnerResponse(ctx, observer, response)
	if failure != nil {
		return failure
	}
	return deliver(&safe)
}
