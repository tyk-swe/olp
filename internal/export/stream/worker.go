package stream

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	interval      = 5 * time.Second
	passBudget    = 20 * time.Second
	claimWindow   = 30 * time.Second
	boundedWindow = 2 * time.Second
	claimBatch    = 25
	maintainBatch = 500
)

type Worker struct {
	Pool         *pgxpool.Pool
	Keys         *secrets.KeyRing
	Installation string
	Sender       *destination.Sender
	Log          *slog.Logger

	attempts atomic.Int64
	failed   atomic.Int64
	nextPair atomic.Int64
}

func (w *Worker) Run(ctx context.Context) {
	worker.Run(ctx, worker.Loop{
		Task: worker.TaskExportDelivery, Interval: interval, Budget: passBudget,
		Health: w.Pool, Log: w.Log, Pass: w.pass,
	})
}

type pair struct {
	sink, stream string
}

func (w *Worker) pass(ctx context.Context) (bool, error) {
	maintain, done := context.WithTimeout(context.WithoutCancel(ctx), boundedWindow)
	_, err := w.Pool.Exec(maintain, maintainSQL, maintainBatch)
	done()
	if err != nil {
		return false, err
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
	start := int(w.nextPair.Load() % int64(len(pairs)))
	progress := false
	var errs []error
	for i := range pairs {
		if ctx.Err() != nil {
			break
		}
		index := (start + i) % len(pairs)
		w.nextPair.Store(int64(index + 1))
		worked, err := w.drain(ctx, pairs[index])
		if err != nil {
			w.Log.Warn("export stream pass failed", "sink", pairs[index].sink, "stream", pairs[index].stream, "code", "database")
		}
		progress = progress || worked
		errs = append(errs, err)
	}
	return progress, errors.Join(errs...)
}

func (w *Worker) drain(ctx context.Context, p pair) (bool, error) {
	for i := range claimBatch {
		resolved, err := w.deliverOne(ctx, p)
		if err != nil || !resolved {
			return i > 0, err
		}
	}
	return true, nil
}

type step int

const (
	idle step = iota
	rejected
	claimed
)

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

func (w *Worker) deliverOne(ctx context.Context, p pair) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	s, c, err := w.claim(ctx, p)
	if err != nil || s == idle {
		return false, err
	}
	if s == rejected {
		return true, nil
	}
	w.attempts.Add(1)
	sendErr := w.send(ctx, c)
	if sendErr != nil {
		w.failed.Add(1)
		w.Log.Warn("export delivery failed", "sink", p.sink, "stream", p.stream, "record", c.record.ID, "code", destination.DeliveryErrorCode(sendErr))
	}
	return true, w.finish(ctx, p, c, sendErr)
}

