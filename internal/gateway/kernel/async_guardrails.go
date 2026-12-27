package kernel

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

// defaultAsyncGuardrailInFlight bounds background output_async evaluations when
// the deployment names no bound of its own.
const defaultAsyncGuardrailInFlight = 16

// asyncGuardrails runs output_async guardrail evaluations in a bounded pool
// apart from the inference admission pool so background auditing never blocks
// client response delivery or holds caller capacity. A full pool drops excess
// evaluations and records the drop count.
type asyncGuardrails struct {
	slots     chan struct{}
	evaluated atomic.Int64
	dropped   atomic.Int64
	running   sync.WaitGroup
	mu        sync.Mutex
	closed    bool
	ctx       context.Context
	cancel    context.CancelFunc
}

func newAsyncGuardrails(capacity int) *asyncGuardrails {
	if capacity <= 0 {
		capacity = defaultAsyncGuardrailInFlight
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &asyncGuardrails{slots: make(chan struct{}, capacity), ctx: ctx, cancel: cancel}
}

// AsyncGuardrailCounts reports background output_async evaluations started and
// those dropped because the worker pool was full or shutting down.
func (s *Services) AsyncGuardrailCounts() (evaluated, dropped int64) {
	return s.asyncGuards.evaluated.Load(), s.asyncGuards.dropped.Load()
}

// DrainAsyncGuardrails stops background output_async intake and waits for
// in-flight evaluations to finish recording their evidence. Evaluations still
// running at the shutdown deadline are cancelled.
func (s *Services) DrainAsyncGuardrails(ctx context.Context) error {
	s.asyncGuards.mu.Lock()
	s.asyncGuards.closed = true
	s.asyncGuards.mu.Unlock()
	defer s.asyncGuards.cancel()
	done := make(chan struct{})
	go func() {
		s.asyncGuards.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type asyncGuardrailJob struct {
	parent   *Run
	engine   *guardrails.Engine
	body     []byte
	doc      oif.Document
	segments []guardrails.Segment
	overflow bool
	captured bool
	masks    *guardrails.Masking
	input    []guardrails.Segment
}

// dispatchAsyncGuardrails schedules output_async evaluation on the bounded
// background pool after the caller's response has completed and admission
// slots have been released.
func (s *Inference) dispatchAsyncGuardrails(x *Run, out *Outcome) {
	if s.asyncGuards == nil || out == nil || out.Err != nil || out.Cancelled {
		return
	}
	engine := x.Accounting.guard.Engine
	if !engine.HasPhase(guardrail.OutputAsync) {
		return
	}
	segments, overflow, captured := x.Accounting.guard.AsyncOutput()
	var body []byte
	var doc oif.Document
	if !captured {
		if out.Completion == nil || (len(out.Completion.Body) == 0 && !out.Completion.Document.Valid()) {
			return
		}
		body = out.Completion.Body
		doc = out.Completion.Document
	}
	s.asyncGuards.mu.Lock()
	if s.asyncGuards.closed {
		s.asyncGuards.dropped.Add(1)
		s.asyncGuards.mu.Unlock()
		return
	}
	select {
	case s.asyncGuards.slots <- struct{}{}:
	default:
		s.asyncGuards.dropped.Add(1)
		s.asyncGuards.mu.Unlock()
		return
	}
	s.asyncGuards.evaluated.Add(1)
	s.asyncGuards.running.Add(1)
	s.asyncGuards.mu.Unlock()

	job := asyncGuardrailJob{
		parent:   x,
		engine:   engine,
		body:     body,
		doc:      doc,
		segments: segments,
		overflow: overflow,
		captured: captured,
		masks:    x.Accounting.guard.Masks(),
		input:    slices.Clone(x.Accounting.guard.Input),
	}
	go func() {
		defer func() {
			<-s.asyncGuards.slots
			s.asyncGuards.running.Done()
		}()
		defer panics.Recover(s.Log, "async_guardrail", func(error) {})
		s.runAsyncGuardrails(job)
	}()
}

func (s *Inference) runAsyncGuardrails(job asyncGuardrailJob) {
	parent := job.parent
	ctx := s.asyncGuards.ctx
	var slug string
	if parent.Plan.Leg.Route != nil {
		slug = parent.Plan.Leg.Route.Slug
	}
	var decisions []guardrail.Evidence
	if job.overflow {
		decisions = job.engine.AsyncOverflow().Decisions
	} else {
		segments, ok, overflow := job.resolveSegments()
		switch {
		case overflow:
			decisions = job.engine.AsyncOverflow().Decisions
		case !ok:
			unavailable, _ := job.engine.Unavailable(guardrail.OutputAsync)
			decisions = unavailable.Decisions
		default:
			eval := guardrails.Evaluation{
				RequestID:     parent.Identity.accountingID(),
				Route:         slug,
				Phase:         guardrail.OutputAsync,
				Segments:      slices.Concat(segments, guardrails.InputProvenance(job.input)),
				InternalModel: parent.lineage.internalModel,
			}
			res, _ := job.engine.Evaluate(ctx, eval, job.masks)
			decisions = res.Decisions
		}
	}
	if len(decisions) == 0 {
		return
	}
	origin := usage.OriginClassifier
	if parent.Caller.keyID == "" {
		origin = usage.OriginPlayground
	}
	child := newRun(
		s.entry.mintedRequest(parent.Identity.clientIP, parent.Identity.release),
		parent.Identity.family,
		parent.Caller,
		lineage{
			origin:        origin,
			parent:        parent.Identity.accountingID(),
			priority:      routing.PriorityLow,
			internalModel: true,
		},
		initialPlan{
			operation: "guardrail",
			mode:      parent.Input.mode,
			plan: RoutePlan{
				primary: parent.Plan.primary,
				Leg:     RouteLeg{Route: parent.Plan.Leg.Route},
			},
		},
	)
	child.Accounting.guard.Engine = job.engine
	child.Accounting.guard.Record(decisions)
	s.settle.Finish(child, &Outcome{}, http.StatusOK)
}

func (j asyncGuardrailJob) resolveSegments() (segments []guardrails.Segment, ok, overflow bool) {
	if j.captured {
		return j.segments, true, false
	}
	doc := j.doc
	if !doc.Valid() {
		if len(j.body) > guardrails.MaxContentBytes {
			return nil, false, true
		}
		var err error
		doc, err = oif.ParseJSON(j.body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: guardrails.MaxContentBytes})
		if err != nil {
			return nil, false, false
		}
	} else if doc.Len() > guardrails.MaxContentBytes {
		return nil, false, true
	}
	surface, err := guardrails.NativeSurface(doc, true)
	if err != nil {
		return nil, false, false
	}
	segments = slices.Clone(surface.Segments)
	if j.masks != nil {
		for i := range segments {
			segments[i].Text = j.masks.Restore(segments[i].Text)
		}
	}
	return segments, true, false
}
