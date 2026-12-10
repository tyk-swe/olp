package kernel

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardstream"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

type attemptClock struct {
	idle          *time.Timer
	limit         *time.Timer
	lastIdleReset time.Time
}

func (clock *attemptClock) resetIdle(timeout time.Duration, force bool) {
	now := time.Now()
	if !force {
		interval := min(time.Second, timeout/4)
		if interval > 0 && !clock.lastIdleReset.IsZero() && now.Sub(clock.lastIdleReset) < interval {
			return
		}
	}
	clock.idle.Reset(timeout)
	clock.lastIdleReset = now
}

func (run attemptRun) streamClock(plan attemptPlan) attemptClock {
	if !run.x.generation.parsed.Stream {
		return attemptClock{}
	}
	return attemptClock{idle: run.unarmedTimer(plan, 2), limit: run.unarmedTimer(plan, 3)}
}

func (run attemptRun) unarmedTimer(plan attemptPlan, reason int32) *time.Timer {
	state, cancel := run.state, plan.cancel
	timer := time.AfterFunc(MaxStreamDuration, func() { state.reason.CompareAndSwap(0, reason); cancel() })
	timer.Stop()
	return timer
}

func (clock attemptClock) stop() {
	if clock.idle == nil {
		return
	}
	clock.idle.Stop()
	clock.limit.Stop()
}

type attemptStream struct {
	attemptRun
	sent    attemptSent
	clock   attemptClock
	guarded *guardstream.Stream
}

type attemptStreamed struct {
	fact       events.AttemptFact
	committed  bool
	actionable bool
	incomplete bool
}

func (run attemptRun) stream(sent attemptSent, clock attemptClock) (attemptReply, *attemptEnd, error) {
	x, plan := run.x, sent.plan
	if err := plan.reader.ValidateStream(sent.response.Header); err != nil {
		return attemptReply{fact: sent.fact}, ended(ClassProtocol, &AttemptFailure{Status: sent.response.StatusCode}), nil
	}
	clock.limit.Reset(MaxStreamDuration)
	guarded, err := run.guardedStream(plan.format)
	if err != nil {
		return attemptReply{fact: sent.fact}, ended(classPolicy, &AttemptFailure{policyCode: fault.Guardrail(err).Code, overall: true, noRetry: true}), nil
	}
	stream := &attemptStream{attemptRun: run, sent: sent, clock: clock, guarded: guarded}
	completion, seen, err := stream.relay()
	if guarded != nil {
		flushed, flushErr := stream.flushGuarded(seen, err)
		x.guard.record(guarded.Decisions())
		return stream.conclude(completion, flushed, flushErr)
	}
	return stream.conclude(completion, seen, err)
}

func (run attemptRun) guardedStream(format wire.Format) (*guardstream.Stream, error) {
	x := run.x
	if !x.guard.engine.HasPhase(guardrail.OutputStream) && !x.guard.engine.HasAction(guardrail.Input, guardrail.Mask) {
		return nil, nil
	}
	translated := format != x.family && !(format == wire.Gemini && x.family == wire.GeminiStream) && !x.Strict()
	return x.guardrailStream(translated)
}

type firstChunkReader struct {
	reader     io.Reader
	now        func() time.Time
	startedAt  time.Time
	firstChunk **time.Duration
}

func (r *firstChunkReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 && *r.firstChunk == nil {
		elapsed := r.now().Sub(r.startedAt)
		*r.firstChunk = &elapsed
	}
	return n, err
}

func (stream *attemptStream) relay() (*wire.Completion, attemptStreamed, error) {
	plan := stream.sent.plan
	if plan.contract != nil && plan.contract.ToolContinuation() {
		return stream.continuation()
	}
	seen := attemptStreamed{fact: stream.sent.fact}
	body := &firstChunkReader{
		reader:     plan.reader.Stream(stream.sent.response.Body),
		now:        stream.server.Now,
		startedAt:  seen.fact.StartedAt,
		firstChunk: &seen.fact.FirstChunk,
	}
	completion, err := plan.codec.Stream(body, int(stream.server.Config.MaxEventBytes), func(frame []byte) error {
		return stream.emit(frame, &seen)
	}, stream.observer(func(event oif.Event) error {
		return stream.observe(event, &seen)
	}))
	return completion, seen, err
}

