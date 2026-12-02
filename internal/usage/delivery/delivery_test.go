package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/completeness"
)

type fakeLossCheckpoint struct {
	mu       sync.Mutex
	recorded []int64
	calls    atomic.Int64
	current  atomic.Int64
	maximum  atomic.Int64
	started  chan struct{}
	release  chan struct{}
	err      error
	delay    time.Duration
	once     sync.Once
}

func (f *fakeLossCheckpoint) run(d *Delivery) func(context.Context) error {
	return func(context.Context) error {
		f.calls.Add(1)
		now := f.current.Add(1)
		for {
			seen := f.maximum.Load()
			if now <= seen || f.maximum.CompareAndSwap(seen, now) {
				break
			}
		}
		defer f.current.Add(-1)
		f.mu.Lock()
		f.recorded = append(f.recorded, d.Snapshot().Dropped)
		f.mu.Unlock()
		if f.started != nil {
			f.once.Do(func() { close(f.started) })
		}
		if f.release != nil {
			<-f.release
		}
		if f.delay > 0 {
			time.Sleep(f.delay)
		}
		return f.err
	}
}

func (f *fakeLossCheckpoint) lastRecorded() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.recorded) == 0 {
		return -1
	}
	return f.recorded[len(f.recorded)-1]
}

func newTestDelivery(fake *fakeLossCheckpoint) *Delivery {
	d := NewDelivery(nil, "test", "", 1, &completeness.LossCounters{}, slog.New(slog.DiscardHandler))
	d.recordLoss = fake.run(d)
	return d
}

func rejectConcurrently(d *Delivery, losses int) {
	var wg sync.WaitGroup
	for i := range losses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.Reject(fmt.Sprintf("request-%d", i), errors.New("lost"))
		}()
	}
	wg.Wait()
}

func TestCheckpointLossCoalescesConcurrentLosses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const losses = 32
		fake := &fakeLossCheckpoint{started: make(chan struct{}), release: make(chan struct{})}
		d := newTestDelivery(fake)

		done := make(chan struct{})
		go func() {
			defer close(done)
			rejectConcurrently(d, losses)
		}()
		<-fake.started
		synctest.Wait()
		if got := d.Snapshot().Dropped; got != losses {
			t.Fatalf("got %d dropped losses counted, want %d", got, losses)
		}
		close(fake.release)
		<-done

		if got := fake.maximum.Load(); got != 1 {
			t.Fatalf("got %d concurrent loss checkpoints, want 1", got)
		}
		if got := fake.calls.Load(); got > 3 {
			t.Fatalf("got %d loss checkpoints for %d concurrent losses, want a coalesced few", got, losses)
		}
		if got := fake.lastRecorded(); got != losses {
			t.Fatalf("got last checkpoint covering %d dropped losses, want %d before the handlers completed", got, losses)
		}

		callsBefore := fake.calls.Load()
		d.Reject("request-after", errors.New("lost"))
		if got := fake.calls.Load(); got != callsBefore+1 {
			t.Fatalf("got %d loss checkpoints after one later loss, want %d", got, callsBefore+1)
		}
		if got := fake.lastRecorded(); got != losses+1 {
			t.Fatalf("got follow-up checkpoint covering %d dropped losses, want %d", got, losses+1)
		}
	})
}

func TestCheckpointLossCoalescesFailedCheckpoints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const losses = 16
		fake := &fakeLossCheckpoint{
			started: make(chan struct{}),
			release: make(chan struct{}),
			err:     errors.New("checkpoint unavailable"),
			delay:   20 * time.Millisecond,
		}
		d := newTestDelivery(fake)

		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			rejectConcurrently(d, losses)
		}()
		<-fake.started
		synctest.Wait()
		if got := d.Snapshot().Dropped; got != losses {
			t.Fatalf("got %d dropped losses counted, want %d", got, losses)
		}
		close(fake.release)
		<-done
		elapsed := time.Since(start)

		if got := fake.maximum.Load(); got != 1 {
			t.Fatalf("got %d concurrent failed loss checkpoints, want 1", got)
		}
		if got := fake.calls.Load(); got > 3 {
			t.Fatalf("got %d failed loss checkpoints for %d concurrent losses, want a coalesced few", got, losses)
		}
		if elapsed >= losses*20*time.Millisecond {
			t.Fatalf("got %d concurrent failed losses taking %s, want far less than one checkpoint wait each", losses, elapsed)
		}
	})
}

