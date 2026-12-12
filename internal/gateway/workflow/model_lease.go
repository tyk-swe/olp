package workflow

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/platform/panics"
)

func (e *Engine) MonitorModelLease(ctx context.Context, debit *Debit) (context.Context, func() *fault.Error) {
	if debit == nil {
		return ctx, func() *fault.Error { return nil }
	}
	callCtx, cancel := context.WithCancel(ctx)
	result := make(chan *fault.Error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer panics.Recover(e.Log, "workflow model lease renewal", func(error) {
			result <- fault.ServerError(http.StatusServiceUnavailable, "workflow_owner_lost", "The workflow step owner could not be verified.")
			cancel()
		})
		select {
		case <-callCtx.Done():
			return
		case <-debit.leaseStarted:
		}
		ticker := time.NewTicker(debits.WorkflowModelLeaseDuration / 3)
		defer ticker.Stop()
		for {
			select {
			case <-callCtx.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(callCtx, time.Second)
				err := e.Ledger.RenewWorkflowModelLease(checkCtx, debit.id, debit.claim)
				stop()
				if err != nil {
					if callCtx.Err() != nil {
						return
					}
					result <- fault.ServerError(http.StatusServiceUnavailable, "workflow_owner_lost", "The workflow step owner could not be verified.")
					cancel()
					return
				}
			}
		}
	}()
	return callCtx, func() *fault.Error {
		cancel()
		<-done
		select {
		case problem := <-result:
			return problem
		default:
		}
		select {
		case <-debit.leaseStarted:
			checkCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer stop()
			if err := e.Ledger.RenewWorkflowModelLease(checkCtx, debit.id, debit.claim); err != nil {
				return fault.ServerError(http.StatusServiceUnavailable, "workflow_owner_lost", "The workflow step owner could not be verified.")
			}
		default:
		}
		return nil
	}
}
