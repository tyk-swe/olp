package stream

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/export"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/worker"
)

const (
	interval           = 5 * time.Second
	passBudget         = 20 * time.Second
	claimWindow        = 30 * time.Second
	boundedWindow      = 2 * time.Second
	claimBatch         = 25
	maintainBatch      = 500
	defaultConcurrency = 16
)

type Worker struct {
	Pool         *pgxpool.Pool
	Keys         *secrets.KeyRing
	Installation string
	Sender       *destination.Sender
	Log          *slog.Logger
	Concurrency  int

	attempts     atomic.Int64
	failed       atomic.Int64
	nextPair     atomic.Int64
	lastMaintain time.Time
}

func (w *Worker) shouldMaintain(now time.Time) bool {
	return w.lastMaintain.IsZero() || now.Sub(w.lastMaintain) >= interval
}

func (w *Worker) concurrency() int {
	if w.Concurrency > 0 {
		return w.Concurrency
	}
	return defaultConcurrency
}

func (w *Worker) Run(ctx context.Context) {
	worker.Run(ctx, worker.Loop{
		Task: worker.TaskExportDelivery, Interval: interval, Budget: passBudget,
		Health: w.Pool, Log: w.Log, Pass: w.pass, ContinueOnProgress: true,
	})
}

type pair struct {
	sink, stream string
}

type pairJob struct {
	slot int
	pair pair
}

func (w *Worker) pass(ctx context.Context) (bool, error) {
	if now := time.Now(); w.shouldMaintain(now) {
		maintain, done := context.WithTimeout(context.WithoutCancel(ctx), boundedWindow)
		_, err := w.Pool.Exec(maintain, maintainSQL, maintainBatch)
		done()
		if err != nil {
			return false, err
		}
		w.lastMaintain = now
	}
	rows, err := w.Pool.Query(ctx, activePairsSQL)
	if err != nil {
		return false, err
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair, error) {
		var p pair
		return p, row.Scan(&p.sink, &p.stream)
	})
	if err != nil || len(pairs) == 0 {
		return false, err
	}
	start := int(w.nextPair.Add(1)-1) % len(pairs)
	jobs := make(chan pairJob, len(pairs))
	for i := range pairs {
		index := (start + i) % len(pairs)
		jobs <- pairJob{slot: i, pair: pairs[index]}
	}
	close(jobs)

	var progressed atomic.Bool
	errs := make([]error, len(pairs))
	workers := min(w.concurrency(), len(pairs))
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				worked, drainErr := w.drain(ctx, job.pair)
				if drainErr != nil && w.Log != nil {
					w.Log.Warn("export stream pass failed", "sink", job.pair.sink, "stream", job.pair.stream, "code", "database")
				}
				if worked {
					progressed.Store(true)
				}
				errs[job.slot] = drainErr
			}
		})
	}
	wg.Wait()
	return progressed.Load(), errors.Join(errs...)
}

type claim struct {
	target    destination.Target
	loadErr   error
	record    destination.Record
	attempts  int
	sourceID  *string
	projectID *string
	queuedAt  time.Time
	receipt   bool
}

type deliveryOutcome struct {
	claim claim
	err   error
}

func (w *Worker) drain(ctx context.Context, p pair) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	claims, rejectedAny, err := w.claimBatchRecords(ctx, p)
	if err != nil {
		return rejectedAny, err
	}
	if len(claims) == 0 {
		return rejectedAny, nil
	}
	outcomes := make([]deliveryOutcome, 0, len(claims))
	for _, c := range claims {
		if ctx.Err() != nil {
			break
		}
		w.attempts.Add(1)
		sendErr := w.send(ctx, c)
		if sendErr != nil {
			w.failed.Add(1)
			if w.Log != nil {
				w.Log.Warn("export delivery failed", "sink", p.sink, "stream", p.stream, "record", c.record.ID, "code", destination.DeliveryErrorCode(sendErr))
			}
		}
		outcomes = append(outcomes, deliveryOutcome{claim: c, err: sendErr})
	}
	if len(outcomes) == 0 {
		return rejectedAny, nil
	}
	return true, w.finishBatch(ctx, p, outcomes)
}

type loadedTarget struct {
	spec    destination.Spec
	target  destination.Target
	loadErr error
}

