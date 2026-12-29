package ingest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/completeness"
)

type entrySummary struct {
	completed  int64
	duplicates int64
	retry      bool
	stopped    bool
}

// A non-empty streamID is proof that the event or its gap has committed.
// Failed or unsupported entries remain pending for recovery.
type entryResult struct {
	streamID  string
	persisted Persisted
}

func (r *consumerRun) processEntries(ctx context.Context, entries []StreamEntry) entrySummary {
	var summary entrySummary
	if len(entries) == 0 || ctx.Err() != nil {
		return entrySummary{stopped: ctx.Err() != nil}
	}
	if len(entries) == 1 {
		r.settle(ctx, &summary, []entryResult{r.processEntry(ctx, entries[0])})
		summary.stopped = ctx.Err() != nil
		return summary
	}

	// Keep independent transactions: a locked receipt must not hold up
	// settlement for unrelated requests. Leave capacity for gateway traffic.
	workers := min(len(entries), 4, max(1, int(r.pool.Stat().MaxConns())/2))
	jobs := make(chan StreamEntry, len(entries))
	for _, entry := range entries {
		jobs <- entry
	}
	close(jobs)
	results := make(chan entryResult, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for entry := range jobs {
				if ctx.Err() != nil {
					return
				}
				results <- r.processEntry(ctx, entry)
			}
		})
	}
	go func() { wg.Wait(); close(results) }()

	// Only the consumer loop touches Valkey, activity and recovery state.
	// Coalesce all ready results without waiting on a slow transaction.
	batch := make([]entryResult, 0, workers+1)
	for result := range results {
		batch = append(batch[:0], result)
		for range len(results) {
			batch = append(batch, <-results)
		}
		r.settle(ctx, &summary, batch)
	}
	summary.stopped = ctx.Err() != nil
	return summary
}

func (r *consumerRun) settle(ctx context.Context, summary *entrySummary, batch []entryResult) {
	ids := make([]string, 0, len(batch))
	var snapshots []limits.Snapshot
	var duplicates int64
	for _, entry := range batch {
		if entry.streamID == "" {
			summary.retry = true
			continue
		}
		ids = append(ids, entry.streamID)
		switch entry.persisted.Outcome {
		case PersistOutcomeDuplicate:
			duplicates++
		case PersistOutcomePersisted:
			snapshots = append(snapshots, entry.persisted.CostSnapshots...)
		}
	}
	if len(ids) == 0 {
		return
	}
	if r.limiter != nil && len(snapshots) > 0 {
		// Durable spend is authoritative. Counter failures are repaired by
		// reconciliation and do not prevent acknowledgement.
		if err := r.limiter.InstallSnapshots(ctx, snapshots); err != nil {
			r.log.Warn("cost snapshot application failed; reconciliation will repair it", "count", len(snapshots), "error", err)
		}
	}
	if err := r.acknowledge(ctx, ids); err != nil {
		r.log.Warn("request metadata deliveries were not acknowledged", "count", len(ids), "error", err)
		summary.retry = true
		return
	}
	summary.completed += int64(len(ids))
	summary.duplicates += duplicates
}

func (r *consumerRun) reportActivity(ctx context.Context, summary entrySummary, recovered, flushNow bool) {
	if summary.completed > 0 || summary.duplicates > 0 {
		r.pendingActivity.Duplicates += summary.duplicates
		r.pendingActivity.Processed += summary.completed
		if recovered {
			r.pendingActivity.Recovered += summary.completed
		}
	}
	if !flushNow && time.Now().Before(r.activityDue) {
		return
	}
	r.flushActivity(ctx)
}

func (r *consumerRun) flushActivity(ctx context.Context) {
	a := r.pendingActivity
	if a.Reclaimed == 0 && a.Recovered == 0 && a.Duplicates == 0 && a.Processed == 0 {
		return
	}
	if err := ReportConsumerActivity(ctx, r.pool, r.region, a); err != nil {
		if ctx.Err() == nil {
			r.log.Warn("request metadata consumer counters were not recorded", "error", err)
		}
		return
	}
	r.pendingActivity = Activity{}
	r.activityDue = time.Now().Add(r.policy.healthInterval)
}

