package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

const (
	defaultSyncPollInterval = time.Minute
	defaultSyncPassBudget   = 2 * time.Minute
	syncBatchLimit          = 10
	syncLockSeed            = int64(42918371)
	maxSyncErrorLen         = 512
)

// SyncWorker periodically refreshes enabled pricing sources whose schedule is due,
// verifies signatures and monotonic publish timestamps, records sync status, and
// publishes a new revision when auto-publish is enabled and prices changed.
type SyncWorker struct {
	Pool         *pgxpool.Pool
	Egress       *egress.Policy
	Catalog      *catalog.Signed
	CatalogKeys  signing.Keyring
	Normalizer   pricebook.Normalizer
	Log          *slog.Logger
	PollInterval time.Duration
	Now          func() time.Time
}

func (w *SyncWorker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w *SyncWorker) fetcher() sourceFetcher {
	return sourceFetcher{
		Egress:      w.Egress,
		Catalog:     w.Catalog,
		CatalogKeys: w.CatalogKeys,
		Normalizer:  w.Normalizer,
	}
}

func (w *SyncWorker) Run(ctx context.Context) {
	interval := w.PollInterval
	if interval <= 0 {
		interval = defaultSyncPollInterval
	}
	worker.Run(ctx, worker.Loop{
		Task:     worker.TaskPricingSync,
		Interval: interval,
		Budget:   defaultSyncPassBudget,
		Health:   w.Pool,
		Log:      w.Log,
		Pass:     w.RunOnce,
	})
}

func (w *SyncWorker) RunOnce(ctx context.Context) (bool, error) {
	if w.Pool == nil {
		return false, nil
	}
	now := w.now()
	rows, err := w.Pool.Query(ctx,
		sourceColumns+`
		WHERE enabled AND sync_interval_seconds IS NOT NULL
		  AND (next_sync_at IS NULL OR next_sync_at <= $1)
		ORDER BY next_sync_at NULLS FIRST, id
		LIMIT $2`,
		now, syncBatchLimit,
	)
	if err != nil {
		return false, fmt.Errorf("list due pricing sources: %w", err)
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Source, error) { return scanSource(row) })
	if err != nil {
		return false, fmt.Errorf("scan due pricing sources: %w", err)
	}
	progressed := false
	for _, source := range sources {
		if ctx.Err() != nil {
			return progressed, ctx.Err()
		}
		didWork, syncErr := w.syncWithLock(ctx, source)
		if didWork {
			progressed = true
		}
		if syncErr != nil && w.Log != nil {
			w.Log.Warn("pricing source sync failed",
				"source_id", source.ID,
				"source_name", source.Name,
				"error", syncErr.Error(),
			)
		}
	}
	return progressed, nil
}

func (w *SyncWorker) syncWithLock(ctx context.Context, source Source) (bool, error) {
	conn, err := w.Pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire connection for pricing sync: %w", err)
	}
	defer conn.Release()

	var locked bool
	if err := conn.QueryRow(ctx,
		"SELECT pg_try_advisory_lock(hashtextextended($1, $2))",
		source.ID, syncLockSeed,
	).Scan(&locked); err != nil {
		return false, fmt.Errorf("acquire pricing sync lock: %w", err)
	}
	if !locked {
		return false, nil
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx),
			"SELECT pg_advisory_unlock(hashtextextended($1, $2))",
			source.ID, syncLockSeed,
		)
	}()

	// Reuse the locked connection so a one-connection pool can still sync.
	return true, w.syncSource(ctx, conn, source)
}

