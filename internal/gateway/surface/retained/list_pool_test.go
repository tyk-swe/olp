package retained

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundedPoolParallelismCapAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("runs concurrently up to worker cap", func(t *testing.T) {
		t.Parallel()
		const total = 40
		const capWorkers = 8
		var inFlight, maxInFlight, done atomic.Int64

		boundedPool(t.Context(), total, capWorkers, func(_ context.Context, _ int) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			inFlight.Add(-1)
			done.Add(1)
		})

		if done.Load() != total {
			t.Fatalf("completed %d items, want %d", done.Load(), total)
		}
		if maxInFlight.Load() < 2 {
			t.Fatalf("max in-flight = %d, expected parallel execution (>1)", maxInFlight.Load())
		}
		if maxInFlight.Load() > capWorkers {
			t.Fatalf("max in-flight = %d, exceeded worker cap %d", maxInFlight.Load(), capWorkers)
		}
	})

	t.Run("cancels remaining work immediately on error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var started atomic.Int64

		boundedPool(ctx, 200, 8, func(wctx context.Context, i int) {
			started.Add(1)
			if i == 0 {
				cancel()
				return
			}
			select {
			case <-wctx.Done():
			case <-time.After(2 * time.Second):
			}
		})

		if started.Load() >= 100 {
			t.Fatalf("started %d items after immediate cancel, expected early stop", started.Load())
		}
	})
}

func BenchmarkBoundedPoolFanout(b *testing.B) {
	const simulatedLatency = 2 * time.Millisecond
	for _, count := range []int{20, 100} {
		for _, workers := range []int{1, retainedListWorkers} {
			name := fmt.Sprintf("items=%d/workers=%d", count, workers)
			b.Run(name, func(b *testing.B) {
				for b.Loop() {
					boundedPool(b.Context(), count, workers, func(_ context.Context, _ int) {
						time.Sleep(simulatedLatency)
					})
				}
			})
		}
	}
}
