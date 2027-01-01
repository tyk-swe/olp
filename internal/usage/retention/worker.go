package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/platform/worker"
)

type MaintenanceTasks struct {
	ExpireResources      func(context.Context, time.Time) (int64, error)
	ExpireKeyOverlaps    func(context.Context, *pgxpool.Pool) error
	ExpireInstallStatus  func(context.Context, *pgxpool.Pool) error
	ExpireRequestExports func(context.Context, time.Time) (int64, error)
	PurgeClosedBatches   func(context.Context, time.Time) (int64, error)
	Purges               Purges
}

func RunWorker(ctx context.Context, pool *pgxpool.Pool, tasks MaintenanceTasks, log *slog.Logger) {
	ticker := time.NewTicker(MaintenanceInterval)
	defer ticker.Stop()
	for {
		now := time.Now()
		resourceCtx, stopResource := context.WithTimeout(ctx, MaintenanceInterval/2)
		_, expirationErr := tasks.ExpireResources(resourceCtx, now)
		var exportExpiryErr error
		if tasks.ExpireRequestExports != nil {
			_, exportExpiryErr = tasks.ExpireRequestExports(resourceCtx, now)
		}
		resourceErr := errors.Join(expirationErr, exportExpiryErr, tasks.ExpireKeyOverlaps(resourceCtx, pool), tasks.ExpireInstallStatus(resourceCtx, pool))
		stopResource()
		usageCtx, stopUsage := context.WithTimeout(ctx, MaintenanceInterval/2)
		report, usageErr := RunMaintenance(usageCtx, pool, now, tasks.Purges)
		batchErr := tasks.purgeClosedBatches(usageCtx, report)
		stopUsage()
		if ctx.Err() != nil {
			return
		}
		outcome := maintenanceOutcome(log, report, resourceErr, usageErr, batchErr)
		progress := outcome == worker.OutcomeSuccess
		if err := worker.New(worker.TaskMaintenance, "").Checkpoint(ctx, pool, outcome, progress); err != nil {
			log.Warn("maintenance health checkpoint failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (tasks MaintenanceTasks) purgeClosedBatches(ctx context.Context, report MaintenanceReport) error {
	if !report.LockAcquired {
		return nil
	}
	_, err := tasks.PurgeClosedBatches(ctx, report.HistoryCutoff)
	return err
}

func maintenanceOutcome(log *slog.Logger, report MaintenanceReport, resourceErr, usageErr, batchErr error) worker.Outcome {
	if resourceErr != nil || usageErr != nil || batchErr != nil {
		log.Error("maintenance pass failed", "resource_error_type", fmt.Sprintf("%T", resourceErr), "usage_error_type", fmt.Sprintf("%T", usageErr), "batch_error_type", fmt.Sprintf("%T", batchErr))
		return worker.OutcomeFailure
	}
	if !report.LockAcquired {
		return worker.OutcomeSkipped
	}
	return worker.OutcomeSuccess
}
