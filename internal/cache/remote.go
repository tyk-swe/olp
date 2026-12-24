package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/platform/coordination"
)

// reconnectDelay backs off reconnect attempts so a down cache does not spin.
const (
	reconnectDelay    = time.Second
	remoteDialTimeout = 2 * time.Second
	remotePoolSize    = 8
)

type remoteClient interface {
	Do(context.Context, ...string) (any, error)
	Search(context.Context, ...string) ([]coordination.SearchDocument, error)
	Close()
}

var _ remoteClient = (*coordination.Client)(nil)

func openCoordinationClient(ctx context.Context, cfg coordination.Config) (remoteClient, error) {
	c, err := coordination.Open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Remote connects lazily: losing an optional cache never prevents a gateway
// from starting. The native client reconnects after a connection is established.
type Remote struct {
	mu            sync.Mutex
	configuration coordination.Config
	open          func(context.Context, coordination.Config) (remoteClient, error)
	dialTimeout   time.Duration
	retryDelay    time.Duration

	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	clients      []remoteClient
	fastPool     atomic.Pointer[[]remoteClient]
	next         atomic.Uint64
	retry        time.Time
	dialing      chan struct{}
	refilling    bool
	refillActive atomic.Bool
	refillAt     time.Time
	closed       bool
}

func NewRemote(url, ca string) (*Remote, error) {
	c, err := coordination.Configuration(url, ca, remoteDialTimeout)
	if err != nil {
		return nil, errors.New("invalid response cache connection configuration")
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	return &Remote{
		configuration: c,
		open:          openCoordinationClient,
		dialTimeout:   remoteDialTimeout,
		retryDelay:    reconnectDelay,
		lifeCtx:       lifeCtx,
		lifeCancel:    lifeCancel,
	}, nil
}

func (r *Remote) Do(ctx context.Context, args ...string) (any, error) {
	c, err := r.connection(ctx)
	if err != nil {
		return nil, err
	}
	return c.Do(ctx, args...)
}

func (r *Remote) Search(ctx context.Context, args ...string) ([]coordination.SearchDocument, error) {
	c, err := r.connection(ctx)
	if err != nil {
		return nil, err
	}
	return c.Search(ctx, args...)
}

func (r *Remote) connection(ctx context.Context) (remoteClient, error) {
	if pool := r.fastPool.Load(); pool != nil && len(*pool) > 0 {
		clients := *pool
		if len(clients) < remotePoolSize && !r.refillActive.Load() {
			r.maybeStartRefill()
		}
		idx := r.next.Add(1) % uint64(len(clients))
		return clients[idx], nil
	}
	if err := ctx.Err(); err != nil {
		return nil, ErrUnavailable
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrUnavailable
	}
	if len(r.clients) > 0 {
		clients := r.clients
		r.mu.Unlock()
		idx := r.next.Add(1) % uint64(len(clients))
		return clients[idx], nil
	}
	wait := r.dialing
	if wait == nil {
		if time.Now().Before(r.retry) {
			r.mu.Unlock()
			return nil, ErrUnavailable
		}
		r.ensureLifecycleLocked()
		wait = make(chan struct{})
		r.dialing = wait
		go r.dialInitial(r.lifeCtx, wait)
	}
	r.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ErrUnavailable
	case <-wait:
	}

	if pool := r.fastPool.Load(); pool != nil && len(*pool) > 0 {
		clients := *pool
		idx := r.next.Add(1) % uint64(len(clients))
		return clients[idx], nil
	}
	return nil, ErrUnavailable
}

func (r *Remote) dialInitial(lifeCtx context.Context, done chan struct{}) {
	dialCtx, cancel := context.WithTimeout(lifeCtx, r.effectiveDialTimeout())
	defer cancel()

	first, err := r.dialClient(dialCtx)

	r.mu.Lock()
	defer func() {
		if r.dialing == done {
			r.dialing = nil
		}
		r.mu.Unlock()
		close(done)
	}()

	if err != nil {
		if !r.closed {
			r.retry = time.Now().Add(r.effectiveRetryDelay())
		}
		return
	}
	if r.closed {
		first.Close()
		return
	}

	pool := []remoteClient{first}
	r.clients = pool
	snapshot := pool
	r.fastPool.Store(&snapshot)

	if len(r.clients) < remotePoolSize && !r.refilling {
		r.refilling = true
		r.refillActive.Store(true)
		go r.refillPool(r.lifeCtx, remotePoolSize-len(r.clients))
	}
}

func (r *Remote) maybeStartRefill() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.refilling || len(r.clients) == 0 || len(r.clients) >= remotePoolSize {
		return
	}
	if time.Now().Before(r.refillAt) {
		return
	}
	r.ensureLifecycleLocked()
	r.refilling = true
	r.refillActive.Store(true)
	go r.refillPool(r.lifeCtx, remotePoolSize-len(r.clients))
}

func (r *Remote) refillPool(lifeCtx context.Context, needed int) {
	dialCtx, cancel := context.WithTimeout(lifeCtx, r.effectiveDialTimeout())
	defer cancel()

	results := make([]remoteClient, needed)
	var wg sync.WaitGroup
	wg.Add(needed)
	for i := range needed {
		go func(idx int) {
			defer wg.Done()
			c, err := r.dialClient(dialCtx)
			if err == nil && c != nil {
				results[idx] = c
			}
		}(i)
	}
	wg.Wait()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.refilling = false
	r.refillActive.Store(false)

	if r.closed {
		for _, c := range results {
			if c != nil {
				c.Close()
			}
		}
		return
	}

	pool := make([]remoteClient, 0, remotePoolSize)
	pool = append(pool, r.clients...)
	added := false
	for _, c := range results {
		if c == nil {
			continue
		}
		if len(pool) < remotePoolSize {
			pool = append(pool, c)
			added = true
		} else {
			c.Close()
		}
	}
	if added {
		r.clients = pool
		snapshot := pool
		r.fastPool.Store(&snapshot)
	}
	if len(r.clients) < remotePoolSize {
		r.refillAt = time.Now().Add(r.effectiveRetryDelay())
	} else {
		r.refillAt = time.Time{}
	}
}

func (r *Remote) dialClient(ctx context.Context) (remoteClient, error) {
	open := r.open
	if open == nil {
		open = openCoordinationClient
	}
	c, err := open(ctx, r.configuration)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, ErrUnavailable
	}
	return c, nil
}

func (r *Remote) effectiveDialTimeout() time.Duration {
	if r.dialTimeout > 0 {
		return r.dialTimeout
	}
	return remoteDialTimeout
}

func (r *Remote) effectiveRetryDelay() time.Duration {
	if r.retryDelay > 0 {
		return r.retryDelay
	}
	return reconnectDelay
}

func (r *Remote) ensureLifecycleLocked() {
	if r.lifeCtx == nil {
		r.lifeCtx, r.lifeCancel = context.WithCancel(context.Background())
	}
}

func (r *Remote) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.lifeCancel != nil {
		r.lifeCancel()
	}
	r.fastPool.Store(nil)
	for _, c := range r.clients {
		if c != nil {
			c.Close()
		}
	}
	r.clients = nil
}
