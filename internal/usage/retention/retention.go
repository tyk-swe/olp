package retention

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/platform/audit"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage"
)

const (
	maintenanceLockID  = 0x4f4c_505f_4d54
	retentionBatch     = 50000
	receiptBatch       = 250000
	defaultRequestDays = 30
	defaultUsageDays   = 90
	defaultAuditDays   = 365
)

type MaintenanceReport struct {
	LockAcquired        bool
	HistoryCutoff       time.Time
	RollupRows          int64
	GapRollupRows       int64
	RequestRows         int64
	UsageRows           int64
	AuditRows           int64
	GapRows             int64
	EpochRows           int64
	ReceiptRows         int64
	SessionRows         int64
	InvitationRows      int64
	ReplayRows          int64
	OIDCFlowRows        int64
	GrantEnrollmentRows int64
}

type cutoffs struct{ request, usage, audit time.Time }

func RunMaintenance(ctx context.Context, pool *pgxpool.Pool, now time.Time, purges Purges) (MaintenanceReport, error) {
	resource, err := pool.Acquire(ctx)
	if err != nil {
		return MaintenanceReport{}, fmt.Errorf("acquire maintenance connection: %w", err)
	}
	session := database.Detach(resource, database.Maintenance)
	defer session.Close(context.WithoutCancel(ctx))
	conn := session.Conn
	var locked bool
	if err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", int64(maintenanceLockID)).Scan(&locked); err != nil {
		return MaintenanceReport{}, fmt.Errorf("acquire maintenance lock: %w", err)
	}
	if !locked {
		return MaintenanceReport{}, nil
	}
	windows, err := retentionCutoffs(ctx, conn, now)
	if err != nil {
		return MaintenanceReport{}, err
	}
	historyCutoff := windows.request
	if windows.usage.Before(historyCutoff) {
		historyCutoff = windows.usage
	}
	report := MaintenanceReport{LockAcquired: true, HistoryCutoff: historyCutoff}
	if report.RequestRows, err = purgeExpiredRequests(ctx, conn, windows.request); err != nil {
		return MaintenanceReport{}, err
	}
	if _, err = drainInBatches(ctx, conn, execBatch(purgeCapturedPayloadsSQL, now.UTC(), int64(retentionBatch))); err != nil {
		return MaintenanceReport{}, err
	}
	if _, err = drainInBatches(ctx, conn, expiredBatch(purges.TraceSpans, windows.request)); err != nil {
		return MaintenanceReport{}, err
	}
	if report.RollupRows, report.UsageRows, err = rollUpAttemptUsage(ctx, conn, windows.usage); err != nil {
		return MaintenanceReport{}, err
	}
	if err = purgeOrphanedAnchors(ctx, conn, historyCutoff.UTC().Truncate(time.Hour)); err != nil {
		return MaintenanceReport{}, err
	}
	if report.AuditRows, err = purgeExpiredAudit(ctx, conn, windows.audit); err != nil {
		return MaintenanceReport{}, err
	}
	if err = purgeExpiringRecords(ctx, conn, now, windows, &report, purges.Enrollments); err != nil {
		return MaintenanceReport{}, err
	}
	return report, nil
}

func retentionCutoffs(ctx context.Context, conn *pgx.Conn, now time.Time) (cutoffs, error) {
	rows, err := conn.Query(ctx, `SELECT key, value FROM olp.settings WHERE key IN
        ('retention.requests_days', 'retention.usage_days', 'retention.audit_days')`)
	if err != nil {
		return cutoffs{}, fmt.Errorf("read retention settings: %w", err)
	}
	defer rows.Close()
	requests, usage, audit := defaultRequestDays, defaultUsageDays, defaultAuditDays
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return cutoffs{}, fmt.Errorf("read retention settings: %w", err)
		}
		days, parseErr := strconv.Atoi(value)
		if parseErr != nil || days < 1 || days > 3650 {
			return cutoffs{}, fmt.Errorf("retention setting %s is invalid", key)
		}
		switch key {
		case "retention.requests_days":
			requests = days
		case "retention.usage_days":
			usage = days
		case "retention.audit_days":
			audit = days
		}
	}
	if err = rows.Err(); err != nil {
		return cutoffs{}, fmt.Errorf("read retention settings: %w", err)
	}
	day := 24 * time.Hour
	return cutoffs{
		request: now.Add(-time.Duration(requests) * day),
		usage:   now.Add(-time.Duration(usage) * day),
		audit:   now.Add(-time.Duration(audit) * day),
	}, nil
}

type purgeBatch func(context.Context, pgx.Tx) (int64, error)

func execBatch(sql string, args ...any) purgeBatch {
	return func(ctx context.Context, tx pgx.Tx) (int64, error) {
		tag, err := tx.Exec(ctx, sql, args...)
		return tag.RowsAffected(), err
	}
}

type Purge func(ctx context.Context, tx pgx.Tx, before time.Time, limit int) (int64, error)

type Purges struct {
	Enrollments Purge
	TraceSpans  Purge
}

