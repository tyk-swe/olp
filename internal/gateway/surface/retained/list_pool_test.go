package retained

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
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

func TestFanoutRetained(t *testing.T) {
	t.Parallel()

	t.Run("zero-error completion", func(t *testing.T) {
		t.Parallel()

		empty, err := fanoutRetained(t.Context(), 0, 4, func(_ context.Context, _ int) (int, bool, *fault.Error) {
			t.Fatal("callback must not run for total == 0")
			return 0, false, nil
		})
		if err != nil {
			t.Fatalf("unexpected error for empty fanout: %v", err)
		}
		if len(empty) != 0 {
			t.Fatalf("got %d results for empty fanout, want 0", len(empty))
		}

		const total = 16
		results, err := fanoutRetained(t.Context(), total, 4, func(_ context.Context, i int) (int, bool, *fault.Error) {
			return i * 10, false, nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(results) != total {
			t.Fatalf("got %d results, want %d", len(results), total)
		}
		for i, got := range results {
			if want := i * 10; got != want {
				t.Fatalf("results[%d] = %d, want %d", i, got, want)
			}
		}
	})

	t.Run("prefers first non-cancelled error over cancelled errors", func(t *testing.T) {
		t.Parallel()

		const total = 4
		cancelErr0 := fault.ServerError(http.StatusGatewayTimeout, "cancelled_0", "cancelled 0")
		primaryErr2 := fault.ServerError(http.StatusBadGateway, "primary_2", "primary 2")
		primaryErr3 := fault.ServerError(http.StatusServiceUnavailable, "primary_3", "primary 3")

		var entered atomic.Int64
		allEntered := make(chan struct{})

		results, err := fanoutRetained(t.Context(), total, total, func(_ context.Context, i int) (int, bool, *fault.Error) {
			if entered.Add(1) == total {
				close(allEntered)
			}
			<-allEntered
			switch i {
			case 0:
				return 100, true, cancelErr0
			case 1:
				return 101, false, nil
			case 2:
				return 102, false, primaryErr2
			default:
				return 103, false, primaryErr3
			}
		})
		if err != primaryErr2 {
			t.Fatalf("got error %v, want %v", err, primaryErr2)
		}
		if results[1] != 101 {
			t.Fatalf("results[1] = %d, want 101", results[1])
		}
	})

	t.Run("falls back to first cancelled error when all errors are cancelled", func(t *testing.T) {
		t.Parallel()

		const total = 3
		cancelErr1 := fault.ServerError(http.StatusGatewayTimeout, "cancelled_1", "cancelled 1")
		cancelErr2 := fault.ServerError(http.StatusGatewayTimeout, "cancelled_2", "cancelled 2")

		var entered atomic.Int64
		allEntered := make(chan struct{})

		results, err := fanoutRetained(t.Context(), total, total, func(_ context.Context, i int) (int, bool, *fault.Error) {
			if entered.Add(1) == total {
				close(allEntered)
			}
			<-allEntered
			switch i {
			case 0:
				return 10, false, nil
			case 1:
				return 20, true, cancelErr1
			default:
				return 30, true, cancelErr2
			}
		})
		if err != cancelErr1 {
			t.Fatalf("got error %v, want %v", err, cancelErr1)
		}
		if results[0] != 10 {
			t.Fatalf("results[0] = %d, want 10", results[0])
		}
	})

	t.Run("cancels remaining work on first error", func(t *testing.T) {
		t.Parallel()

		parentCtx := t.Context()
		primaryErr := fault.ServerError(http.StatusBadGateway, "primary", "primary failure")
		siblingCancelErr := fault.ServerError(http.StatusGatewayTimeout, "sibling_cancelled", "sibling cancelled")
		var started atomic.Int64

		_, err := fanoutRetained(parentCtx, 200, 8, func(wctx context.Context, i int) (int, bool, *fault.Error) {
			started.Add(1)
			if i == 0 {
				return i, false, primaryErr
			}
			select {
			case <-wctx.Done():
				return i, parentCtx.Err() == nil && wctx.Err() != nil, siblingCancelErr
			case <-time.After(2 * time.Second):
				return i, false, nil
			}
		})
		if err != primaryErr {
			t.Fatalf("got error %v, want %v", err, primaryErr)
		}
		if started.Load() >= 100 {
			t.Fatalf("started %d items after first error, expected early cancellation", started.Load())
		}
	})
}

func TestRetainedPageDeadline(t *testing.T) {
	t.Parallel()

	t.Run("zero reads returns parent context without deadline", func(t *testing.T) {
		t.Parallel()
		parent := t.Context()
		ctx, cancel := retainedPageDeadline(parent, 0, time.Second)
		defer cancel()

		if ctx != parent {
			t.Fatalf("expected parent context to be returned unchanged")
		}
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			t.Fatalf("expected no deadline for zero reads")
		}
	})

	t.Run("positive reads sets deadline from overall timeout", func(t *testing.T) {
		t.Parallel()
		parent := t.Context()
		overall := 5 * time.Second
		ctx, cancel := retainedPageDeadline(parent, 3, overall)
		defer cancel()

		deadline, hasDeadline := ctx.Deadline()
		if !hasDeadline {
			t.Fatalf("expected deadline for positive reads")
		}
		remaining := time.Until(deadline)
		if remaining < overall-time.Second || remaining > overall+time.Second {
			t.Fatalf("deadline offset = %v, want ~%v", remaining, overall)
		}
	})
}

func TestRetainedWorkerLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		workers int
		want    int
	}{
		{name: "zero falls back to default", workers: 0, want: retainedListWorkers},
		{name: "negative falls back to default", workers: -3, want: retainedListWorkers},
		{name: "positive overrides default", workers: 4, want: 4},
		{name: "above default preserved", workers: retainedListWorkers + 5, want: retainedListWorkers + 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := retainedWorkerLimit(tc.workers); got != tc.want {
				t.Fatalf("retainedWorkerLimit(%d) = %d, want %d", tc.workers, got, tc.want)
			}
		})
	}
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
