package kernel

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/routing"

	"github.com/tyk-swe/olp/internal/usage"
)

// defaultShadowInFlight bounds mirrored requests when the deployment names no
// bound of its own.
const defaultShadowInFlight = 16

// shadowing runs mirrored traffic in a pool of its own, apart from the
// inference admission pool, so a mirror never holds capacity a caller could
// use. A full pool drops the mirror rather than queueing it.
type shadowing struct {
	slots    chan struct{}
	mirrored atomic.Int64
	dropped  atomic.Int64
	running  sync.WaitGroup
	mu       sync.Mutex
	closed   bool
	ctx      context.Context
	cancel   context.CancelFunc
}

func newShadowing(capacity int) *shadowing {
	if capacity <= 0 {
		capacity = defaultShadowInFlight
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &shadowing{slots: make(chan struct{}, capacity), ctx: ctx, cancel: cancel}
}

// ShadowCounts reports the shadow requests started and those dropped because
// the shadow pool was full.
func (s *Services) ShadowCounts() (mirrored, dropped int64) {
	return s.shadows.mirrored.Load(), s.shadows.dropped.Load()
}

// DrainShadows stops mirror intake and waits for accounting and cap settlement.
// Mirrors still running at the shutdown deadline are cancelled.
func (s *Services) DrainShadows(ctx context.Context) error {
	s.shadows.mu.Lock()
	s.shadows.closed = true
	s.shadows.mu.Unlock()
	defer s.shadows.cancel()
	done := make(chan struct{})
	go func() {
		s.shadows.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// mirrorable reports whether a request may be mirrored: stateless generation,
// embeddings and rerank, whose repetition at another target has no effect a
// caller could observe. Stateful Responses, pinned resources, files,
// batches, realtime and media never are.
func (x *Call) mirrorable() bool {
	if !x.mirrors || x.fixed || x.unary != nil || x.generation.parsed == nil {
		return false
	}
	switch x.request.family.Operation() {
	case operationGeneration, "embeddings", "rerank":
		return true
	}
	return false
}

// mirrorSeed is the seed shadow targets are sampled against: the request's
// durable identity, so the decision is stable for the request and uniform
// across requests. It is nil unless the route has a shadow target, which
// keeps the sampling out of every other request.
func (x *Call) mirrorSeed() []byte {
	if x.Route == nil || !x.Route.Shadowed() || !x.mirrorable() {
		return nil
	}
	return []byte(x.request.accountingID())
}

// mirror sends the request to each shadow target its plan sampled, once the
// caller has its response. Each mirror is a request of its own: a fresh
// identity that names the caller's request as its parent, its own deadline and
// attempt, and accounting to the route rather than to the caller's key.
func (s *Inference) mirror(x *Call) {
	if len(x.shadows) == 0 || !x.mirrorable() {
		return
	}
	s.shadows.mu.Lock()
	defer s.shadows.mu.Unlock()
	if s.shadows.closed {
		s.shadows.dropped.Add(int64(len(x.shadows)))
		return
	}
	for _, attempt := range x.shadows {
		select {
		case s.shadows.slots <- struct{}{}:
		default:
			s.shadows.dropped.Add(1)
			continue
		}
		s.shadows.mirrored.Add(1)
		s.shadows.running.Add(1)
		go func() {
			defer func() {
				<-s.shadows.slots
				s.shadows.running.Done()
			}()
			defer panics.Recover(s.Log, "shadow", func(error) {})
			s.runShadow(x, attempt)
		}()
	}
}

// runShadow serves one mirror. It shares the caller's parsed request, which is
// no longer written once the caller's response is complete; everything the
// attempt prepares from it is built afresh.
func (s *Inference) runShadow(parent *Call, attempt routing.Attempt) {
	route := parent.Route
	x := newCall(s.entry.mintedRequest(parent.request.clientIP, parent.request.release), parent.request.family,
		callIdentity{actor: "system", keyID: parent.keyID, authority: parent.authority, attribution: parent.attribution},
		callLineage{origin: usage.OriginShadow, parent: parent.request.accountingID(), priority: routing.PriorityLow},
		callWork{
			prompt:        parent.prompt,
			ingress:       parent.ingress,
			mode:          parent.mode,
			primary:       route,
			callSemantics: callSemantics{semanticHeaders: parent.semanticHeaders.Clone(), semanticQuery: parent.semanticQuery},
			callPricing:   parent.callPricing,
			callBudget:    callBudget{allowance: 1, fixed: true},
			routeLeg:      routeLeg{affinity: parent.affinity, Route: route, policy: parent.policy, attempts: []routing.Attempt{attempt}, budget: 1},
			generation:    generationCall{parsed: parent.generation.parsed},
		})
	if x.generation.parsed.Stream {
		x.generation.emit = func([]byte) error {
			x.Delivered(s.Now())
			return nil
		}
	}
	ctx, cancel := x.RouteContext(s.shadows.ctx)
	defer cancel()
	defer s.settle.SettleAdmission(ctx, x)
	if e := s.bindGuardrails(ctx, x); e != nil {
		s.settle.Finish(x, &Outcome{Err: e}, e.Status)
		return
	}
	if e := s.entry.reserveSystemBudgets(ctx, x); e != nil {
		s.settle.Finish(x, &Outcome{Err: e}, e.Status)
		return
	}
	out := s.execute(ctx, x)
	status := 200
	if out.Err != nil {
		status = out.Err.Status
	}
	s.settle.Finish(x, out, status)
}