type fakePipelineWriter struct {
	mu           sync.Mutex
	doCalls      int
	pipelineLens []int
	written      []string
	failOnce     int
}

func (f *fakePipelineWriter) Do(_ context.Context, args ...string) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.doCalls++
	f.written = append(f.written, args[len(args)-1])
	return "1-0", nil
}

func (f *fakePipelineWriter) Pipeline(_ context.Context, commands ...[]string) ([]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pipelineLens = append(f.pipelineLens, len(commands))
	replies := make([]any, len(commands))
	for i, cmd := range commands {
		if f.failOnce > 0 && i == 0 {
			f.failOnce--
			replies[i] = errors.New("transient error")
			continue
		}
		f.written = append(f.written, cmd[len(cmd)-1])
		replies[i] = "1-0"
	}
	return replies, nil
}

func testUsageEvent(now time.Time) usage.Event {
	status := 200
	return usage.Event{
		Version:             usage.WireVersion,
		EventID:             ids.New(),
		RequestID:           ids.New(),
		RuntimeGenerationID: ids.New(),
		RouteSlug:           "gpt-4",
		Operation:           "generation",
		Surface:             "openai",
		ObservedAt:          now,
		RequestStartedAt:    now,
		RequestCompletedAt:  now,
		StatusCode:          &status,
	}
}

func TestRunWriterPipelinesReadyEventsUpToBatchLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const total = writerBatchLimit + 10
		d := NewDelivery(nil, "test", "", total, &completeness.LossCounters{}, slog.New(slog.DiscardHandler))
		now := time.Now().UTC()
		for range total {
			if err := d.Emit(testUsageEvent(now)); err != nil {
				t.Fatalf("Emit: %v", err)
			}
		}
		d.closeIntake()
		writer := &fakePipelineWriter{failOnce: 1}
		d.runWriter(t.Context(), writer, "olp:stream", slog.New(slog.DiscardHandler))
		if got := d.Snapshot().Persisted; got != total {
			t.Fatalf("persisted=%d, want %d", got, total)
		}
		if len(writer.written) != total {
			t.Fatalf("written=%d, want %d", len(writer.written), total)
		}
		if writer.doCalls != 0 {
			t.Fatalf("doCalls=%d, want 0 when pipelining batches", writer.doCalls)
		}
		if len(writer.pipelineLens) != 3 || writer.pipelineLens[0] != writerBatchLimit || writer.pipelineLens[1] != 1 || writer.pipelineLens[2] != 10 {
			t.Fatalf("unexpected pipeline batch sizes: %v", writer.pipelineLens)
		}
	})
}

func TestDeliveryCheckCachesHealthyVerdictAndFailsClosedOnLoss(t *testing.T) {
	t.Parallel()
	d := NewDelivery(nil, "test", "", 4, &completeness.LossCounters{}, slog.New(slog.DiscardHandler))
	d.started.Store(true)
	var calls int
	var fail error
	d.checkHealth = func(context.Context) error {
		calls++
		return fail
	}
	if err := d.Check(t.Context()); err != nil {
		t.Fatalf("first Check: %v", err)
	}
	if err := d.Check(t.Context()); err != nil {
		t.Fatalf("cached Check: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (cached healthy check)", calls)
	}
	fail = completeness.ErrIncompleteBudgetAccounting
	d.countLoss(&d.dropped, 1)
	if err := d.Check(t.Context()); !errors.Is(err, completeness.ErrIncompleteBudgetAccounting) {
		t.Fatalf("Check after local loss = %v, want ErrIncompleteBudgetAccounting", err)
	}
	if calls != 2 {
		t.Fatalf("calls after loss = %d, want 2", calls)
	}
}