func expiredBatch(purge Purge, before time.Time) purgeBatch {
	return func(ctx context.Context, tx pgx.Tx) (int64, error) {
		return purge(ctx, tx, before, retentionBatch)
	}
}

func maintenanceBatch(ctx context.Context, conn *pgx.Conn) (pgx.Tx, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := database.Acquire(ctx, tx); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

func drainInBatches(ctx context.Context, conn *pgx.Conn, purge purgeBatch) (int64, error) {
	var deleted int64
	for {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		tx, err := maintenanceBatch(ctx, conn)
		if err != nil {
			return deleted, fmt.Errorf("maintenance batch: %w", err)
		}
		rows, err := purge(ctx, tx)
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return deleted, fmt.Errorf("maintenance batch: %w", err)
		}
		if err = tx.Commit(ctx); err != nil {
			return deleted, fmt.Errorf("maintenance batch: %w", err)
		}
		deleted += rows
		if rows < retentionBatch {
			return deleted, nil
		}
	}
}

const purgeRequestsSQL = `WITH expired AS (
      SELECT id, started_at FROM olp.requests WHERE started_at < $1
      LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.requests request USING expired
     WHERE request.id = expired.id AND request.started_at = expired.started_at`

const purgeCapturedPayloadsSQL = `WITH expired AS (
      SELECT request_id FROM olp.request_captured_payloads WHERE expires_at <= $1
      LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.request_captured_payloads payload USING expired
     WHERE payload.request_id = expired.request_id`

func purgeExpiredRequests(ctx context.Context, conn *pgx.Conn, cutoff time.Time) (int64, error) {
	return drainInBatches(ctx, conn, execBatch(purgeRequestsSQL, cutoff, int64(retentionBatch)))
}

const purgeAnchorsSQL = `WITH orphan AS (
      SELECT anchor.request_id, anchor.request_started_at
        FROM olp.usage_request_anchors anchor
       WHERE anchor.request_started_at < $1 AND NOT EXISTS (
         SELECT 1 FROM olp.attempt_usage_facts fact
          WHERE fact.request_id = anchor.request_id
            AND fact.request_started_at = anchor.request_started_at
       )
       LIMIT $2 FOR UPDATE OF anchor SKIP LOCKED
    )
    DELETE FROM olp.usage_request_anchors anchor USING orphan
     WHERE anchor.request_id = orphan.request_id
       AND anchor.request_started_at = orphan.request_started_at`

func purgeOrphanedAnchors(ctx context.Context, conn *pgx.Conn, cutoff time.Time) error {
	_, err := drainInBatches(ctx, conn, execBatch(purgeAnchorsSQL, cutoff, int64(retentionBatch)))
	return err
}

func purgeExpiredAudit(ctx context.Context, conn *pgx.Conn, cutoff time.Time) (int64, error) {
	return drainInBatches(ctx, conn, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		return audit.Purge(ctx, tx, cutoff, retentionBatch)
	})
}

const gapRollupSQL = `WITH candidates AS (
      SELECT id FROM olp.request_metadata_ingestion_gaps
       WHERE reported_at < $1
         AND (deduplication_key IS NULL
              OR reported_at < now() - make_interval(days => $2::integer, mins => $3::integer))
       LIMIT $4 FOR UPDATE SKIP LOCKED
    ), expired AS (
      DELETE FROM olp.request_metadata_ingestion_gaps gap USING candidates
       WHERE gap.id = candidates.id
      RETURNING gateway_instance, reason, event_count, certainty,
                first_observed_at, last_observed_at
    ), rolled AS (
      INSERT INTO olp.request_metadata_gap_hourly
        (bucket, gateway_instance, reason, event_count, uncertain_gap_count,
         first_observed_at, last_observed_at)
      SELECT date_trunc('hour', first_observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
             gateway_instance, reason, SUM(event_count),
             COUNT(*) FILTER (WHERE certainty = 'lower_bound'),
             MIN(first_observed_at), MAX(last_observed_at)
        FROM expired
       GROUP BY date_trunc('hour', first_observed_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
                gateway_instance, reason
      ON CONFLICT (bucket, gateway_instance, reason) DO UPDATE SET
        event_count = request_metadata_gap_hourly.event_count + EXCLUDED.event_count,
        uncertain_gap_count = request_metadata_gap_hourly.uncertain_gap_count + EXCLUDED.uncertain_gap_count,
        first_observed_at = LEAST(request_metadata_gap_hourly.first_observed_at, EXCLUDED.first_observed_at),
        last_observed_at = GREATEST(request_metadata_gap_hourly.last_observed_at, EXCLUDED.last_observed_at)
      RETURNING 1
    )
    SELECT (SELECT count(*) FROM rolled)::bigint, (SELECT count(*) FROM expired)::bigint`

