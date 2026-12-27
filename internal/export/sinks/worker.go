package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/worker"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/export"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	deliveryTimeout           = 5 * time.Second
	settleWindow              = 5 * time.Second
	defaultBatchSize          = 16
	defaultConcurrency        = 16
	defaultMaxInFlightPerSink = 4
)

// Worker claims durable deliveries with expiring leases. Network calls never
// hold a database transaction. The recipient's event-id idempotency handles an
// uncertain HTTP response or a crash between acceptance and acknowledgement.
type Worker struct {
	Pool               *pgxpool.Pool
	Keys               *secrets.KeyRing
	Installation       string
	Egress             *egress.Policy
	BatchSize          int
	Concurrency        int
	MaxInFlightPerSink int
	clientOnce         sync.Once
	client             *http.Client
}

func (w *Worker) batchSize() int {
	if w.BatchSize > 0 {
		return w.BatchSize
	}
	return defaultBatchSize
}

func (w *Worker) concurrency() int {
	if w.Concurrency > 0 {
		return w.Concurrency
	}
	return defaultConcurrency
}

func (w *Worker) maxInFlightPerSink() int {
	if w.MaxInFlightPerSink > 0 {
		return w.MaxInFlightPerSink
	}
	return defaultMaxInFlightPerSink
}

type delivery struct {
	id, sink, event, stream, destination, lease string
	credential                                  *string
	sourceID, projectID                         *string
	creatorID                                   string
	payload                                     json.RawMessage
	created                                     time.Time
	attempts                                    int
}

type deliveryResult struct {
	delivery *delivery
	code     string
}

func (w *Worker) Run(ctx context.Context, log *slog.Logger) {
	var health worker.Execer
	if w.Pool != nil {
		health = w.Pool
	}
	worker.Run(ctx, worker.Loop{
		Task:               worker.TaskManagedExportDelivery,
		Interval:           5 * time.Second,
		Budget:             time.Minute,
		Health:             health,
		Log:                log,
		Pass:               w.Deliver,
		ContinueOnProgress: true,
	})
}

// Deliver performs a bounded pass; failures retain the same event and schedule
// another attempt. Expired payloads are counted and removed independently of
// source fact retention.
func (w *Worker) Deliver(ctx context.Context) (bool, error) {
	if err := w.expire(ctx); err != nil {
		return false, err
	}
	deliveries, err := w.claimBatch(ctx)
	if err != nil {
		return false, err
	}
	if len(deliveries) == 0 {
		return false, nil
	}
	creds := w.prefetchCredentials(ctx, deliveries)
	defer clearCredentials(creds)

	results := dispatchBySink(ctx, deliveries, w.concurrency(), w.maxInFlightPerSink(), func(ctx context.Context, d *delivery) (string, bool) {
		code := w.send(ctx, d, creds)
		if ctx.Err() != nil && code == "delivery_unavailable" {
			return "", false
		}
		return code, true
	})

	if len(results) > 0 {
		settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleWindow)
		defer cancel()
		if err := w.settleBatch(settleCtx, results); err != nil {
			return false, err
		}
	}
	if ctx.Err() != nil {
		return len(results) > 0, ctx.Err()
	}
	return len(results) > 0, nil
}

func dispatchBySink(
	ctx context.Context,
	deliveries []*delivery,
	concurrency int,
	maxPerSink int,
	fn func(context.Context, *delivery) (string, bool),
) []deliveryResult {
	bySink := make(map[string][]*delivery)
	sinkOrder := make([]string, 0)
	for _, d := range deliveries {
		if _, exists := bySink[d.sink]; !exists {
			sinkOrder = append(sinkOrder, d.sink)
		}
		bySink[d.sink] = append(bySink[d.sink], d)
	}

	sem := make(chan struct{}, max(concurrency, 1))
	var mu sync.Mutex
	results := make([]deliveryResult, 0, len(deliveries))
	var wg sync.WaitGroup

	for _, sinkID := range sinkOrder {
		ds := bySink[sinkID]
		ch := make(chan *delivery, len(ds))
		for _, d := range ds {
			ch <- d
		}
		close(ch)
		workers := min(len(ds), max(maxPerSink, 1))
		for range workers {
			wg.Go(func() {
				for d := range ch {
					select {
					case sem <- struct{}{}:
					case <-ctx.Done():
						return
					}
					code, ok := fn(ctx, d)
					<-sem
					if ok {
						mu.Lock()
						results = append(results, deliveryResult{delivery: d, code: code})
						mu.Unlock()
					}
				}
			})
		}
	}
	wg.Wait()
	return results
}

func clearCredentials(creds map[string][]byte) {
	for id, secret := range creds {
		clear(secret)
		delete(creds, id)
	}
}

