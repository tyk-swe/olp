package code

import (
	"context"
	"net/http"
	"sync"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/sessions"
)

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
	if err := a.end.dispatch(ctx, a.forwarder.admitter, a.attemptID); err != nil {
		return err
	}
	proto := req.inbound.protocol
	response, err := a.forwarder.runner.FetchRunner(ctx, a.runner.attempt, proto, a.runner.rootID, runnerHeaders(proto), body)
	if response != nil && response.Body != nil {
		closeBody := sync.OnceFunc(func() { _ = response.Body.Close() })
		defer closeBody()
		stop := context.AfterFunc(ctx, closeBody)
		defer stop()
	}
	if err != nil || response == nil || response.Body == nil {
		a.transportFailed(ctx, err)
		return code.Refuse(502, "code_upstream_unavailable")
	}
	safe, failure := a.end.runnerResponse(ctx, a, response)
	if failure != nil {
		return failure
	}
	return a.deliverPaid(w, req, &safe)
}