func (w *SyncWorker) syncSource(ctx context.Context, conn *pgxpool.Conn, source Source) error {
	now := w.now()
	fetched, err := w.fetcher().fetchSource(ctx, source)
	if err != nil {
		return recordSyncError(ctx, conn, source, now, err)
	}
	sum := hashSourceDocument(fetched.Encoded)

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin pricing sync transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if source.AutoPublish {
		if err := lockPricingRevisions(ctx, tx); err != nil {
			return fmt.Errorf("lock pricing revisions for sync: %w", err)
		}
	}

	// The advisory lock serializes workers, but an operator can edit or
	// refresh the source during the fetch. Keep the checked row locked until
	// publication commits so the fetched prices stay tied to this version.
	current, err := scanSource(tx.QueryRow(ctx, sourceColumns+" WHERE id=$1 FOR UPDATE", source.ID))
	if err != nil {
		return err
	}
	if current.ETag != source.ETag || !current.Enabled || current.SyncIntervalSeconds == nil ||
		current.NextSyncAt != nil && current.NextSyncAt.After(now) {
		return nil
	}
	if signed := fetched.Catalog; signed != nil {
		if err := advanceCatalog(ctx, tx, current.ID, signed.Catalog.PublishedAt); err != nil {
			_ = tx.Rollback(ctx)
			return recordSyncError(ctx, conn, current, now, err)
		}
	}

	snapshotID, snapshotExisted, stillCurrentForSource, err := lookupSourceSnapshot(ctx, tx, current.ID, sum)
	if err != nil {
		return err
	}
	if !snapshotExisted {
		snapshotID, err = upsertSourceSnapshotID(ctx, tx, current.ID, sum, fetched.Document, fetched.Encoded, fetched.Catalog)
		if err != nil {
			return fmt.Errorf("store synced snapshot: %w", err)
		}
	}

	diff, err := diffLatestPrices(ctx, tx, fetched.Document.Prices)
	if err != nil {
		return err
	}
	changed := diff.AddedCount > 0 || diff.RemovedCount > 0 || diff.ChangedCount > 0

	var status string
	switch {
	case !changed || stillCurrentForSource:
		// Replaying an unchanged catalog would overwrite later manual revisions.
		status = SyncStatusUnchanged
	case current.AutoPublish:
		revision, err := pricebook.CreateRevision(ctx, tx, "", now, fetched.Document.Prices, w.Normalizer)
		if err != nil {
			_ = tx.Rollback(ctx)
			return recordSyncError(ctx, conn, current, now, err)
		}
		if err = linkRevisionSnapshot(ctx, tx, snapshotID, revision.ID); err != nil {
			return fmt.Errorf("link synced snapshot to revision: %w", err)
		}
		status = SyncStatusPublished
		if w.Log != nil {
			w.Log.Info("auto-published synced pricing revision",
				"source_id", current.ID,
				"source_name", current.Name,
				"revision", revision.Revision,
				"added", diff.AddedCount,
				"changed", diff.ChangedCount,
				"removed", diff.RemovedCount,
			)
		}
	default:
		status = SyncStatusOK
	}

	nextSync := nextSyncTime(now, current.Enabled, current.SyncIntervalSeconds)
	if err = updateSourceSyncStatus(ctx, tx, syncStatusUpdate{
		SourceID:   current.ID,
		SyncedAt:   now,
		Status:     status,
		NextSyncAt: nextSync,
	}); err != nil {
		return fmt.Errorf("record pricing sync status: %w", err)
	}
	return tx.Commit(ctx)
}

func recordSyncError(ctx context.Context, conn *pgxpool.Conn, source Source, now time.Time, syncErr error) error {
	message := syncErrorMessage(syncErr)
	nextSync := nextSyncTime(now, source.Enabled, source.SyncIntervalSeconds)
	if err := updateSourceSyncStatus(ctx, conn, syncStatusUpdate{
		SourceID:     source.ID,
		ExpectedETag: &source.ETag,
		SyncedAt:     now,
		Status:       SyncStatusError,
		Error:        &message,
		NextSyncAt:   nextSync,
	}); err != nil {
		return fmt.Errorf("record pricing sync error (%v): %w", syncErr, err)
	}
	return syncErr
}

func syncErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if p, ok := errors.AsType[*problem.Problem](err); ok && p.Detail != "" {
		msg = p.Detail
	}
	if len(msg) > maxSyncErrorLen {
		msg = msg[:maxSyncErrorLen]
	}
	return msg
}
