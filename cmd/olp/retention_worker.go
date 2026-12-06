package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/usage/retention"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
)

// Composition supervises resource, batch-settlement and usage retention under
// the existing maintenance cadence and checkpoint.
func runMaintenance(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	ticker := time.NewTicker(retention.MaintenanceInterval)
	defer ticker.Stop()
	store := resources.New(pool)
	for {
		now := time.Now()
		resourceCtx, stopResource := context.WithTimeout(ctx, retention.MaintenanceInterval/2)
		_, resourceErr := store.Expire(resourceCtx, now)
		resourceErr = errors.Join(resourceErr, keys.ExpireKeyOverlaps(resourceCtx, pool), release.ExpireInstallStatus(resourceCtx, pool))
		stopResource()
		usageCtx, stopUsage := context.WithTimeout(ctx, retention.MaintenanceInterval/2)
		report, usageErr := retention.RunMaintenance(usageCtx, pool, now, retention.Purges{Enrollments: grants.PurgeExpiredEnrollments, TraceSpans: traces.PurgeExpiredSpans})
		var batchErr error
		if report.LockAcquired {
			batchStore := batches.NewStore(pool)
			_, batchErr = batchStore.PurgeClosedBefore(usageCtx, report.HistoryCutoff)
		}
		stopUsage()
		if ctx.Err() != nil {
			return
		}
		outcome, progress := worker.OutcomeSuccess, report.LockAcquired
		if resourceErr != nil || usageErr != nil || batchErr != nil {
			outcome, progress = worker.OutcomeFailure, false
			log.Error("maintenance pass failed", "resource_error_type", fmt.Sprintf("%T", resourceErr), "usage_error_type", fmt.Sprintf("%T", usageErr), "batch_error_type", fmt.Sprintf("%T", batchErr))
		} else if !report.LockAcquired {
			outcome = worker.OutcomeSkipped
		}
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
