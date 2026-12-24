package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/platform/coordination"
)

type fakeRemoteClient struct {
	id     int
	doHits atomic.Int64
	closed atomic.Int64
}

func (f *fakeRemoteClient) Do(_ context.Context, _ ...string) (any, error) {
	f.doHits.Add(1)
	return "OK", nil
}

func (f *fakeRemoteClient) Search(_ context.Context, _ ...string) ([]coordination.SearchDocument, error) {
	f.doHits.Add(1)
	return []coordination.SearchDocument{{Key: "doc"}}, nil
}

func (f *fakeRemoteClient) Close() {
	f.closed.Add(1)
}

func newTestRemote(open func(context.Context, coordination.Config) (remoteClient, error)) *Remote {
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	return &Remote{
		open:        open,
		dialTimeout: remoteDialTimeout,
		retryDelay:  reconnectDelay,
		lifeCtx:     lifeCtx,
		lifeCancel:  lifeCancel,
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestRemoteCallerTimeoutDuringSlowDial(t *testing.T) {
	dialStarted := make(chan struct{})
	releaseDial := make(chan struct{})
	var dialCalls atomic.Int32

	r := newTestRemote(func(ctx context.Context, _ coordination.Config) (remoteClient, error) {
		n := dialCalls.Add(1)
		if n == 1 {
			close(dialStarted)
			select {
			case <-releaseDial:
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &fakeRemoteClient{id: int(n)}, nil
	})
	defer r.Close()

	// Simulate an unbounded HTTP purge initiating the slow 2s dial.
	purgeDone := make(chan error, 1)
	go func() {
		_, err := r.Do(context.Background(), "SET", "k", "v")
		purgeDone <- err
	}()
	<-dialStarted

	// Concurrent inference callers with a 100ms deadline must fail open promptly
	// rather than blocking behind the in-flight 2s dial.
	const callers = 4
	var wg sync.WaitGroup
	errs := make([]error, callers)
	elapsed := make([]time.Duration, callers)
	wg.Add(callers)
	for i := range callers {
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := r.Do(ctx, "GET", "k")
			elapsed[idx] = time.Since(start)
			errs[idx] = err
		}(i)
	}
	wg.Wait()

	for i := range callers {
		if !errors.Is(errs[i], ErrUnavailable) {
			t.Fatalf("caller %d: got err=%v, want ErrUnavailable", i, errs[i])
		}
		if elapsed[i] >= 500*time.Millisecond {
			t.Fatalf("caller %d blocked for %v while dial was in flight, want ~100ms", i, elapsed[i])
		}
	}

	// Unblock the dial and confirm the unbounded caller succeeds.
	close(releaseDial)
	if err := <-purgeDone; err != nil {
		t.Fatalf("unbounded caller failed after dial completed: %v", err)
	}
	if got := dialCalls.Load(); got < 1 {
		t.Fatalf("expected at least 1 dial call, got %d", got)
	}
}

func TestRemoteFullPoolRefillAfterEarlyCallerTimeout(t *testing.T) {
	dialStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var dialCount atomic.Int32

	r := newTestRemote(func(ctx context.Context, _ coordination.Config) (remoteClient, error) {
		n := dialCount.Add(1)
		if n == 1 {
			close(dialStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &fakeRemoteClient{id: int(n)}, nil
	})
	defer r.Close()

	// Initiating caller times out before the first dial completes.
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	_, err := r.Do(ctx, "GET", "k")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got err=%v, want ErrUnavailable", err)
	}
	<-dialStarted

	// Release the dial; because it runs on Remote's lifecycle context, it must
	// still complete and asynchronously populate all remotePoolSize clients.
	close(releaseFirst)

	waitForCondition(t, time.Second, func() bool {
		pool := r.fastPool.Load()
		return pool != nil && len(*pool) == remotePoolSize
	}, "expected fastPool to refill to remotePoolSize after early caller timeout")

	if got := dialCount.Load(); got != remotePoolSize {
		t.Fatalf("dialCount=%d, want %d", got, remotePoolSize)
	}
}

func TestRemoteReconnectBackoffOnFailure(t *testing.T) {
	var dialCount atomic.Int32
	var shouldSucceed atomic.Bool

	r := newTestRemote(func(_ context.Context, _ coordination.Config) (remoteClient, error) {
		n := dialCount.Add(1)
		if !shouldSucceed.Load() {
			return nil, errors.New("connection refused")
		}
		return &fakeRemoteClient{id: int(n)}, nil
	})
	r.retryDelay = 40 * time.Millisecond
	defer r.Close()

	if _, err := r.Do(context.Background(), "PING"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("first call: got err=%v, want ErrUnavailable", err)
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("dialCount after first failure = %d, want 1", got)
	}

	// Immediate retry within backoff window must not dial again.
	for range 5 {
		if _, err := r.Do(context.Background(), "PING"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("backoff call: got err=%v, want ErrUnavailable", err)
		}
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("dialCount during backoff = %d, want 1", got)
	}

	// Wait for backoff to expire, allow dials to succeed, and verify recovery.
	shouldSucceed.Store(true)
	time.Sleep(50 * time.Millisecond)

	if _, err := r.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("call after backoff failed: %v", err)
	}
	waitForCondition(t, time.Second, func() bool {
		pool := r.fastPool.Load()
		return pool != nil && len(*pool) == remotePoolSize
	}, "expected full pool after recovery")
}

func TestRemotePartialRefillRetriesAfterBackoff(t *testing.T) {
	var dialCount atomic.Int32
	var allowAll atomic.Bool

	r := newTestRemote(func(_ context.Context, _ coordination.Config) (remoteClient, error) {
		n := dialCount.Add(1)
		// First dial succeeds; during first refill only 2 of 7 succeed.
		if !allowAll.Load() && n > 3 {
			return nil, errors.New("temporary dial failure")
		}
		return &fakeRemoteClient{id: int(n)}, nil
	})
	r.retryDelay = 40 * time.Millisecond
	defer r.Close()

	if _, err := r.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("initial Do failed: %v", err)
	}

	// Wait for initial partial refill to complete (3 clients total, refill inactive).
	waitForCondition(t, time.Second, func() bool {
		pool := r.fastPool.Load()
		return pool != nil && len(*pool) == 3 && !r.refillActive.Load()
	}, "expected partial pool of 3 clients after first refill")

	// Calls during backoff should still serve from the 3 clients without refilling.
	dialsBeforeBackoff := dialCount.Load()
	if _, err := r.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("Do during refill backoff failed: %v", err)
	}
	if got := dialCount.Load(); got != dialsBeforeBackoff {
		t.Fatalf("unexpected dial during refill backoff: before=%d after=%d", dialsBeforeBackoff, got)
	}

	// After backoff, subsequent calls must trigger another refill to reach remotePoolSize.
	allowAll.Store(true)
	time.Sleep(50 * time.Millisecond)
	if _, err := r.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("Do after refill backoff failed: %v", err)
	}

	waitForCondition(t, time.Second, func() bool {
		pool := r.fastPool.Load()
		return pool != nil && len(*pool) == remotePoolSize
	}, "expected pool to reach remotePoolSize after second refill")
}