func (w *Worker) prefetchCredentials(ctx context.Context, deliveries []*delivery) map[string][]byte {
	if w.Keys == nil {
		return nil
	}
	ids := make([]string, 0)
	seen := make(map[string]struct{})
	for _, d := range deliveries {
		if d.credential == nil || *d.credential == "" {
			continue
		}
		if _, ok := seen[*d.credential]; !ok {
			seen[*d.credential] = struct{}{}
			ids = append(ids, *d.credential)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	creds, err := w.Keys.ReadBatch(ctx, w.Pool, w.Installation, ids, secrets.SinkCredential)
	if err == nil {
		return creds
	}
	// If a single corrupted secret caused ReadBatch to fail, fall back to
	// per-unique-credential reads so healthy sinks are not disrupted.
	creds = make(map[string][]byte, len(ids))
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		secret, readErr := w.Keys.Read(ctx, w.Pool, w.Installation, id, secrets.SinkCredential)
		if readErr == nil {
			creds[id] = secret
		}
	}
	return creds
}

func (w *Worker) expire(ctx context.Context) error {
	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Mutations and settlement lock the parent before delivery rows. Expiry
	// follows the same order, so retirement cannot form a lock inversion.
	rows, err := tx.Query(ctx, "SELECT id FROM olp.managed_export_sinks ORDER BY id FOR NO KEY UPDATE")
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `WITH expired AS (
	 DELETE FROM olp.managed_export_deliveries WHERE id IN (
	 SELECT id FROM olp.managed_export_deliveries WHERE expires_at<=now() ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED)
	 RETURNING sink_id,status)
	 UPDATE olp.managed_export_sinks s SET expired_total=expired_total+x.n FROM
	 (SELECT sink_id,count(*) n FROM expired WHERE status='pending' GROUP BY sink_id) x WHERE s.id=x.sink_id`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func deliveryStatus(code string) string {
	switch code {
	case "":
		return "delivered"
	case "evidence_ineligible":
		return "cancelled"
	default:
		return "pending"
	}
}

func (w *Worker) settleBatch(ctx context.Context, results []deliveryResult) error {
	if len(results) == 0 {
		return nil
	}
	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	sinkSet := make(map[string]struct{}, len(results))
	sinkIDs := make([]string, 0, len(results))
	for _, r := range results {
		if _, ok := sinkSet[r.delivery.sink]; !ok {
			sinkSet[r.delivery.sink] = struct{}{}
			sinkIDs = append(sinkIDs, r.delivery.sink)
		}
	}
	// Lock affected parent sinks in deterministic ORDER BY id order before
	// updating delivery rows to prevent lock inversion with expire/retire.
	lockRows, err := tx.Query(ctx, "SELECT id FROM olp.managed_export_sinks WHERE id=ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE", sinkIDs)
	if err != nil {
		return err
	}
	for lockRows.Next() {
	}
	err = lockRows.Err()
	lockRows.Close()
	if err != nil {
		return err
	}

	deliveryIDs := make([]string, len(results))
	leases := make([]string, len(results))
	statuses := make([]string, len(results))
	codes := make([]string, len(results))
	delaySecs := make([]int, len(results))
	for i, r := range results {
		deliveryIDs[i] = r.delivery.id
		leases[i] = r.delivery.lease
		statuses[i] = deliveryStatus(r.code)
		codes[i] = r.code
		delaySecs[i] = 1 << min(r.delivery.attempts, 10)
	}

	updatedRows, err := tx.Query(ctx, `UPDATE olp.managed_export_deliveries AS d
 SET status=v.status,lease=NULL,last_error_code=NULLIF(v.code,''),
 next_attempt_at=now()+make_interval(secs=>v.delay_secs),
 payload=CASE WHEN v.status='cancelled' THEN '{}'::jsonb ELSE d.payload END
 FROM unnest($1::uuid[],$2::uuid[],$3::text[],$4::text[],$5::int[]) AS v(id,lease,status,code,delay_secs)
 WHERE d.id=v.id AND d.lease=v.lease AND d.status='pending'
 RETURNING d.sink_id::text,v.code,v.status`, deliveryIDs, leases, statuses, codes, delaySecs)
	if err != nil {
		return err
	}

	type sinkDelta struct {
		delivered int64
		failed    int64
	}
	deltas := make(map[string]*sinkDelta)
	for updatedRows.Next() {
		var sinkID, code, status string
		if err := updatedRows.Scan(&sinkID, &code, &status); err != nil {
			updatedRows.Close()
			return err
		}
		if code == "" {
			d := deltas[sinkID]
			if d == nil {
				d = &sinkDelta{}
				deltas[sinkID] = d
			}
			d.delivered++
		} else if status == "pending" {
			d := deltas[sinkID]
			if d == nil {
				d = &sinkDelta{}
				deltas[sinkID] = d
			}
			d.failed++
		}
	}
	if err := updatedRows.Err(); err != nil {
		updatedRows.Close()
		return err
	}
	updatedRows.Close()

	if len(deltas) > 0 {
		updateSinks := slices.Sorted(maps.Keys(deltas))
		deliveredCounts := make([]int64, len(updateSinks))
		failedCounts := make([]int64, len(updateSinks))
		for i, id := range updateSinks {
			deliveredCounts[i] = deltas[id].delivered
			failedCounts[i] = deltas[id].failed
		}
		if _, err := tx.Exec(ctx, `UPDATE olp.managed_export_sinks AS s
 SET delivered_total=s.delivered_total+v.delivered,
 failed_total=s.failed_total+v.failed,
 last_delivered_at=CASE WHEN v.delivered>0 THEN now() ELSE s.last_delivered_at END
 FROM unnest($1::uuid[],$2::bigint[],$3::bigint[]) AS v(sink_id,delivered,failed)
 WHERE s.id=v.sink_id`, updateSinks, deliveredCounts, failedCounts); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (w *Worker) claimBatch(ctx context.Context) ([]*delivery, error) {
	tx, err := w.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	batchLimit := w.batchSize()
	rows, err := tx.Query(ctx, `WITH candidates AS (
	 SELECT d.id,d.next_attempt_at,
	  row_number() OVER (PARTITION BY d.sink_id ORDER BY d.next_attempt_at,d.id) AS rn
	 FROM olp.managed_export_sinks s
	 CROSS JOIN LATERAL (
	  SELECT d.id,d.sink_id,d.next_attempt_at
	  FROM olp.managed_export_deliveries d
	  WHERE d.sink_id=s.id AND d.status='pending' AND d.next_attempt_at<=now() AND d.expires_at>now()
	   AND d.stream=ANY(s.streams)
	  ORDER BY d.next_attempt_at,d.id
	  LIMIT $2
	 ) d
	 WHERE s.enabled AND s.retired_at IS NULL
	),
	ranked AS (
	 SELECT id,rn,next_attempt_at FROM candidates ORDER BY rn,next_attempt_at,id LIMIT $1
	)
	SELECT d.id::text,d.sink_id::text,d.event_id::text,d.stream,d.payload,d.created_at,d.attempts,
	 s.destination,s.credential_id::text,d.evidence_source_id::text,d.evidence_project_id::text,s.created_by::text
	FROM olp.managed_export_deliveries d
	JOIN ranked r ON r.id=d.id
	JOIN olp.managed_export_sinks s ON s.id=d.sink_id
	WHERE d.status='pending' AND d.next_attempt_at<=now() AND d.expires_at>now() AND s.enabled AND s.retired_at IS NULL
	 AND d.stream=ANY(s.streams)
	ORDER BY r.rn,d.next_attempt_at,d.id
	FOR UPDATE OF d SKIP LOCKED`, batchLimit, batchLimit)
	if err != nil {
		return nil, err
	}
	deliveries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*delivery, error) {
		d := &delivery{lease: ids.New()}
		err := row.Scan(&d.id, &d.sink, &d.event, &d.stream, &d.payload, &d.created, &d.attempts, &d.destination, &d.credential, &d.sourceID, &d.projectID, &d.creatorID)
		return d, err
	})
	if err != nil || len(deliveries) == 0 {
		return nil, err
	}

	deliveryIDs := make([]string, len(deliveries))
	leases := make([]string, len(deliveries))
	for i, d := range deliveries {
		d.attempts++
		deliveryIDs[i] = d.id
		leases[i] = d.lease
	}
	if _, err = tx.Exec(ctx, `UPDATE olp.managed_export_deliveries AS d
 SET lease=v.lease,attempts=d.attempts+1,next_attempt_at=now()+interval '1 minute'
 FROM unnest($1::uuid[],$2::uuid[]) AS v(id,lease)
 WHERE d.id=v.id`, deliveryIDs, leases); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return deliveries, nil
}

func (w *Worker) send(ctx context.Context, d *delivery, creds map[string][]byte) string {
	if w.Egress == nil {
		return "egress_unavailable"
	}
	target, err := w.Egress.ValidateEndpoint(d.destination)
	if err != nil {
		return "destination_refused"
	}
	body, err := json.Marshal(struct {
		Version int             `json:"version"`
		ID      string          `json:"id"`
		Stream  string          `json:"stream"`
		At      time.Time       `json:"occurred_at"`
		Data    json.RawMessage `json:"data"`
	}{1, d.event, d.stream, d.created.UTC(), d.payload})
	if err != nil {
		return "invalid_event"
	}
	bounded, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(bounded, "POST", target.String(), bytes.NewReader(body))
	if err != nil {
		return "destination_refused"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", d.event)
	if d.credential != nil {
		if w.Keys == nil {
			return "credential_unavailable"
		}
		secret, ok := creds[*d.credential]
		if !ok {
			return "credential_unavailable"
		}
		egress.SignBody(req.Header, secret, body)
	}
	admitted, err := export.Admit(bounded, w.Pool, d.stream, d.sourceID, d.projectID, d.creatorID)
	if err != nil {
		return "evidence_unavailable"
	}
	if !admitted {
		return "evidence_ineligible"
	}
	w.clientOnce.Do(func() { w.client = w.Egress.Client(deliveryTimeout) })
	response, err := w.client.Do(req)
	if err != nil {
		return "delivery_unavailable"
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 2048))
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return ""
	}
	if response.StatusCode >= 500 {
		return "http_5xx"
	}
	return "http_refused"
}