func (stream *attemptStream) conclude(completion *wire.Completion, seen attemptStreamed, err error) (attemptReply, *attemptEnd, error) {
	reply := attemptReply{fact: seen.fact, completion: completion, committed: seen.committed}
	if err == nil && seen.incomplete {
		stream.state.settled = true
		return reply, nil, &wire.ProtocolError{Detail: "strict Responses stream ended incomplete"}
	}
	return reply, nil, err
}

func (stream *attemptStream) emit(frame []byte, seen *attemptStreamed) error {
	stream.heard(seen.committed)
	if stream.guarded == nil {
		return stream.deliver(frame, seen)
	}
	frames, err := stream.guarded.Push(stream.sent.plan.sending, frame)
	if err != nil {
		return err
	}
	return stream.deliverAll(frames, seen)
}

func (stream *attemptStream) flushGuarded(seen attemptStreamed, relayed error) (attemptStreamed, error) {
	if relayed != nil {
		return seen, relayed
	}
	frames, err := stream.guarded.Finish(stream.sent.plan.sending)
	if err != nil {
		return seen, err
	}
	err = stream.deliverAll(frames, &seen)
	return seen, err
}

func (stream *attemptStream) deliverAll(frames [][]byte, seen *attemptStreamed) error {
	for _, frame := range frames {
		if err := stream.deliver(frame, seen); err != nil {
			return err
		}
	}
	return nil
}

func (stream *attemptStream) deliver(provided []byte, seen *attemptStreamed) error {
	s, x := stream.server, stream.x
	if p := stream.sent.parallel; p != nil {
		if p.finished {
			if p.err != nil {
				return p.err
			}
		} else if err := p.join(x, guardstream.Terminal(x.family, provided)); err != nil {
			return err
		}
	}
	frame, err := stream.clientFrame(provided, &seen.fact)
	if err != nil {
		return err
	}
	if len(frame) > int(s.Config.MaxEventBytes) {
		return wire.ErrEventTooLarge
	}
	err = x.generation.emit(frame)
	if err == nil && x.capture != nil {
		x.capture.CaptureStreamFrame(x.family, frame)
	}
	if seen.fact.Interaction != nil {
		if seen.fact.Interaction.ClientState == usage.ClientUnobserved {
			seen.fact.Interaction.ClientState = usage.ClientPartial
		}
		if seen.actionable {
			seen.fact.Interaction.ClientState = usage.ClientActionable
		}
	}
	seen.committed = true
	if err == nil && seen.fact.FirstOutput == nil && protocols.MeaningfulFrame(x.family, frame) {
		elapsed := s.Now().Sub(seen.fact.StartedAt)
		seen.fact.FirstOutput = &elapsed
	}
	return err
}

func (stream *attemptStream) clientFrame(provided []byte, fact *events.AttemptFact) ([]byte, error) {
	s, x, format := stream.server, stream.x, stream.sent.plan.format
	frame := provided
	if x.providerState {
		var err error
		frame, err = stream.server.mapStreamResponseFrame(stream.ctx, x, fact, provided, format != wire.Responses)
		if err != nil {
			return nil, err
		}
	}
	if x.family == wire.Responses && refs.FrameHasReferenceCandidate(frame) {
		mapped, err := s.mapGenerationReferenceFrame(stream.ctx, x, responseNativeIdentity(x, fact, ""), frame)
		if err != nil {
			return nil, &responseLocalRefusal{cause: err}
		}
		frame = mapped
	}
	if format == wire.Responses && (bytes.Contains(frame, []byte("event: response.failed\n")) || bytes.Contains(frame, []byte("event: error\n"))) {
		return RedactFailedResponseFrame(frame, x.sensitive)
	}
	return frame, nil
}

