package debits

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/tyk-swe/olp/internal/platform/worker"
)

type DispatchRecovery interface {
	RecoverOrphanedDispatches(ctx context.Context, staleBefore time.Time, limit int) (int, error)
	DrainExpiredCallIdentities(ctx context.Context, batchSize int) (int, error)
}

func (s *Store) RunReconciliation(ctx context.Context, syncer *Syncer, tools DispatchRecovery, orphanAge time.Duration, log *slog.Logger) {
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 40*time.Second)
		reconcileErr := s.reconcilePass(pass, syncer, tools, orphanAge)
		cancel()
		expiry, expiryCancel := context.WithTimeout(ctx, 5*time.Second)
		_, expiryErr := tools.DrainExpiredCallIdentities(expiry, 256)
		expiryCancel()
		err := errors.Join(reconcileErr, expiryErr)
		outcome := reconciliationOutcome(log, err)
		checkpoint, stopCheckpoint := context.WithTimeout(ctx, 5*time.Second)
		if checkpointErr := worker.New(worker.TaskExecutionDebits, "").Checkpoint(checkpoint, s.pool, outcome, err == nil); checkpointErr != nil && ctx.Err() == nil {
			log.Warn("execution debit checkpoint failed", "error", checkpointErr)
		}
		stopCheckpoint()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func reconciliationOutcome(log *slog.Logger, err error) worker.Outcome {
	if err != nil {
		log.Warn("execution debit reconciliation failed", "error", err)
		return worker.OutcomeFailure
	}
	return worker.OutcomeSuccess
}

func (s *Store) reconcilePass(ctx context.Context, syncer *Syncer, tools DispatchRecovery, orphanAge time.Duration) error {
	if syncer == nil {
		if _, err := s.RecoverPrepared(ctx, 256); err != nil {
			return err
		}
	} else if err := syncer.ReconcileDebits(ctx); err != nil {
		return err
	}
	_, err := tools.RecoverOrphanedDispatches(ctx, time.Now().Add(-orphanAge), 256)
	return err
}

func (s *Store) RunWorkflowModelRecovery(ctx context.Context, log *slog.Logger) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := s.RecoverOrphanedWorkflowModels(pass, 256)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Warn("workflow model recovery failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