func (w *Worker) claim(ctx context.Context, p pair) (step, claim, error) {
	claimCtx, cancel := context.WithTimeout(ctx, claimWindow)
	defer cancel()
	tx, err := w.Pool.Begin(claimCtx)
	if err != nil {
		return idle, claim{}, err
	}
	defer func() { _ = tx.Rollback(claimCtx) }()
	var locked bool
	if err := tx.QueryRow(claimCtx, lockStreamSQL, p.sink+":"+p.stream).Scan(&locked); err != nil || !locked {
		return idle, claim{}, err
	}
	var sinkType destination.Type
	var format destination.Format
	var url, creatorID string
	var settings json.RawMessage
	var credentialID *string
	err = tx.QueryRow(claimCtx, readSinkSQL, p.sink, p.stream).Scan(&sinkType, &format, &url, &settings, &credentialID, &creatorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return idle, claim{}, nil
	}
	if err != nil {
		return idle, claim{}, err
	}
	var pending pendingRecord
	err = tx.QueryRow(claimCtx, nextRecordSQL, p.sink, p.stream, settings).Scan(
		&pending.id, &pending.at, &pending.data, &pending.attempts,
		&pending.sourceID, &pending.projectID, &pending.settings, &pending.queuedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return idle, claim{}, nil
	}
	if err != nil {
		return idle, claim{}, err
	}
	admitted, err := export.Admit(claimCtx, tx, p.stream, pending.sourceID, pending.projectID, creatorID)
	if err != nil {
		return idle, claim{}, err
	}
	if !admitted {
		if _, err := tx.Exec(claimCtx, rejectEvidenceSQL, p.sink, pending.id); err != nil {
			return idle, claim{}, err
		}
		return rejected, claim{}, tx.Commit(claimCtx)
	}
	spec, err := destination.ParseSpec(sinkType, format, pending.settings)
	if err != nil {
		return idle, claim{}, err
	}
	credential, err := destination.ReadCredential(claimCtx, tx, w.Keys, w.Installation, credentialID)
	if err != nil {
		return idle, claim{}, err
	}
	c, freezeSettings, resetUnmapped := pending.prepareClaim(p, url, format, spec, credential)
	tag, err := tx.Exec(claimCtx, claimRecordSQL, p.sink, c.record.ID, c.attempts, freezeSettings, resetUnmapped, c.loadErr == nil)
	if err != nil || tag.RowsAffected() != 1 {
		return idle, claim{}, err
	}
	return claimed, c, tx.Commit(claimCtx)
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

func (r pendingRecord) prepareClaim(p pair, url string, format destination.Format, spec destination.Spec, credential []byte) (claim, json.RawMessage, bool) {
	record := destination.Record{
		ID: r.id, At: r.at, Data: r.data, Stream: p.stream,
		ObjectKey: p.stream + "/" + r.at.UTC().Format(time.DateOnly) + "/" + r.id + ".jsonl",
	}
	recordErr := destination.ValidateRecord(spec, record)
	target, loadErr := destination.Load(p.sink, url, spec, credential)
	c := claim{
		target: target, loadErr: cmp.Or(loadErr, recordErr), record: record,
		attempts: r.attempts, sourceID: r.sourceID, projectID: r.projectID, queuedAt: r.queuedAt,
		receipt: format == "cloudevents" && p.stream == "metering" && r.sourceID != nil,
	}
	resetUnmapped := destination.DeliveryErrorCode(recordErr) == "unmapped"
	if c.loadErr == nil && (format == "cloudevents" || format == "stripe") {
		return c, r.settings, resetUnmapped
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

func (w *Worker) finish(ctx context.Context, p pair, c claim, sendErr error) error {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), boundedWindow)
	defer cancel()
	tx, err := w.Pool.Begin(finish)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(finish) }()
	success := sendErr == nil
	tag, err := tx.Exec(finish, finishRecordSQL, p.sink, c.record.ID, success, destination.DeliveryErrorCode(sendErr), retryDelaySeconds(c.attempts+1, sendErr), destination.DeliveryRejected(sendErr))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return acceptAfterExpiry(finish, tx, p, c, success)
	}
	cursor, delivered, failed := any(nil), 0, 1
	if success {
		cursor, delivered, failed = c.record.ID, 1, 0
	}
	if _, err := tx.Exec(finish, checkpointCursorSQL, p.sink, p.stream, cursor, delivered, failed); err != nil {
		return err
	}
	return tx.Commit(finish)
}

func acceptAfterExpiry(ctx context.Context, tx pgx.Tx, p pair, c claim, success bool) error {
	if !success || !c.receipt {
		return errors.New("export pending row already resolved")
	}
	if _, err := tx.Exec(ctx, acceptedReceiptSQL, p.sink, *c.sourceID, c.record.ID, c.projectID, c.attempts+1, c.record.At, c.queuedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const maxRetrySeconds = 3600

func retryDelaySeconds(attempts int, sendErr error) int {
	delay := backoffSeconds(attempts)
	retryAfter := min(destination.DeliveryRetryAfter(sendErr), maxRetrySeconds*time.Second)
	if retryAfter > 0 {
		seconds := int((retryAfter + time.Second - 1) / time.Second)
		delay = max(delay, seconds)
	}
	return delay
}

func backoffSeconds(attempts int) int {
	return min(60<<min(max(attempts-1, 0), 6), maxRetrySeconds)
}
