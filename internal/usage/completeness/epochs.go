package completeness

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

const epochLockSeed = int64(0x4f4c505f5545)

const lossReporterInterval = time.Second

var ErrInvalidGap = errors.New("invalid request metadata gap")

type Gap struct {
	GatewayInstance string
	EventCount      int64
	Reason          string
	FirstObservedAt time.Time
	LastObservedAt  time.Time
}

const insertGapSQL = `INSERT INTO olp.request_metadata_ingestion_gaps
        (id, gateway_instance, event_count, reason, first_observed_at, last_observed_at,
         deduplication_key)
    VALUES ($1, $2, $3, $4, $5, $6, $7)
    ON CONFLICT (deduplication_key) WHERE deduplication_key IS NOT NULL DO NOTHING`

func ReportGapOnce(ctx context.Context, pool *pgxpool.Pool, g Gap, dedupeKey string) (bool, error) {
	if strings.TrimSpace(dedupeKey) == "" || len(dedupeKey) > 256 {
		return false, fmt.Errorf("%w: deduplication key", ErrInvalidGap)
	}
	return insertGap(ctx, pool, g, &dedupeKey)
}

func insertGap(ctx context.Context, q execer, g Gap, dedupeKey *string) (bool, error) {
	if g.EventCount <= 0 || strings.TrimSpace(g.GatewayInstance) == "" ||
		strings.TrimSpace(g.Reason) == "" || g.LastObservedAt.Before(g.FirstObservedAt) {
		return false, fmt.Errorf("%w: %s", ErrInvalidGap, g.Reason)
	}
	tag, err := q.Exec(ctx, insertGapSQL, ids.New(), g.GatewayInstance,
		g.EventCount, g.Reason, g.FirstObservedAt, g.LastObservedAt, dedupeKey)
	if err != nil {
		return false, fmt.Errorf("record request metadata gap: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

type LossReport struct {
	ReportedEvents      int64
	ReportedDropped     int64
	ReportedAbandoned   int64
	ProcessEpochChanged bool
}

type LossCounters struct {
	events    atomic.Int64
	dropped   atomic.Int64
	abandoned atomic.Int64
}

func (c *LossCounters) Record(report LossReport) {
	c.events.Add(report.ReportedEvents)
	c.dropped.Add(report.ReportedDropped)
	c.abandoned.Add(report.ReportedAbandoned)
}

func (c *LossCounters) Totals() (events, dropped, abandoned int64) {
	return c.events.Load(), c.dropped.Load(), c.abandoned.Load()
}

const uncleanGapSQL = `INSERT INTO olp.request_metadata_ingestion_gaps
        (id, gateway_instance, event_count, reason, certainty, first_observed_at,
         last_observed_at, reported_at)
    VALUES ($1, $2, $3, 'gateway_epoch_unclean_shutdown', 'lower_bound', $4, $5, $5)`

const markUncleanSQL = `UPDATE olp.request_metadata_gateway_epochs
       SET stale_detected_at = $1, uncertainty_gap_id = $2
     WHERE gateway_instance = $3 AND process_epoch = $4
       AND gracefully_closed_at IS NULL AND stale_detected_at IS NULL`

type unclean struct {
	gatewayInstance string
	processEpoch    string
	accepted        int64
	persisted       int64
	abandoned       int64
	lastCheckpoint  time.Time
	detectedAt      time.Time
}

func recordUnclean(ctx context.Context, tx pgx.Tx, epoch unclean) (int64, error) {
	lowerBound := max(epoch.accepted-epoch.persisted-epoch.abandoned, 0)
	gapID := ids.New()
	lastObserved := epoch.detectedAt
	if epoch.lastCheckpoint.After(lastObserved) {
		lastObserved = epoch.lastCheckpoint
	}
	if _, err := tx.Exec(ctx, uncleanGapSQL, gapID, epoch.gatewayInstance, lowerBound,
		epoch.lastCheckpoint, lastObserved); err != nil {
		return 0, fmt.Errorf("record unclean gateway epoch: %w", err)
	}
	if _, err := tx.Exec(ctx, markUncleanSQL, epoch.detectedAt, gapID,
		epoch.gatewayInstance, epoch.processEpoch); err != nil {
		return 0, fmt.Errorf("record unclean gateway epoch: %w", err)
	}
	return lowerBound, nil
}

func validateCheckpoint(gatewayInstance string, s Snapshot, graceful bool) (string, string, error) {
	label := strings.TrimSpace(gatewayInstance)
	hasControl := strings.ContainsFunc(label, unicode.IsControl)
	switch {
	case label == "" || len(label) > 200 || hasControl:
		return "", "", fmt.Errorf("%w: gateway instance label", ErrInvalidCheckpoint)
	case s.Accepted < 0 || s.Persisted < 0 || s.Dropped < 0 || s.Abandoned < 0:
		return "", "", fmt.Errorf("%w: negative counters", ErrInvalidCheckpoint)
	case s.Persisted > s.Accepted || s.Abandoned > s.Accepted-s.Persisted:
		return "", "", fmt.Errorf("%w: counters exceed accepted events", ErrInvalidCheckpoint)
	case graceful && !s.GracefullyDrained():
		return "", "", fmt.Errorf("%w: writer has not drained", ErrInvalidCheckpoint)
	}
	epoch, err := uuid.Parse(s.ProcessEpoch)
	if err != nil {
		return "", "", fmt.Errorf("%w: process epoch", ErrInvalidCheckpoint)
	}
	return label, epoch.String(), nil
}

const baselineSQL = `SELECT accepted, persisted, dropped, abandoned, writer_closed, updated_at,
        gracefully_closed_at, stale_detected_at
    FROM olp.request_metadata_gateway_epochs
    WHERE gateway_instance = $1 AND process_epoch = $2 FOR UPDATE`

const supersededSQL = `SELECT process_epoch::text, accepted, persisted, abandoned, updated_at
    FROM olp.request_metadata_gateway_epochs
    WHERE gateway_instance = $1 AND process_epoch <> $2
      AND gracefully_closed_at IS NULL AND stale_detected_at IS NULL FOR UPDATE`

type baseline struct {
	dropped    int64
	abandoned  int64
	checkpoint time.Time
}

func loadBaseline(ctx context.Context, tx pgx.Tx, instance, processEpoch string,
	s Snapshot, graceful bool, now time.Time) (bool, *baseline, error) {
	var previous struct {
		accepted, persisted, dropped, abandoned int64
		writerClosed                            bool
		updatedAt                               time.Time
		gracefullyClosedAt, staleDetectedAt     *time.Time
	}
	err := tx.QueryRow(ctx, baselineSQL, instance, processEpoch).Scan(&previous.accepted,
		&previous.persisted, &previous.dropped, &previous.abandoned, &previous.writerClosed,
		&previous.updatedAt, &previous.gracefullyClosedAt, &previous.staleDetectedAt)
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return false, nil, fmt.Errorf("load gateway epoch checkpoint: %w", err)
	}
	if missing {
		superseded, err := supersededEpochs(ctx, tx, instance, processEpoch)
		if err != nil {
			return false, nil, err
		}
		for _, epoch := range superseded {
			epoch.gatewayInstance, epoch.detectedAt = instance, now
			if _, err := recordUnclean(ctx, tx, epoch); err != nil {
				return false, nil, err
			}
		}
		return true, &baseline{checkpoint: s.StartedAt}, nil
	}
	switch {
	case previous.staleDetectedAt != nil:
		return false, nil, fmt.Errorf("%w: epoch was detected as stale", ErrInvalidCheckpoint)
	case s.Accepted < previous.accepted || s.Persisted < previous.persisted ||
		s.Dropped < previous.dropped || s.Abandoned < previous.abandoned ||
		(previous.writerClosed && !s.Closed):
		return false, nil, fmt.Errorf("%w: counters regressed", ErrInvalidCheckpoint)
	case previous.gracefullyClosedAt != nil:
		identical := graceful && s.Closed && s.Accepted == previous.accepted &&
			s.Persisted == previous.persisted && s.Dropped == previous.dropped &&
			s.Abandoned == previous.abandoned
		if identical {
			return false, nil, nil
		}
		return false, nil, fmt.Errorf("%w: epoch was already closed", ErrInvalidCheckpoint)
	}
	return false, &baseline{previous.dropped, previous.abandoned, previous.updatedAt}, nil
}

func supersededEpochs(ctx context.Context, tx pgx.Tx, instance, processEpoch string) ([]unclean, error) {
	rows, err := tx.Query(ctx, supersededSQL, instance, processEpoch)
	if err != nil {
		return nil, fmt.Errorf("load superseded gateway epochs: %w", err)
	}
	defer rows.Close()
	var superseded []unclean
	for rows.Next() {
		var epoch unclean
		if err := rows.Scan(&epoch.processEpoch, &epoch.accepted, &epoch.persisted,
			&epoch.abandoned, &epoch.lastCheckpoint); err != nil {
			return nil, fmt.Errorf("load superseded gateway epochs: %w", err)
		}
		superseded = append(superseded, epoch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load superseded gateway epochs: %w", err)
	}
	return superseded, nil
}

const bufferLossGapSQL = `INSERT INTO olp.request_metadata_ingestion_gaps
        (id, gateway_instance, event_count, reason, first_observed_at, last_observed_at, reported_at)
    VALUES ($1, $2, $3, 'gateway_local_buffer_loss', $4, $5, $6)`

const upsertEpochSQL = `INSERT INTO olp.request_metadata_gateway_epochs
        (gateway_instance, process_epoch, started_at, accepted, persisted, dropped, abandoned,
         retrying, writer_closed, updated_at, gracefully_closed_at, region)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
            CASE WHEN $11 THEN $10::timestamptz ELSE NULL END, $12)
    ON CONFLICT (gateway_instance, process_epoch) DO UPDATE SET
        accepted = EXCLUDED.accepted, persisted = EXCLUDED.persisted,
        dropped = EXCLUDED.dropped, abandoned = EXCLUDED.abandoned,
        retrying = EXCLUDED.retrying, writer_closed = EXCLUDED.writer_closed,
        updated_at = EXCLUDED.updated_at, stale_candidate_at = NULL,
        gracefully_closed_at = CASE WHEN $11
            THEN COALESCE(request_metadata_gateway_epochs.gracefully_closed_at, $10::timestamptz)
            ELSE request_metadata_gateway_epochs.gracefully_closed_at END`

func CheckpointEpoch(ctx context.Context, pool *pgxpool.Pool, gatewayInstance string,
	s Snapshot, graceful bool) (LossReport, error) {
	instance, processEpoch, err := validateCheckpoint(gatewayInstance, s, graceful)
	if err != nil {
		return LossReport{}, err
	}
	now := time.Now().UTC()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return LossReport{}, fmt.Errorf("checkpoint gateway epoch: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, $2))",
		instance, epochLockSeed); err != nil {
		return LossReport{}, fmt.Errorf("checkpoint gateway epoch: %w", err)
	}
	changed, previous, err := loadBaseline(ctx, tx, instance, processEpoch, s, graceful, now)
	if err != nil {
		return LossReport{}, err
	}
	if previous == nil {
		// An identical re-close. The superseded-epoch bookkeeping above may
		// still have work to commit.
		if err = tx.Commit(ctx); err != nil {
			return LossReport{}, fmt.Errorf("checkpoint gateway epoch: %w", err)
		}
		return LossReport{}, nil
	}
	droppedDelta := s.Dropped - previous.dropped
	abandonedDelta := s.Abandoned - previous.abandoned
	events := droppedDelta + abandonedDelta
	if events > 0 {
		last := now
		if s.LastLossAt != nil {
			last = *s.LastLossAt
		}
		first := lossWindowStart(s, changed, previous.checkpoint)
		if first.After(last) {
			first = last
		}
		if _, err = tx.Exec(ctx, bufferLossGapSQL, ids.New(), instance,
			events, first, last, now); err != nil {
			return LossReport{}, fmt.Errorf("record gateway buffer loss: %w", err)
		}
	}
	if _, err = tx.Exec(ctx, upsertEpochSQL, instance, processEpoch, s.StartedAt, s.Accepted,
		s.Persisted, s.Dropped, s.Abandoned, s.Retrying, s.Closed, now, graceful, s.Region); err != nil {
		return LossReport{}, fmt.Errorf("checkpoint gateway epoch: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return LossReport{}, fmt.Errorf("checkpoint gateway epoch: %w", err)
	}
	return LossReport{
		ReportedEvents:      max(events, 0),
		ReportedDropped:     max(droppedDelta, 0),
		ReportedAbandoned:   max(abandonedDelta, 0),
		ProcessEpochChanged: changed,
	}, nil
}

func lossWindowStart(s Snapshot, processEpochChanged bool, previousCheckpoint time.Time) time.Time {
	if processEpochChanged {
		if s.FirstLossAt != nil {
			return *s.FirstLossAt
		}
		return s.StartedAt
	}
	if s.FirstLossAt != nil && s.FirstLossAt.After(previousCheckpoint) {
		return *s.FirstLossAt
	}
	return previousCheckpoint
}

func RunLossReporter(ctx context.Context, pool *pgxpool.Pool, snapshots SnapshotSource,
	gatewayInstance string, counters *LossCounters, log *slog.Logger) {
	ticker := time.NewTicker(lossReporterInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			closeEpoch(ctx, pool, snapshots, gatewayInstance, counters, log)
			return
		case <-ticker.C:
			report, err := CheckpointEpoch(ctx, pool, gatewayInstance, snapshots.Snapshot(), false)
			if err != nil {
				if ctx.Err() == nil {
					log.Warn("request metadata loss could not be reported", "error", err)
				}
				continue
			}
			recordLossCheckpoint(counters, report)
			logLossReport(log, report)
		}
	}
}

func recordLossCheckpoint(counters *LossCounters, report LossReport) {
	if counters != nil {
		counters.Record(report)
	}
}

func closeEpoch(ctx context.Context, pool *pgxpool.Pool, snapshots SnapshotSource,
	gatewayInstance string, counters *LossCounters, log *slog.Logger) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	for {
		snapshot := snapshots.Snapshot()
		// Forced HTTP shutdown may leave emitters in flight. Record final
		// counters, but leave the epoch for detection rather than claiming a
		// clean close whose last events have not yet been observed.
		report, err := CheckpointEpoch(cleanup, pool, gatewayInstance, snapshot, !snapshot.Unclean)
		if err == nil {
			recordLossCheckpoint(counters, report)
			logLossReport(log, report)
			return
		}
		if cleanup.Err() != nil {
			log.Error("request metadata epoch could not be closed",
				"error", err, "lost", snapshot.Lost())
			return
		}
		log.Warn("request metadata epoch close failed; retrying", "error", err)
		select {
		case <-cleanup.Done():
			log.Error("request metadata epoch could not be closed", "error", cleanup.Err())
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func logLossReport(log *slog.Logger, report LossReport) {
	switch {
	case report.ReportedEvents > 0:
		log.Warn("request metadata loss durably reported",
			"events", report.ReportedEvents, "dropped", report.ReportedDropped,
			"abandoned", report.ReportedAbandoned)
	case report.ProcessEpochChanged:
		log.Info("request metadata gateway epoch started")
	}
}

const (
	ConsumerStaleAfter = 20 * time.Second
	EpochStaleAfter    = 60 * time.Second
	EpochConfirmAfter  = 10 * time.Second
	RecoveryInterval   = 5 * time.Second
)

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}
