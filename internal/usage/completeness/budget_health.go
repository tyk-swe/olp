package completeness

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/platform/database"
)

var ErrIncompleteBudgetAccounting = errors.New("budget accounting has lost events")

// Loss evidence has no reliable owner, so any gap overlapping an active budget
// window conservatively affects every cost budget. Use the accounting calendar:
// a week or a day during a zone transition can begin before the current month.
const budgetAccountingSQL = `WITH boundary AS MATERIALIZED (
 SELECT * FROM olp.budget_windows(now())
), loss AS (
 SELECT GREATEST($2::timestamptz,
   (SELECT max(last_observed_at) FROM olp.request_metadata_ingestion_gaps),
   (SELECT max(last_observed_at) FROM olp.request_metadata_gap_hourly)) AS last_at
), coverage AS MATERIALIZED (
 SELECT * FROM olp.request_metadata_consumer_coverage
)
SELECT CASE WHEN gap.kind IS NOT NULL THEN 'accounting_gap'
WHEN EXISTS (
 SELECT 1 FROM olp.request_metadata_gateway_epochs
 WHERE gracefully_closed_at IS NULL AND stale_detected_at IS NULL
   AND (updated_at < now() - make_interval(secs => $1) OR retrying)
) THEN 'producer_unavailable'
WHEN NOT EXISTS (
 SELECT 1 FROM coverage WHERE checked_at >= now() - make_interval(secs => $1)
) OR EXISTS (
 SELECT 1 FROM coverage
 WHERE ((checked_at IS NULL OR checked_at < now() - make_interval(secs => $1))
       AND (needs_checkpoint OR pending_events > 0 OR lag_events > 0))
    OR checked_at < last_stop
    OR oldest_pending_at < now() - make_interval(secs => $1)
    OR oldest_lagged_at < now() - make_interval(secs => $1)
) THEN 'consumer_unavailable' ELSE 'ready' END, gap.kind, gap.ends
FROM boundary CROSS JOIN loss LEFT JOIN LATERAL (
 SELECT kind, ends FROM (VALUES ('day',daily_start,daily_end),
 ('week',weekly_start,weekly_end), ('month',monthly_start,monthly_end)) w(kind,starts,ends)
 WHERE last_at >= starts ORDER BY ends DESC, kind LIMIT 1
) gap ON true`

// BudgetHealth describes the accounting gate only. Other limits and
// outstanding per-owner work are checked separately during admission.
type BudgetHealth struct {
	Status string
	Window *string
	Until  *time.Time
}

func ReadBudgetHealth(ctx context.Context, q database.Queryer, snapshots SnapshotSource) (BudgetHealth, error) {
	var lastLoss *time.Time
	if snapshots != nil {
		snapshot := snapshots.Snapshot()
		if snapshot.Lost() > 0 {
			lastLoss = snapshot.LastLossAt
			if lastLoss == nil {
				return BudgetHealth{Status: "accounting_gap"}, nil
			}
		}
	}
	var h BudgetHealth
	err := q.QueryRow(ctx, budgetAccountingSQL, EpochStaleAfter.Seconds(), lastLoss).Scan(&h.Status, &h.Window, &h.Until)
	return h, err
}

// CheckBudgetAccounting checks durable loss through retention and restarts,
// local loss before its checkpoint, epochs that are stale, unclosed, or
// still retrying delivery even when no recovery worker is running, and
// consumer silence: a missing or stale heartbeat cannot vouch for the backlog
// while producers keep writing, and a live consumer reporting deliveries or
// undelivered entries stranded past the staleness window means durable usage
// is not reaching accounting. A healthy heartbeat can clear epoch
// uncertainty.
func CheckBudgetAccounting(ctx context.Context, pool *pgxpool.Pool, snapshots SnapshotSource) error {
	if pool == nil {
		return ErrIncompleteBudgetAccounting
	}
	h, err := ReadBudgetHealth(ctx, pool, snapshots)
	if err != nil {
		return err
	}
	if h.Status != "ready" {
		return ErrIncompleteBudgetAccounting
	}
	return nil
}

// RecordBudgetLoss makes dropped terminal events visible across replicas before
// the handler completes. Periodic epoch checkpoints recover a failed write.
func RecordBudgetLoss(ctx context.Context, pool *pgxpool.Pool, snapshots SnapshotSource, instance string, counters *LossCounters) error {
	report, err := CheckpointEpoch(ctx, pool, instance, snapshots.Snapshot(), false)
	if err == nil {
		recordLossCheckpoint(counters, report)
	}
	return err
}
