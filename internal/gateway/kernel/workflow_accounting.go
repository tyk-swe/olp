package kernel

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
)

func (e *workflowEngineState) SettleModelAttempt(ctx context.Context, envelope events.Envelope, onFailure func()) *fault.Error {
	if e.SettleWorkflow == nil {
		return e.settlementFailure(onFailure, fmt.Errorf("workflow settlement is unavailable"))
	}
	event, err := events.UsageEvent(envelope)
	if err != nil {
		return e.settlementFailure(onFailure, err)
	}
	if event == nil {
		return e.settlementFailure(onFailure, fmt.Errorf("workflow model attempt lacks accounting identity"))
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), events.PersistTimeout)
	defer cancel()
	snapshots, settleErr := e.SettleWorkflow(settleCtx, event, len(event.Attempts)-1)
	if err := e.Admission.InstallSnapshots(settleCtx, snapshots); err != nil {
		return e.settlementFailure(onFailure, err)
	}
	if settleErr != nil {
		return e.settlementFailure(onFailure, settleErr)
	}
	return nil
}

func (e *workflowEngineState) settlementFailure(onFailure func(), err error) *fault.Error {
	if onFailure != nil {
		onFailure()
	}
	if e.Log != nil {
		e.Log.Warn("workflow model attempt settlement failed", "error", err.Error())
	}
	return fault.ServerError(http.StatusServiceUnavailable, "debit_ledger_unavailable", "The workflow model attempt could not be settled.")
}

func (e *workflowEngineState) AbandonDebit(ctx context.Context, id, claim string, dispatched bool, onFailure func()) *fault.Error {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := func() error {
		if !dispatched {
			return e.Debits.ReleaseUndispatched(releaseCtx, id, claim)
		}
		return e.Debits.MarkNotSent(releaseCtx, id, claim)
	}()
	if err != nil {
		if e.Log != nil {
			e.Log.Warn("workflow debit release failed", "error", err.Error())
		}
		if onFailure != nil {
			onFailure()
		}
		return quota.LimitsUnavailable()
	}
	return nil
}