func TestRemoteCloseDuringActiveInitialDial(t *testing.T) {
	dialStarted := make(chan struct{})
	releaseLate := make(chan struct{})
	var ctxCanceled atomic.Bool
	lateClient := &fakeRemoteClient{id: 1}

	r := newTestRemote(func(ctx context.Context, _ coordination.Config) (remoteClient, error) {
		close(dialStarted)
		<-ctx.Done()
		ctxCanceled.Store(true)
		<-releaseLate
		// Simulate a client that arrived just as Close ran.
		return lateClient, nil
	})

	callerDone := make(chan error, 1)
	go func() {
		_, err := r.Do(context.Background(), "PING")
		callerDone <- err
	}()
	<-dialStarted

	r.Close()

	waitForCondition(t, time.Second, ctxCanceled.Load, "expected Close to cancel initial dial lifecycle context")
	close(releaseLate)

	if err := <-callerDone; !errors.Is(err, ErrUnavailable) {
		t.Fatalf("waiting caller after Close: got err=%v, want ErrUnavailable", err)
	}
	waitForCondition(t, time.Second, func() bool {
		return lateClient.closed.Load() == 1
	}, "expected late-arriving initial client to be closed")
}

func TestRemoteCloseDuringActiveRefill(t *testing.T) {
	refillStarted := make(chan struct{}, remotePoolSize)
	releaseRefill := make(chan struct{})

	var mu sync.Mutex
	var created []*fakeRemoteClient
	var dialCount atomic.Int32

	r := newTestRemote(func(ctx context.Context, _ coordination.Config) (remoteClient, error) {
		n := dialCount.Add(1)
		c := &fakeRemoteClient{id: int(n)}
		mu.Lock()
		created = append(created, c)
		mu.Unlock()
		if n == 1 {
			return c, nil
		}
		refillStarted <- struct{}{}
		<-ctx.Done()
		<-releaseRefill
		// Return the late-arriving client even after cancellation to verify cleanup.
		return c, nil
	})

	if _, err := r.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("initial Do failed: %v", err)
	}

	// Wait until all 7 refill goroutines have entered dial.
	for range remotePoolSize - 1 {
		<-refillStarted
	}

	r.Close()
	close(releaseRefill)

	waitForCondition(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		if len(created) != remotePoolSize {
			return false
		}
		for _, c := range created {
			if c.closed.Load() != 1 {
				return false
			}
		}
		return true
	}, "expected all initial and late-arriving refill clients to be closed")

	if _, err := r.Do(context.Background(), "PING"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Do after Close: got err=%v, want ErrUnavailable", err)
	}
}

