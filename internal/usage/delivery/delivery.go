package delivery

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/completeness"
)

// Delivery is the bounded handoff between a finished request and durable
// delivery. Emitting never blocks and never fails a request: an overflow is
// counted, timestamped, and later reported as a gap, because accounting that
// silently forgets what it dropped is worse than accounting that admits it.
const budgetHealthCacheTTL = 500 * time.Millisecond

type checkCall struct {
	done chan struct{}
	err  error
}

type Delivery struct {
	pool     *pgxpool.Pool
	instance string
	region   string
	counters *completeness.LossCounters
	log      *slog.Logger

	recordLoss  func(ctx context.Context) error
	checkHealth func(ctx context.Context) error

	lossGeneration    atomic.Uint64
	checkpointMu      sync.Mutex
	checkpointRunning chan struct{}
	checkpointCovered uint64

	started       atomic.Bool
	healthyUntil  atomic.Int64
	checkMu       sync.Mutex
	checkInFlight *checkCall

	events chan usage.Event

	// intake guards the transition from open to closed. A reader is one
	// in-flight enqueue; the writer closes the channel, so the lock is what
	// makes "send on a closed channel" impossible without making enqueue block
	// on a slow drain.
	intake sync.RWMutex
	closed bool

	processEpoch string
	startedAt    time.Time

	accepted    atomic.Int64
	persisted   atomic.Int64
	dropped     atomic.Int64
	abandoned   atomic.Int64
	retrying    atomic.Bool
	unclean     atomic.Bool
	firstLossMS atomic.Int64
	lastLossMS  atomic.Int64
}

func NewDelivery(pool *pgxpool.Pool, instance, region string, capacity int, counters *completeness.LossCounters, log *slog.Logger) *Delivery {
	d := &Delivery{
		pool: pool, instance: instance, region: region, counters: counters, log: log,
		events:       make(chan usage.Event, max(capacity, 1)),
		processEpoch: ids.New(),
		startedAt:    time.Now().UTC(),
	}
	d.recordLoss = func(ctx context.Context) error {
		return completeness.RecordBudgetLoss(ctx, d.pool, d, d.instance, d.counters)
	}
	return d
}

func (d *Delivery) Emit(event usage.Event) error {
	if _, err := usage.Validate(&event); err != nil {
		d.Reject(event.RequestID, err)
		return err
	}
	if err := d.enqueue(event); err != nil {
		d.checkpointLoss(event.RequestID)
		d.log.Warn("usage event not queued", "request_id", event.RequestID, "error", err.Error())
		return err
	}
	return nil
}

func (d *Delivery) Reject(requestID string, cause error) {
	d.countLoss(&d.dropped, 1)
	d.checkpointLoss(requestID)
	d.log.Warn("usage event dropped", "request_id", requestID, "error", cause.Error())
}

func (d *Delivery) checkpointLoss(requestID string) {
	generation := d.lossGeneration.Add(1)
	for {
		d.checkpointMu.Lock()
		if d.checkpointCovered >= generation {
			d.checkpointMu.Unlock()
			return
		}
		if d.checkpointRunning != nil {
			running := d.checkpointRunning
			d.checkpointMu.Unlock()
			<-running
			continue
		}
		running := make(chan struct{})
		d.checkpointRunning = running
		covered := d.lossGeneration.Load()
		d.checkpointMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := d.recordLoss(ctx)
		cancel()

		d.checkpointMu.Lock()
		d.checkpointCovered = max(d.checkpointCovered, covered)
		d.checkpointRunning = nil
		close(running)
		d.checkpointMu.Unlock()
		if err != nil {
			d.log.Error("accounting loss checkpoint failed", "request_id", requestID, "error", err)
		}
		return
	}
}

func (d *Delivery) Check(ctx context.Context) error {
	if d.dropped.Load() > 0 || d.abandoned.Load() > 0 || d.retrying.Load() {
		d.healthyUntil.Store(0)
		return d.runHealthCheck(ctx)
	}
	if d.started.Load() && time.Now().UnixNano() < d.healthyUntil.Load() {
		return nil
	}
	d.checkMu.Lock()
	if d.started.Load() && d.dropped.Load() == 0 && d.abandoned.Load() == 0 && !d.retrying.Load() && time.Now().UnixNano() < d.healthyUntil.Load() {
		d.checkMu.Unlock()
		return nil
	}
	if d.checkInFlight != nil {
		call := d.checkInFlight
		d.checkMu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	call := &checkCall{done: make(chan struct{})}
	d.checkInFlight = call
	d.checkMu.Unlock()

	err := d.runHealthCheck(ctx)
	if err == nil && d.started.Load() && d.dropped.Load() == 0 && d.abandoned.Load() == 0 && !d.retrying.Load() {
		d.healthyUntil.Store(time.Now().Add(budgetHealthCacheTTL).UnixNano())
	} else {
		d.healthyUntil.Store(0)
	}

	call.err = err
	d.checkMu.Lock()
	d.checkInFlight = nil
	close(call.done)
	d.checkMu.Unlock()
	return err
}

func (d *Delivery) runHealthCheck(ctx context.Context) error {
	if d.checkHealth != nil {
		return d.checkHealth(ctx)
	}
	return completeness.CheckBudgetAccounting(ctx, d.pool, d)
}

type DeliveryRun struct {
	delivery   *Delivery
	writerDone <-chan struct{}
	reportDone <-chan struct{}
	stop       context.CancelFunc
}

func (d *Delivery) Start(ctx context.Context, client StreamWriter, stream string) (*DeliveryRun, error) {
	if _, err := completeness.CheckpointEpoch(ctx, d.pool, d.instance, d.Snapshot(), false); err != nil {
		return nil, err
	}
	d.healthyUntil.Store(0)
	d.started.Store(true)
	d.log.Info("request metadata gateway registered", "gateway_instance", d.instance)
	running, stop := context.WithCancel(context.WithoutCancel(ctx))
	writerDone, reportDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(writerDone)
		d.runWriter(running, client, stream, d.log)
	}()
	go func() {
		defer close(reportDone)
		completeness.RunLossReporter(running, d.pool, d, d.instance, d.counters, d.log)
	}()
	return &DeliveryRun{delivery: d, writerDone: writerDone, reportDone: reportDone, stop: stop}, nil
}

func (r *DeliveryRun) Drain(ctx context.Context) error {
	r.delivery.closeIntake()
	select {
	case <-r.writerDone:
	case <-ctx.Done():
		r.stop()
		return ctx.Err()
	}
	r.stop()
	select {
	case <-r.reportDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
