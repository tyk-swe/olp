package completeness

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
)

// Consumer states reported to the console. They are the only values the
// request_metadata_consumer field of a usage report can carry.
type ConsumerState string

const (
	// ConsumerUnknown means required checkpoint evidence is missing.
	ConsumerUnknown ConsumerState = "unknown"
	// ConsumerHealthy means a recent checkpoint found nothing outstanding.
	ConsumerHealthy ConsumerState = "healthy"
	// ConsumerBacklogged means the consumer is alive with work still pending.
	ConsumerBacklogged ConsumerState = "backlogged"
	// ConsumerStale means the last checkpoint is too old to be evidence that
	// ingestion is still running.
	ConsumerStale ConsumerState = "stale"
)

// ConsumerStatus is the request metadata consumer's last self-report, aged
// against the reader's clock. Reports carry it so a total is never presented as
// final while the pipeline that feeds it is behind or silent.
type ConsumerStatus struct {
	State               ConsumerState `json:"state"`
	PendingEvents       int64         `json:"pending_events"`
	LagEvents           int64         `json:"lag_events"`
	OldestPendingAt     *time.Time    `json:"oldest_pending_at"`
	CheckedAt           *time.Time    `json:"checked_at"`
	HeartbeatAgeSeconds *int64        `json:"heartbeat_age_seconds"`
}

// Complete reports whether the consumer is evidence that ingestion is current.
// Only a healthy consumer is: a backlogged one still owes events, and a stale
// or unknown one cannot vouch for anything.
func (c ConsumerStatus) Complete() bool { return c.State == ConsumerHealthy }

const consumerHealthSQL = `SELECT COALESCE(sum(pending_events),0)::bigint, COALESCE(sum(lag_events),0)::bigint, min(oldest_pending_at),
    CASE WHEN bool_or(needs_checkpoint AND (checked_at IS NULL OR checked_at < last_stop)) THEN NULL
         ELSE COALESCE(min(checked_at) FILTER (WHERE needs_checkpoint OR pending_events>0 OR lag_events>0 OR checked_at >= $1), max(checked_at)) END
    FROM olp.request_metadata_consumer_coverage`

// ReadConsumerStatus classifies the combined backlog and required regional
// checkpoints against now.
func ReadConsumerStatus(ctx context.Context, q database.Queryer, now time.Time) (ConsumerStatus, error) {
	var pending, lag int64
	var oldest, checked *time.Time
	if err := q.QueryRow(ctx, consumerHealthSQL, now.Add(-ConsumerStaleAfter)).Scan(&pending, &lag, &oldest, &checked); err != nil {
		return ConsumerStatus{}, fmt.Errorf("read request metadata consumer health: %w", err)
	}
	if pending < 0 || lag < 0 {
		return ConsumerStatus{}, errors.New("stored request metadata consumer health is invalid")
	}
	if checked == nil {
		return ConsumerStatus{State: ConsumerUnknown, PendingEvents: pending, LagEvents: lag, OldestPendingAt: oldest}, nil
	}
	age := max(int64(now.Sub(*checked)/time.Second), 0)
	// The comparison stays in seconds: converting a very old heartbeat back to a
	// Duration could overflow and make a silent consumer look healthy.
	state := ConsumerHealthy
	switch {
	case checked.Before(now.Add(-ConsumerStaleAfter)):
		state = ConsumerStale
	case pending > 0 || lag > 0:
		state = ConsumerBacklogged
	}
	checkedAt := checked.UTC()
	if oldest != nil {
		utc := oldest.UTC()
		oldest = &utc
	}
	return ConsumerStatus{
		State:               state,
		PendingEvents:       pending,
		LagEvents:           lag,
		OldestPendingAt:     oldest,
		CheckedAt:           &checkedAt,
		HeartbeatAgeSeconds: &age,
	}, nil
}
