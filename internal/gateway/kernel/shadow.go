package kernel

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/tyk-swe/olp/internal/domain/protocols"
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
	return s.core.shadows.mirrored.Load(), s.core.shadows.dropped.Load()
}

// DrainShadows stops mirror intake and waits for accounting and cap settlement.
// Mirrors still running at the shutdown deadline are cancelled.
func (s *Services) DrainShadows(ctx context.Context) error {
	s.core.shadows.mu.Lock()
	s.core.shadows.closed = true
	s.core.shadows.mu.Unlock()
	defer s.core.shadows.cancel()
	done := make(chan struct{})
	go func() {
		s.core.shadows.running.Wait()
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
func (x *Run) mirrorable() bool {
	if !x.Plan.Budget.mirrors || x.Plan.Budget.fixed || x.model.unary != nil || x.model.generation.parsed == nil {
		return false
	}
	if protocols.HasReasoningHistory(x.model.requestDocument(), x.Identity.family) {
		return false
	}
	switch x.Identity.family.Operation() {
	case operationGeneration, "embeddings", "rerank":
		return true
	}
	return false
}

// mirrorSeed is the seed shadow targets are sampled against: the request's
// durable identity, so the decision is stable for the request and uniform
// across requests. It is nil unless the route has a shadow target, which
// keeps the sampling out of every other request.
func (x *Run) mirrorSeed() []byte {
	if x.Plan.Leg.Route == nil || !x.Plan.Leg.Route.Shadowed() || !x.mirrorable() {
		return nil
	}
	return []byte(x.Identity.accountingID())
}

// mirror sends the request to each shadow target its plan sampled, once the
// caller has its response. Each mirror is a request of its own: a fresh
// identity that names the caller's request as its parent, its own deadline and
// attempt, and accounting to the route rather than to the caller's key.
func (s *Inference) mirror(x *Run) {
	if len(x.Plan.Leg.shadows) == 0 || !x.mirrorable() {
		return
	}
	s.core.shadows.mu.Lock()
	defer s.core.shadows.mu.Unlock()
	if s.core.shadows.closed {
		s.core.shadows.dropped.Add(int64(len(x.Plan.Leg.shadows)))
		return
	}
	for _, attempt := range x.Plan.Leg.shadows {
		select {
		case s.core.shadows.slots <- struct{}{}:
		default:
			s.core.shadows.dropped.Add(1)
			continue
		}
		s.core.shadows.mirrored.Add(1)
		s.core.shadows.running.Add(1)
		go func() {
			defer func() {
				<-s.core.shadows.slots
				s.core.shadows.running.Done()
			}()
			defer panics.Recover(s.Log, "shadow", func(error) {})
			s.runShadow(x, attempt)
		}()
	}
}

// runShadow serves one mirror. It shares the caller's parsed request, which is
// no longer written once the caller's response is complete; everything the
// attempt prepares from it is built afresh.
func (s *Inference) runShadow(parent *Run, attempt routing.Attempt) {
	route := parent.Plan.Leg.Route
	x := newRun(s.core.entry.mintedRequest(parent.Identity.clientIP, parent.Identity.release), parent.Identity.family,
		Principal{actor: "system", keyID: parent.Caller.keyID, authority: parent.Caller.authority, attribution: parent.Caller.attribution},
		lineage{origin: usage.OriginShadow, parent: parent.Identity.accountingID(), priority: routing.PriorityLow},
		initialPlan{
			ingress: parent.Identity.ingress, mode: parent.Input.mode, pricing: parent.Pricing,
			semantics: semantics{semanticHeaders: parent.Input.semantics.semanticHeaders.Clone(), semanticQuery: parent.Input.semantics.semanticQuery},
			plan: RoutePlan{primary: route, Budget: attemptBudget{allowance: 1, fixed: true},
				Leg: RouteLeg{affinity: parent.Plan.Leg.affinity, Route: route, policy: parent.Plan.Leg.policy, attempts: []routing.Attempt{attempt}, budget: 1}},
			model: modelInput{prompt: parent.model.prompt, generation: generationCall{parsed: parent.model.generation.parsed}},
		})
	if x.model.generation.parsed.Stream {
		x.model.generation.emit = func([]byte) error {
			x.Delivered(s.Now())
			return nil
		}
	}
	ctx, cancel := x.RouteContext(s.core.shadows.ctx)
	defer cancel()
	defer s.core.settle.SettleAdmission(ctx, x)
	if e := s.bindGuardrails(ctx, x); e != nil {
		s.core.settle.Finish(x, &Outcome{Err: e}, e.Status)
		return
	}
	if e := s.core.entry.reserveSystemBudgets(ctx, x); e != nil {
		s.core.settle.Finish(x, &Outcome{Err: e}, e.Status)
		return
	}
	out := s.execute(ctx, x)
	status := 200
	if out.Err != nil {
		status = out.Err.Status
	}
	s.core.settle.Finish(x, out, status)
}