func TestRemoteRoundRobinAndSearch(t *testing.T) {
	var mu sync.Mutex
	var clients []*fakeRemoteClient
	var dialCount atomic.Int32

	r := newTestRemote(func(_ context.Context, _ coordination.Config) (remoteClient, error) {
		n := dialCount.Add(1)
		c := &fakeRemoteClient{id: int(n)}
		mu.Lock()
		clients = append(clients, c)
		mu.Unlock()
		return c, nil
	})
	defer r.Close()

	if _, err := r.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("initial Do failed: %v", err)
	}
	waitForCondition(t, time.Second, func() bool {
		pool := r.fastPool.Load()
		return pool != nil && len(*pool) == remotePoolSize
	}, "expected full pool")

	for range remotePoolSize * 2 {
		if _, err := r.Do(context.Background(), "PING"); err != nil {
			t.Fatalf("Do failed: %v", err)
		}
		docs, err := r.Search(context.Background(), "idx", "*")
		if err != nil || len(docs) != 1 {
			t.Fatalf("Search failed: docs=%v err=%v", docs, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, c := range clients {
		if c.doHits.Load() == 0 {
			t.Fatalf("client %d received 0 hits, expected round-robin distribution", c.id)
		}
	}
}

func BenchmarkRemoteConcurrentCallerDuringSlowDial(b *testing.B) {
	dialStarted := make(chan struct{})
	releaseDial := make(chan struct{})
	var once sync.Once

	r := newTestRemote(func(ctx context.Context, _ coordination.Config) (remoteClient, error) {
		once.Do(func() { close(dialStarted) })
		select {
		case <-releaseDial:
			return &fakeRemoteClient{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	r.dialTimeout = time.Minute
	defer func() {
		close(releaseDial)
		r.Close()
	}()

	go func() {
		_, _ = r.Do(context.Background(), "PING")
	}()
	<-dialStarted

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			_, _ = r.Do(ctx, "GET", "k")
			cancel()
		}
	})
}

func BenchmarkRemoteFastPool(b *testing.B) {
	r := newTestRemote(func(_ context.Context, _ coordination.Config) (remoteClient, error) {
		return &fakeRemoteClient{}, nil
	})
	defer r.Close()

	if _, err := r.Do(context.Background(), "PING"); err != nil {
		b.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if pool := r.fastPool.Load(); pool != nil && len(*pool) == remotePoolSize {
			break
		}
		time.Sleep(time.Millisecond)
	}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		ctx := context.Background()
		for pb.Next() {
			if _, err := r.Do(ctx, "GET", "k"); err != nil {
				b.Error(err)
			}
		}
	})
}