func (w *Worker) claimBatchRecords(ctx context.Context, p pair) ([]claim, bool, error) {
	claimCtx, cancel := context.WithTimeout(ctx, claimWindow)
	defer cancel()
	tx, err := w.Pool.Begin(claimCtx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(claimCtx) }()

	var locked bool
	if err := tx.QueryRow(claimCtx, lockStreamSQL, p.sink+":"+p.stream).Scan(&locked); err != nil || !locked {
		return nil, false, err
	}

	var sinkType destination.Type
	var format destination.Format
	var url, creatorID string
	var settings json.RawMessage
	var credentialID *string
	err = tx.QueryRow(claimCtx, readSinkSQL, p.sink, p.stream).Scan(&sinkType, &format, &url, &settings, &credentialID, &creatorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	rows, err := tx.Query(claimCtx, nextRecordsSQL, p.sink, p.stream, settings, claimBatch)
	if err != nil {
		return nil, false, err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingRecord, error) {
		var r pendingRecord
		return r, row.Scan(&r.id, &r.at, &r.data, &r.attempts, &r.sourceID, &r.projectID, &r.settings, &r.queuedAt)
	})
	if err != nil || len(pending) == 0 {
		return nil, false, err
	}

	admitted := make([]pendingRecord, 0, len(pending))
	rejectedIDs := make([]string, 0)
	for _, r := range pending {
		ok, admitErr := export.Admit(claimCtx, tx, p.stream, r.sourceID, r.projectID, creatorID)
		if admitErr != nil {
			return nil, false, admitErr
		}
		if !ok {
			rejectedIDs = append(rejectedIDs, r.id)
			continue
		}
		admitted = append(admitted, r)
	}
	if len(rejectedIDs) > 0 {
		if _, err := tx.Exec(claimCtx, rejectEvidenceBatchSQL, p.sink, rejectedIDs); err != nil {
			return nil, false, err
		}
	}
	if len(admitted) == 0 {
		return nil, len(rejectedIDs) > 0, tx.Commit(claimCtx)
	}

	credential, err := destination.ReadCredential(claimCtx, tx, w.Keys, w.Installation, credentialID)
	if err != nil {
		return nil, false, err
	}
	defer clear(credential)

	targets := make(map[string]loadedTarget, 1)
	prepared := make([]claim, 0, len(admitted))
	recordIDs := make([]string, 0, len(admitted))
	expectedAttempts := make([]int, 0, len(admitted))
	freezeSettings := make([]*string, 0, len(admitted))
	resetUnmapped := make([]bool, 0, len(admitted))
	sendMay := make([]bool, 0, len(admitted))

	for _, r := range admitted {
		key := string(r.settings)
		loaded, ok := targets[key]
		if !ok {
			spec, specErr := destination.ParseSpec(sinkType, format, r.settings)
			if specErr != nil {
				return nil, false, specErr
			}
			target, loadErr := destination.Load(p.sink, url, spec, credential)
			loaded = loadedTarget{spec: spec, target: target, loadErr: loadErr}
			targets[key] = loaded
		}
		c, freeze, reset := r.prepareClaim(p, format, loaded)
		prepared = append(prepared, c)
		recordIDs = append(recordIDs, c.record.ID)
		expectedAttempts = append(expectedAttempts, c.attempts)
		freezeSettings = append(freezeSettings, freeze)
		resetUnmapped = append(resetUnmapped, reset)
		sendMay = append(sendMay, c.loadErr == nil)
	}

	claimedRows, err := tx.Query(claimCtx, claimRecordsBatchSQL, p.sink, recordIDs, expectedAttempts, freezeSettings, resetUnmapped, sendMay)
	if err != nil {
		return nil, false, err
	}
	claimedIDs, err := pgx.CollectRows(claimedRows, pgx.RowTo[string])
	if err != nil {
		return nil, false, err
	}
	claimedSet := make(map[string]struct{}, len(claimedIDs))
	for _, id := range claimedIDs {
		claimedSet[id] = struct{}{}
	}
	claimed := make([]claim, 0, len(claimedIDs))
	for _, c := range prepared {
		if _, ok := claimedSet[c.record.ID]; ok {
			claimed = append(claimed, c)
		}
	}
	if err := tx.Commit(claimCtx); err != nil {
		return nil, false, err
	}
	return claimed, len(rejectedIDs) > 0, nil
}

