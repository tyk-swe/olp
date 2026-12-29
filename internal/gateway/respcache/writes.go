package respcache

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
)

// Reserve capacity before copying the payload. No queue retains response
// buffers while a slow backend occupies every slot.
const maxConcurrentWrites = 8

type writePool struct {
	mu      sync.Mutex
	active  int
	closed  bool
	drained chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	log     *slog.Logger
	metrics *telemetry.BusinessMetrics
}

// WithBackgroundWrites creates a gateway-scoped service with a bounded
// asynchronous writer. Standalone users of New keep synchronous storage.
func (s *Service) WithBackgroundWrites(log *slog.Logger, metrics *telemetry.BusinessMetrics) *Service {
	if s == nil || s.backend == nil {
		return s
	}
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{backend: s.backend, writes: &writePool{ctx: ctx, cancel: cancel, drained: make(chan struct{}), log: log, metrics: metrics}}
}

func (p *writePool) submit(backend *cache.Store, c *State, metadata []byte) {
	p.mu.Lock()
	if p.closed || p.active >= maxConcurrentWrites {
		p.mu.Unlock()
		p.metrics.CacheWrite(c.route, 0, false, true)
		return
	}
	p.active++
	p.mu.Unlock()

	// Retain no request, lease, or mutable aliases. Metadata was encoded into
	// a fresh buffer by Store, before handing off the request's usage facts.
	job := State{ticket: c.ticket, controls: c.controls, policy: c.policy, route: c.route, size: c.size, vector: slices.Clone(c.vector), body: slices.Clone(c.body)}
	job.ticket.GenerationKeys = slices.Clone(c.ticket.GenerationKeys)
	job.ticket.GenerationValues = slices.Clone(c.ticket.GenerationValues)
	job.controls.TTL = ptr.Clone(c.controls.TTL)
	job.controls.MaxAge = ptr.Clone(c.controls.MaxAge)
	job.policy.Operations = slices.Clone(c.policy.Operations)
	job.policy.CountHitsAgainst = slices.Clone(c.policy.CountHitsAgainst)
	job.frames = make([][]byte, len(c.frames))
	for i, frame := range c.frames {
		job.frames[i] = slices.Clone(frame)
	}
	go func() {
		defer p.finish()
		defer panics.Recover(p.log, "response cache write", func(error) { p.metrics.CacheWrite(job.route, 0, true, false) })
		stored, failed := storeEntry(p.ctx, backend, &job, metadata)
		p.metrics.CacheWrite(job.route, stored, failed, false)
	}()
}

func (p *writePool) finish() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active--
	if p.closed && p.active == 0 {
		close(p.drained)
	}
}

// Drain closes write intake before waiting, cancelling outstanding writes
// when the shared shutdown deadline expires.
func (s *Service) Drain(ctx context.Context) error {
	if s == nil || s.writes == nil {
		return nil
	}
	p := s.writes
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		if p.active == 0 {
			close(p.drained)
		}
	}
	p.mu.Unlock()
	defer p.cancel()
	select {
	case <-p.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
