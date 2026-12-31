package code

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
)

const (
	refreshWaitTimeout    = 10 * time.Second
	refreshInitialBackoff = 200 * time.Millisecond
	refreshMaxBackoff     = 1600 * time.Millisecond
)

// The dispatch is part of the key because a vendor may place the same credential
// in a different header per endpoint, so waiters can only share an authorization
// that was built for their own endpoint.
type refreshKey struct {
	credentialID       string
	rejectedGeneration int64
	dispatch           codemode.Dispatch
}

type refreshFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	auth    codemode.Authorization
	ok      bool
}

type refreshCoordinator struct {
	mu      sync.Mutex
	flights map[refreshKey]*refreshFlight
	jitter  func(time.Duration) time.Duration
}

func (c *refreshCoordinator) wait(ctx context.Context, key refreshKey, probe func(context.Context) (codemode.Authorization, error)) (codemode.Authorization, bool) {
	if ctx.Err() != nil {
		return codemode.Authorization{}, false
	}

	c.mu.Lock()
	if c.flights == nil {
		c.flights = make(map[refreshKey]*refreshFlight)
	}
	flight, ok := c.flights[key]
	if !ok {
		pollCtx, cancel := context.WithCancel(context.Background())
		flight = &refreshFlight{
			done:    make(chan struct{}),
			cancel:  cancel,
			waiters: 1,
		}
		c.flights[key] = flight
		go c.poll(pollCtx, key, flight, probe)
	} else {
		flight.waiters++
	}
	c.mu.Unlock()

	select {
	case <-flight.done:
		return flight.auth, flight.ok
	case <-ctx.Done():
		c.leave(key, flight)
		return codemode.Authorization{}, false
	}
}

func (c *refreshCoordinator) leave(key refreshKey, flight *refreshFlight) {
	c.mu.Lock()
	if c.flights[key] == flight {
		flight.waiters--
		if flight.waiters == 0 {
			delete(c.flights, key)
			flight.cancel()
		}
	}
	c.mu.Unlock()
}

func (c *refreshCoordinator) poll(ctx context.Context, key refreshKey, flight *refreshFlight, probe func(context.Context) (codemode.Authorization, error)) {
	var (
		resolvedAuth codemode.Authorization
		resolved     bool
	)
	defer func() {
		c.mu.Lock()
		if resolved {
			flight.auth = resolvedAuth
			flight.ok = true
		}
		if c.flights[key] == flight {
			delete(c.flights, key)
		}
		flight.cancel()
		close(flight.done)
		c.mu.Unlock()
	}()

	backoff := refreshInitialBackoff
	for {
		// Later waiters keep the flight alive, so a stalled probe needs its
		// own deadline.
		probeCtx, cancel := context.WithTimeout(ctx, refreshWaitTimeout)
		auth, err := probe(probeCtx)
		cancel()
		if err == nil && auth.CredentialID == key.credentialID && auth.GrantGeneration > key.rejectedGeneration {
			resolvedAuth = auth
			resolved = true
			return
		}
		if ctx.Err() != nil {
			return
		}
		delay := backoff + c.jitterDuration(backoff)
		if err := sleepWithContext(ctx, delay); err != nil {
			return
		}
		backoff = min(backoff*2, refreshMaxBackoff)
	}
}

func (c *refreshCoordinator) jitterDuration(base time.Duration) time.Duration {
	if c.jitter != nil {
		return c.jitter(base)
	}
	span := base / 4
	if span <= 0 {
		return 0
	}
	return rand.N(span)
}