func (stream *attemptStream) heard(committed bool) {
	if !committed {
		stream.sent.plan.firstByte.Stop()
		stream.clock.resetIdle(stream.target.Timeout, true)
		return
	}
	stream.clock.resetIdle(stream.target.Timeout, false)
}

func (stream *attemptStream) observer(observe func(oif.Event) error) func(oif.Event) error {
	if stream.sent.plan.contract == nil && !stream.stateful() {
		return nil
	}
	return observe
}

func (stream *attemptStream) stateful() bool {
	return stream.sent.plan.format == wire.Responses && stream.x.providerState
}

func (stream *attemptStream) observe(event oif.Event, seen *attemptStreamed) error {
	if stream.stateful() {
		if err := stream.server.observeStreamResponseEvent(stream.ctx, stream.x, &seen.fact, event); err != nil {
			return err
		}
	}
	contract := stream.sent.plan.contract
	if contract == nil {
		return nil
	}
	if err := contract.ValidateEvent(event); err != nil {
		return err
	}
	if !seen.actionable && eventActionable(event) {
		seen.actionable = true
	}
	if !seen.incomplete && stream.endsIncomplete(event) {
		seen.incomplete = true
	}
	return nil
}

func (stream *attemptStream) endsIncomplete(event oif.Event) bool {
	if !stream.x.Strict() || stream.x.family != wire.Responses {
		return false
	}
	kind, present := event.Source().Root().Lookup("type")
	if !present {
		return false
	}
	text, ok := kind.Text()
	return ok && text == "response.incomplete"
}

func (stream *attemptStream) continuation() (*wire.Completion, attemptStreamed, error) {
	s, x, plan := stream.server, stream.x, stream.sent.plan
	seen := attemptStreamed{fact: stream.sent.fact}
	projection, err := plan.contract.NewToolProjection(min(resources.MaxContinuationBytes, int(s.Config.MaxResponseBytes)))
	if err != nil {
		return nil, seen, err
	}
	body := &firstChunkReader{
		reader:     plan.reader.Stream(stream.sent.response.Body),
		now:        s.Now,
		startedAt:  seen.fact.StartedAt,
		firstChunk: &seen.fact.FirstChunk,
	}
	completion, err := plan.codec.StreamNative(body, int(s.Config.MaxEventBytes), func([]byte) error { return nil }, func(event oif.Event) error {
		frames, err := projection.Observe(event)
		if err != nil {
			return err
		}
		if seen.committed {
			stream.clock.resetIdle(stream.target.Timeout, false)
		}
		for _, frame := range frames {
			if err := stream.emit(interaction.ContinuationFrame(frame), &seen); err != nil {
				return err
			}
			x.generation.continuation.emitted++
		}
		return nil
	})
	if err != nil {
		return completion, seen, err
	}
	stream.state.settled = true
	state, delivery, err := projection.Complete(completion, x.generation.continuation.resource.ID)
	if err != nil {
		return completion, seen, err
	}
	if err := s.validateToolDelivery(delivery); err != nil {
		return completion, seen, err
	}
	if err := s.commitToolDelivery(stream.ctx, x, state, delivery); err != nil {
		return completion, seen, err
	}
	err = stream.deliverContinuation(delivery.Frames[x.generation.continuation.emitted:], &seen)
	return completion, seen, err
}

func (stream *attemptStream) deliverContinuation(frames []json.RawMessage, seen *attemptStreamed) error {
	for _, frame := range frames {
		if !seen.actionable && interaction.ContinuationActionable(frame) {
			seen.actionable = true
		}
		if err := stream.emit(interaction.ContinuationFrame(frame), seen); err != nil {
			return err
		}
	}
	return stream.emit([]byte("data: [DONE]\n\n"), seen)
}
