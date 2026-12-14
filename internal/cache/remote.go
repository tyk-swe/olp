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
	reconnectDelay = time.Second
	remotePoolSize = 8
)

// Remote connects lazily: losing an optional cache never prevents a gateway
// from starting. The native client reconnects after a connection is established.
type Remote struct {
	mu            sync.Mutex
	configuration coordination.Config

	clients  []*coordination.Client
	fastPool atomic.Pointer[[]*coordination.Client]
	next     atomic.Uint64
	retry    time.Time
	closed   bool
}

func NewRemote(url, ca string) (*Remote, error) {
	c, err := coordination.Configuration(url, ca, 2*time.Second)
	if err != nil {
		return nil, errors.New("invalid response cache connection configuration")
	}
	return &Remote{configuration: c}, nil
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

func (r *Remote) connection(ctx context.Context) (*coordination.Client, error) {
	if pool := r.fastPool.Load(); pool != nil && len(*pool) > 0 {
		clients := *pool
		idx := r.next.Add(1) % uint64(len(clients))
		return clients[idx], nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrUnavailable
	}
	if len(r.clients) == 0 {
		if time.Now().Before(r.retry) {
			return nil, ErrUnavailable
		}
		first, err := coordination.Open(ctx, r.configuration)
		if err != nil {
			r.retry = time.Now().Add(reconnectDelay)
			return nil, ErrUnavailable
		}
		pool := make([]*coordination.Client, 0, remotePoolSize)
		pool = append(pool, first)
		for len(pool) < remotePoolSize {
			extra, err := coordination.Open(ctx, r.configuration)
			if err != nil {
				break
			}
			pool = append(pool, extra)
		}
		r.clients = pool
		snapshot := pool
		r.fastPool.Store(&snapshot)
	}
	idx := r.next.Add(1) % uint64(len(r.clients))
	return r.clients[idx], nil
}

func (r *Remote) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.fastPool.Store(nil)
	for _, c := range r.clients {
		if c != nil {
			c.Close()
		}
	}
	r.clients = nil
}
