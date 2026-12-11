package workflow

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
)

func (e *Engine) SettleModelAttempt(ctx context.Context, envelope events.Envelope, debit *Debit) *fault.Error {
	if envelope.RuntimeGenerationID == "" {
		return e.settlementFailure(ctx, debit, fmt.Errorf("workflow release is unavailable"))
	}
	if e.Ledger == nil || e.Ledger.SettleWorkflow == nil {
		return e.settlementFailure(ctx, debit, fmt.Errorf("workflow settlement is unavailable"))
	}
	event, err := events.UsageEvent(envelope)
	if err != nil {
		return e.settlementFailure(ctx, debit, err)
	}
	if event == nil {
		return e.settlementFailure(ctx, debit, fmt.Errorf("workflow model attempt lacks accounting identity"))
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), events.PersistTimeout)
	defer cancel()
	snapshots, settleErr := e.Ledger.SettleWorkflow(settleCtx, event, len(event.Attempts)-1)
	if err := e.Admission.InstallSnapshots(settleCtx, snapshots); err != nil {
		return e.settlementFailure(ctx, debit, err)
	}
	if settleErr != nil {
		return e.settlementFailure(ctx, debit, settleErr)
	}
	return nil
}

func (e *Engine) settlementFailure(ctx context.Context, debit *Debit, err error) *fault.Error {
	e.MarkUnknown(ctx, debit)
	if e.Log != nil {
		e.Log.Warn("workflow model attempt settlement failed", "error", err.Error())
	}
	return fault.ServerError(http.StatusServiceUnavailable, "debit_ledger_unavailable", "The workflow model attempt could not be settled.")
}

func (e *Engine) AbandonDebit(ctx context.Context, debit *Debit) *fault.Error {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := func() error {
		if !debit.dispatched {
			return e.Ledger.ReleaseUndispatched(releaseCtx, debit.id, debit.claim)
		}
		return e.Ledger.MarkNotSent(releaseCtx, debit.id, debit.claim)
	}()
	if err != nil {
		if e.Log != nil {
			e.Log.Warn("workflow debit release failed", "error", err.Error())
		}
		e.MarkUnknown(ctx, debit)
		return quota.LimitsUnavailable()
	}
	return nil
}
