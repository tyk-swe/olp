package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/ids"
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
	digest := sha256.Sum256(fetched.Encoded)
	sum := hex.EncodeToString(digest[:])

	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin pricing sync transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	current, err := loadSource(ctx, tx, source.ID)
	if err != nil {
		return err
	}
	if !current.Enabled || current.SyncIntervalSeconds == nil {
		return nil
	}
	if signed := fetched.Catalog; signed != nil {
		if err := advanceCatalog(ctx, tx, current.ID, signed.Catalog.PublishedAt); err != nil {
			_ = tx.Rollback(ctx)
			return recordSyncError(ctx, conn, current, now, err)
		}
	}

	var catalogSHA256, catalogKeyID *string
	var catalogPublishedAt *time.Time
	if signed := fetched.Catalog; signed != nil {
		catalogSHA256, catalogKeyID, catalogPublishedAt = &signed.SHA256, &signed.KeyID, &signed.Catalog.PublishedAt
	}

	var existingSnapshotID string
	snapshotExisted, stillCurrentForSource := false, false
	err = tx.QueryRow(ctx,
		`SELECT s.id::text, COALESCE((
            SELECT r.source_snapshot_id = s.id
            FROM olp.pricing_revisions r
            JOIN olp.pricing_source_snapshots prior ON prior.id = r.source_snapshot_id
            WHERE prior.source_id = s.source_id
            ORDER BY r.revision DESC LIMIT 1
        ), false) FROM olp.pricing_source_snapshots s WHERE source_id=$1 AND sha256=$2`,
		current.ID, sum,
	).Scan(&existingSnapshotID, &stillCurrentForSource)
	if err == nil {
		snapshotExisted = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	snapshotID := existingSnapshotID
	if !snapshotExisted {
		snapshotID = ids.New()
		if _, err = tx.Exec(ctx,
			`INSERT INTO olp.pricing_source_snapshots
			 (id, source_id, sha256, document, catalog_sha256, catalog_published_at, catalog_key_id)
			 VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7)`,
			snapshotID, current.ID, sum, string(fetched.Encoded), catalogSHA256, catalogPublishedAt, catalogKeyID,
		); err != nil {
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
		if _, err = tx.Exec(ctx,
			"UPDATE olp.pricing_revisions SET source_snapshot_id=$1 WHERE id=$2",
			snapshotID, revision.ID,
		); err != nil {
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
	if _, err = tx.Exec(ctx,
		`UPDATE olp.pricing_sources
		 SET last_sync_at=$2, last_sync_status=$3, last_sync_error=NULL, next_sync_at=$4
		 WHERE id=$1`,
		current.ID, now, status, nextSync,
	); err != nil {
		return fmt.Errorf("record pricing sync status: %w", err)
	}
	return tx.Commit(ctx)
}

func recordSyncError(ctx context.Context, conn *pgxpool.Conn, source Source, now time.Time, syncErr error) error {
	message := syncErrorMessage(syncErr)
	nextSync := nextSyncTime(now, source.Enabled, source.SyncIntervalSeconds)
	if _, err := conn.Exec(ctx,
		`UPDATE olp.pricing_sources
		 SET last_sync_at=$2, last_sync_status=$3, last_sync_error=$4, next_sync_at=$5
		 WHERE id=$1`,
		source.ID, now, SyncStatusError, message, nextSync,
	); err != nil {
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
