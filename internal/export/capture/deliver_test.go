package capture

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestDeliveryWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(nil, nil, "", nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		blocked := make(chan struct{})
		done := make(chan struct{})
		go func() {
			m.deliverLoop(ctx, deliverWorkers, func(_ context.Context, item queued) {
				if item.requestID == "slow" {
					<-blocked
				}
				m.delivered.Add(1)
			})
			close(done)
		}()
		for _, id := range []string{"slow", "fast", "next"} {
			if !m.enqueue(queued{at: time.Now(), requestID: id}, nil) {
				t.Fatal("unexpected queue drop")
			}
		}
		synctest.Wait()
		if m.delivered.Load() != 2 {
			t.Fatal("blocked delivery stalled other workers")
		}
		cancel()
		close(blocked)
		<-done
		if m.delivered.Load() != 3 || m.queued.Load() != 3 {
			t.Fatal("missing deliveries")
		}
		if m.enqueue(queued{at: time.Now()}, nil) || m.droppedByReason[dropStale].Load() != 1 {
			t.Fatal("late collector was not dropped")
		}
	})
}

func TestDeliveryWorkersShareDrainDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(nil, nil, "", nil, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		var started atomic.Int64
		go func() {
			m.deliverLoop(ctx, deliverWorkers, func(ctx context.Context, _ queued) {
				started.Add(1)
				<-ctx.Done()
			})
			close(done)
		}()
		for range queueSize {
			m.queue <- queued{}
		}
		synctest.Wait()
		if started.Load() != deliverWorkers {
			t.Fatal("pool exceeded or fell short of concurrency limit")
		}
		start := time.Now()
		cancel()
		<-done
		if elapsed := time.Since(start); elapsed != drainDeadline {
			t.Fatalf("drain took %v", elapsed)
		}
		if got := m.droppedByReason[dropStale].Load(); got != queueSize-deliverWorkers || len(m.queue) != 0 {
			t.Fatalf("stale=%d depth=%d", got, len(m.queue))
		}
	})
}

func BenchmarkCaptureDelivery(b *testing.B) {
	for _, workers := range []int{1, deliverWorkers} {
		b.Run(strconv.Itoa(workers), func(b *testing.B) {
			m := NewManager(nil, nil, "", nil, nil)
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				m.deliverLoop(ctx, workers, func(context.Context, queued) { time.Sleep(time.Millisecond) })
				close(done)
			}()
			b.ResetTimer()
			for range b.N {
				m.queue <- queued{}
			}
			cancel()
			<-done
		})
	}
}