func rollUpRequestMetadataGaps(ctx context.Context, conn *pgx.Conn, cutoff time.Time, report *MaintenanceReport) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		tx, err := maintenanceBatch(ctx, conn)
		if err != nil {
			return fmt.Errorf("roll up request metadata gaps: %w", err)
		}
		var batchRollups, batchGaps int64
		if err = tx.QueryRow(ctx, gapRollupSQL, cutoff, int64(usage.ReplayHorizonDays), int64(usage.FutureSkewMinutes), int64(retentionBatch)).
			Scan(&batchRollups, &batchGaps); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return fmt.Errorf("roll up request metadata gaps: %w", err)
		}
		if err = tx.Commit(ctx); err != nil {
			return fmt.Errorf("roll up request metadata gaps: %w", err)
		}
		if batchRollups < 0 || batchGaps < 0 {
			return errors.New("maintenance returned an invalid gap rollup count")
		}
		report.GapRollupRows += batchRollups
		report.GapRows += batchGaps
		if batchGaps < retentionBatch {
			return nil
		}
	}
}

const purgeEpochsSQL = `WITH expired AS (
      SELECT ctid FROM olp.request_metadata_gateway_epochs
       WHERE (gracefully_closed_at IS NOT NULL AND gracefully_closed_at < $1)
          OR (acknowledged_at IS NOT NULL AND acknowledged_at < $1)
       LIMIT $2 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.request_metadata_gateway_epochs target USING expired
     WHERE target.ctid = expired.ctid`

const purgeReceiptsSQL = `WITH expired AS (
      SELECT ctid FROM olp.request_metadata_event_receipts
       WHERE recorded_at < now() - make_interval(days => $1::integer, mins => $2::integer)
       LIMIT $3 FOR UPDATE SKIP LOCKED
    )
    DELETE FROM olp.request_metadata_event_receipts receipt USING expired
     WHERE receipt.ctid = expired.ctid`

func purgeExpiringRecords(ctx context.Context, conn *pgx.Conn, now time.Time, windows cutoffs, report *MaintenanceReport, purgeEnrollments Purge) error {
	if err := rollUpRequestMetadataGaps(ctx, conn, windows.usage, report); err != nil {
		return err
	}
	deletes := []struct {
		into  *int64
		purge purgeBatch
	}{
		{&report.EpochRows, execBatch(purgeEpochsSQL, windows.usage, int64(retentionBatch))},
		{&report.ReceiptRows, execBatch(purgeReceiptsSQL,
			int64(usage.ReplayHorizonDays), int64(usage.FutureSkewMinutes), int64(receiptBatch))},
		{&report.SessionRows, expiredBatch(identity.PurgeExpiredSessions, now)},
		{&report.InvitationRows, expiredBatch(identity.PurgeExpiredInvitations, now)},
		// Replay records first, then the encrypted responses they point at:
		// deleting the secret would cascade the replay away uncounted.
		{&report.ReplayRows, expiredBatch(access.PurgeExpiredReplays, now)},
		{&report.OIDCFlowRows, expiredBatch(identity.PurgeExpiredSAMLFlows, now)},
		{&report.OIDCFlowRows, expiredBatch(identity.PurgeExpiredSAMLAssertionReplays, now)},
		{&report.OIDCFlowRows, expiredBatch(identity.PurgeExpiredOIDCFlows, now)},
		// An expired grant enrollment's row outlives its session state for an
		// hour, so a late continuation learns that it expired.
		{&report.GrantEnrollmentRows, expiredBatch(purgeEnrollments, now.Add(-time.Hour))},
	}
	for _, statement := range deletes {
		deleted, err := drainInBatches(ctx, conn, statement.purge)
		if err != nil {
			return fmt.Errorf("purge expiring records: %w", err)
		}
		*statement.into += deleted
	}
	// Stored replay responses and re-authentication grants expire with their
	// owners; both are counted under the records above rather than separately.
	for _, purge := range []purgeBatch{
		expiredBatch(identity.PurgeExpiredMFAChallenges, now),
		func(ctx context.Context, tx pgx.Tx) (int64, error) {
			return secrets.PurgeExpired(ctx, tx, now, retentionBatch)
		},
		expiredBatch(identity.PurgeExpiredRecentAuth, now),
	} {
		if _, err := drainInBatches(ctx, conn, purge); err != nil {
			return fmt.Errorf("purge expiring records: %w", err)
		}
	}
	return nil
}

const MaintenanceInterval = 60 * time.Second

func RetentionDays(ctx context.Context, q database.Queryer) (int, error) {
	var value string
	err := q.QueryRow(ctx, `SELECT value FROM olp.settings WHERE key='retention.usage_days'`).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultUsageDays, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read retention.usage_days: %w", err)
	}
	days, err := strconv.Atoi(value)
	if err != nil || days < 1 || days > 3650 {
		return 0, fmt.Errorf("retention setting retention.usage_days is invalid: %q", value)
	}
	return days, nil
}

const commitmentBatch = 512

func MaintainCommitments(ctx context.Context, db database.Execer, now, retained time.Time) error {
	if _, err := db.Exec(ctx, `SELECT olp.materialize_commitments($1,$2,$3)`, now, retained, commitmentBatch); err != nil {
		return fmt.Errorf("materialize commitments: %w", err)
	}
	return nil
}