type pendingRecord struct {
	id        string
	at        time.Time
	data      json.RawMessage
	attempts  int
	sourceID  *string
	projectID *string
	settings  json.RawMessage
	queuedAt  time.Time
}

func (r pendingRecord) prepareClaim(p pair, format destination.Format, loaded loadedTarget) (claim, *string, bool) {
	record := destination.Record{
		ID: r.id, At: r.at, Data: r.data, Stream: p.stream,
		ObjectKey: p.stream + "/" + r.at.UTC().Format(time.DateOnly) + "/" + r.id + ".jsonl",
	}
	recordErr := destination.ValidateRecord(loaded.spec, record)
	c := claim{
		target: loaded.target, loadErr: cmp.Or(loaded.loadErr, recordErr), record: record,
		attempts: r.attempts, sourceID: r.sourceID, projectID: r.projectID, queuedAt: r.queuedAt,
		receipt: format == "cloudevents" && p.stream == "metering" && r.sourceID != nil,
	}
	resetUnmapped := destination.DeliveryErrorCode(recordErr) == "unmapped"
	if c.loadErr == nil && (format == "cloudevents" || format == "stripe") {
		s := string(r.settings)
		return c, &s, resetUnmapped
	}
	return c, nil, resetUnmapped
}

func (w *Worker) send(ctx context.Context, c claim) error {
	if c.loadErr != nil {
		return c.loadErr
	}
	send, cancel := context.WithTimeout(ctx, destination.DeliveryTimeout)
	defer cancel()
	return w.Sender.Send(send, c.target, c.record)
}

func (w *Worker) finishBatch(ctx context.Context, p pair, outcomes []deliveryOutcome) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), boundedWindow)
	defer cancel()
	tx, err := w.Pool.Begin(finish)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(finish) }()

	recordIDs := make([]string, len(outcomes))
	successes := make([]bool, len(outcomes))
	errorCodes := make([]string, len(outcomes))
	backoffs := make([]int, len(outcomes))
	rejected := make([]bool, len(outcomes))
	for i, o := range outcomes {
		recordIDs[i] = o.claim.record.ID
		successes[i] = o.err == nil
		errorCodes[i] = destination.DeliveryErrorCode(o.err)
		backoffs[i] = backoffSeconds(o.claim.attempts + 1)
		rejected[i] = destination.DeliveryRejected(o.err)
	}

	rows, err := tx.Query(finish, finishRecordsBatchSQL, p.sink, recordIDs, successes, errorCodes, backoffs, rejected)
	if err != nil {
		return err
	}
	updatedIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	updatedSet := make(map[string]struct{}, len(updatedIDs))
	for _, id := range updatedIDs {
		updatedSet[id] = struct{}{}
	}

	var cursor any
	var delivered, failed int
	var receipts []claim
	var resolvedErr error
	for _, o := range outcomes {
		success := o.err == nil
		if _, ok := updatedSet[o.claim.record.ID]; ok {
			if success {
				cursor = o.claim.record.ID
				delivered++
			} else {
				failed++
			}
			continue
		}
		if success && o.claim.receipt {
			receipts = append(receipts, o.claim)
			continue
		}
		if resolvedErr == nil {
			resolvedErr = errors.New("export pending row already resolved")
		}
	}

	if delivered == 0 && failed == 0 && len(receipts) == 0 && resolvedErr != nil {
		return resolvedErr
	}
	for _, c := range receipts {
		if _, err := tx.Exec(finish, acceptedReceiptSQL, p.sink, *c.sourceID, c.record.ID, c.projectID, c.attempts+1, c.record.At, c.queuedAt); err != nil {
			return err
		}
	}
	if delivered > 0 || failed > 0 {
		if _, err := tx.Exec(finish, checkpointCursorSQL, p.sink, p.stream, cursor, delivered, failed); err != nil {
			return err
		}
	}
	if err := tx.Commit(finish); err != nil {
		return err
	}
	return resolvedErr
}

func backoffSeconds(attempts int) int {
	return min(60<<min(max(attempts-1, 0), 6), 3600)
}