func (r *consumerRun) streamGapKey(id, kind string) string {
	if r.region == "" {
		return "request-metadata-stream:" + id + ":" + kind
	}
	return "request-metadata-stream:" + r.region + ":" + id + ":" + kind
}

func (r *consumerRun) processEntry(ctx context.Context, entry StreamEntry) entryResult {
	switch {
	case entry.DeletedPendingID != "":
		// The reclaim scan found a pending delivery the server had already
		// dropped. The event is gone; only its loss can be recorded.
		r.log.Error("request metadata delivery disappeared from the stream",
			"stream_id", entry.DeletedPendingID)
		return r.finishGap(ctx, entry.ID, "missing_stream_event",
			r.streamGapKey(entry.DeletedPendingID, "missing"))
	case entry.Payload == nil:
		r.log.Error("request metadata stream event payload is missing", "stream_id", entry.ID)
		return r.finishGap(ctx, entry.ID, "missing_stream_event",
			r.streamGapKey(entry.ID, "missing"))
	}

	accepted, err := usage.DecodeAccountingEvent(entry.Payload)
	if errors.Is(err, usage.ErrUnsupportedVersion) {
		r.log.Warn("request metadata awaits a compatible consumer", "stream_id", entry.ID, "error", err)
		return entryResult{}
	}
	if invalid, ok := errors.AsType[*usage.InvalidAccountingEvent](err); ok {
		r.log.Error("discarding permanently invalid request metadata event", "stream_id", entry.ID, "error", err)
		return r.finishGap(ctx, entry.ID, "invalid_request_metadata_event", "request-metadata-event:"+invalid.EventID+":invalid")
	}
	if err != nil {
		r.log.Error("discarding malformed request metadata stream event",
			"stream_id", entry.ID, "error", err)
		return r.finishGap(ctx, entry.ID, "malformed_stream_event",
			r.streamGapKey(entry.ID, "malformed"))
	}

	result, err := PersistEvent(ctx, r.pool, accepted)
	switch {
	case errors.Is(err, usage.ErrInvalidEvent):
		r.log.Error("discarding permanently invalid request metadata event",
			"stream_id", entry.ID, "error", err)
		return r.finishGap(ctx, entry.ID, "invalid_request_metadata_event",
			"request-metadata-event:"+accepted.Event().EventID+":invalid")
	case err != nil:
		if ctx.Err() == nil {
			r.log.Warn("request metadata persistence will retry", "stream_id", entry.ID, "error", err)
		}
		return entryResult{}
	}
	if result.Outcome == PersistOutcomeRejectedOutsideReplayWindow {
		r.log.Warn("request metadata event outside the replay window was recorded as a gap",
			"stream_id", entry.ID)
	}
	return entryResult{streamID: entry.ID, persisted: result}
}

// finishGap records a loss before returning its delivery for settlement. If
// the gap cannot be written the delivery stays pending: an unrecorded loss must
// never be acknowledged away.
func (r *consumerRun) finishGap(ctx context.Context, streamID, reason, dedupeKey string) entryResult {
	now := time.Now().UTC()
	gap := completeness.Gap{GatewayInstance: r.consumer, EventCount: 1, Reason: reason,
		FirstObservedAt: now, LastObservedAt: now}
	if _, err := completeness.ReportGapOnce(ctx, r.pool, gap, dedupeKey); err != nil {
		if ctx.Err() == nil {
			r.log.Warn("request metadata gap persistence will retry",
				"stream_id", streamID, "error", err)
		}
		return entryResult{}
	}
	return entryResult{streamID: streamID}
}

func (r *consumerRun) reportDeletedPending(ctx context.Context, ids []string) error {
	for _, id := range ids {
		now := time.Now().UTC()
		gap := completeness.Gap{GatewayInstance: r.consumer, EventCount: 1, Reason: "missing_stream_event",
			FirstObservedAt: now, LastObservedAt: now}
		if _, err := completeness.ReportGapOnce(ctx, r.pool, gap, r.streamGapKey(id, "missing")); err != nil {
			return err
		}
	}
	return nil
}
