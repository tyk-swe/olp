package media

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/media/transport"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type mediaEnd struct {
	class   string
	spec    kernel.AttemptFailureSpec
	hasSpec bool
}

func mediaEnded(class string, spec *kernel.AttemptFailureSpec) *mediaEnd {
	if spec == nil {
		return &mediaEnd{class: class}
	}
	return &mediaEnd{class: class, spec: *spec, hasSpec: true}
}

type mediaRun struct {
	surface  surface
	w        http.ResponseWriter
	x        *kernel.Call
	request  *media.Request
	target   routing.Attempt
	provider *routing.Provider
	slot     routing.Slot
	trace    *telemetry.AttemptTrace
}

type mediaSent struct {
	fact    events.AttemptFact
	encoded encodedMedia
	result  *transport.Result
}

type mediaIdleTimer struct {
	timer   *time.Timer
	timeout time.Duration
}

func mediaAttemptContext(ctx context.Context, streaming bool, target time.Duration) (context.Context, mediaIdleTimer, context.CancelFunc) {
	if !streaming {
		sending, cancel := context.WithTimeout(ctx, target)
		return sending, mediaIdleTimer{}, cancel
	}
	sending, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(target, func() { cancel(context.DeadlineExceeded) })
	return sending, mediaIdleTimer{timer: timer, timeout: target}, func() {
		timer.Stop()
		cancel(nil)
	}
}

func (s surface) mediaAttempt(ctx context.Context, w http.ResponseWriter, x *kernel.Call, request *media.Request, a routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, *transport.Result, *kernel.AttemptFailure) {
	traced, trace := x.StartAttemptTrace(ctx, string(provider.Kind), a.ProviderRevisionID, a.UpstreamModel)
	run := mediaRun{surface: s, w: w, x: x, request: request, target: a, provider: provider, slot: slot, trace: trace}
	encoded, err := encodeMedia(x, request, x.Snapshot(), *provider, a.TargetID, a.UpstreamModel)
	if err != nil {
		return run.fail(fact, mediaEnded(kernel.ClassProtocol, nil))
	}
	deadline, _ := ctx.Deadline()
	if time.Until(deadline) <= 0 {
		return run.fail(fact, mediaEnded(kernel.ClassTimeout, &kernel.AttemptFailureSpec{Overall: true}))
	}
	sending, idle, cancel := mediaAttemptContext(traced, encoded.call.Streaming(), a.Timeout)
	defer cancel()

	sent, end := run.send(sending, fact, encoded)
	if end != nil {
		return run.fail(sent.fact, end)
	}
	if end := run.verify(sent); end != nil {
		return run.fail(sent.fact, end)
	}
	relayed, end := run.relay(sending, sent, idle)
	if end != nil {
		return run.fail(relayed, end)
	}
	return run.succeed(relayed, sent.result)
}

func (run mediaRun) send(ctx context.Context, fact events.AttemptFact, encoded encodedMedia) (mediaSent, *mediaEnd) {
	k, x := run.surface.kernel, run.x
	cfg := run.provider.Connector()
	secret, networkSecret, scope, err := k.ResolveSlotSecrets(ctx, x, run.slot, run.provider, run.target.UpstreamModel)
	if err != nil {
		return mediaSent{fact: fact}, mediaEnded(kernel.ClassCredential, nil)
	}
	headers := http.Header{}
	run.trace.InjectUpstream(headers)
	target := transport.Target{
		Sensitive:        x.SensitiveRef(),
		CallerCredential: x.IsCallerCredential(run.provider),
		Config:           cfg,
		Model:            cfg.Model(run.target.UpstreamModel),
		Secret:           secret,
		NetworkSecret:    networkSecret,
		ConnectionScope:  scope,
	}
	result, failure := run.surface.deps.Transport.Do(ctx, target, encoded.call, transport.Options{Strict: encoded.template != nil, Headers: headers})
	answered := fact
	if failure != nil {
		answered.Status = failure.Status
		return mediaSent{fact: answered}, mediaEnded(mediaClass(failure), &kernel.AttemptFailureSpec{
			Status:     failure.Status,
			RetryAfter: failure.RetryAfter,
			Upstream:   failure.Upstream,
			Dispatched: failure.Dispatched,
		})
	}
	answered.Status = result.Status
	return mediaSent{fact: answered, encoded: encoded, result: result}, nil
}

func (run mediaRun) verify(sent mediaSent) *mediaEnd {
	strict, result := sent.encoded.template, sent.result
	if artifact := mediaArtifact(result.Payload); strict != nil && artifact != nil {
		if _, err := artifact.BlobReference(); err != nil {
			return mediaEnded(kernel.ClassProtocol, &kernel.AttemptFailureSpec{Dispatched: true})
		}
	}
	if strict == nil || !result.Source.Valid() {
		return nil
	}
	if _, err := strict.JSONResult(sent.encoded.bound.Descriptor, result.Source); err != nil {
		if images, ok := result.Payload.(transport.Images); ok {
			run.surface.removeImages(images.ImageResult)
		}
		if sent.encoded.call.Ambiguous {
			return mediaEnded(kernel.ClassAmbiguous, &kernel.AttemptFailureSpec{Dispatched: true})
		}
		return mediaEnded(kernel.ClassProtocol, &kernel.AttemptFailureSpec{Dispatched: true})
	}
	return nil
}

func (run mediaRun) relay(ctx context.Context, sent mediaSent, idle mediaIdleTimer) (events.AttemptFact, *mediaEnd) {
	result := sent.result
	first := result.FirstByte
	relayed := sent.fact
	relayed.FirstByte = &first
	relayed.Class = kernel.ClassSuccess
	relayed.Usage = mediaUsage(sent.encoded.effective, result)
	if relayed.Interaction != nil {
		relayed.Interaction.UpstreamState = upstream.Terminal
	}
	stream, ok := result.Payload.(transport.Events)
	if !ok {
		return relayed, nil
	}
	streamed, committed, failure := run.surface.streamMediaEvents(ctx, run.w, run.x, run.request, stream.Body, sent.encoded, idle)
	relayed.Usage, relayed.Committed = streamed, committed
	if failure == nil {
		if relayed.Interaction != nil {
			relayed.Interaction.ClientState = usage.ClientTerminal
		}
		return relayed, nil
	}
	class := failure.Class()
	if sent.encoded.call.Ambiguous && !failure.Committed() && class == kernel.ClassTimeout {
		class = kernel.ClassAmbiguous
	}
	return relayed, mediaEnded(class, &kernel.AttemptFailureSpec{Committed: failure.Committed(), Dispatched: failure.Dispatched()})
}

func (run mediaRun) finishTrace(fact events.AttemptFact) {
	if run.trace == nil {
		return
	}
	if u := fact.Usage; u != nil {
		run.trace.RecordUsage(telemetry.UsageFromWire(u))
	}
	run.trace.RecordResponse(fact.ResponseModel, fact.FinishReasons, nil)
	run.trace.Finish(fact.Class, fact.Status)
}

func (run mediaRun) fail(fact events.AttemptFact, end *mediaEnd) (events.AttemptFact, *transport.Result, *kernel.AttemptFailure) {
	spec := end.spec
	spec.Class = end.class
	spec.Accepted = fact.Status == http.StatusOK
	spec.Acceptance = upstream.Evidence{Reached: spec.Dispatched, Status: spec.Status, Accepted: spec.Accepted}.Acceptance()
	f := kernel.NewAttemptFailure(spec)
	failed := fact
	failed.Class = end.class
	failed.Committed = spec.Committed
	if failed.Interaction != nil {
		failed.Interaction.UpstreamState = spec.Acceptance
		if spec.Committed {
			failed.Interaction.ClientState = usage.ClientPartial
		}
	}
	failed.Duration = run.surface.kernel.Now().Sub(fact.StartedAt)
	if spec.RetryAfter > 0 {
		retry := spec.RetryAfter
		failed.RetryAfter = &retry
	}
	failed.RecordEvidence(f.BillingUncertain())
	run.finishTrace(failed)
	return failed, nil, f
}

func (run mediaRun) succeed(fact events.AttemptFact, result *transport.Result) (events.AttemptFact, *transport.Result, *kernel.AttemptFailure) {
	done := fact
	done.Duration = run.surface.kernel.Now().Sub(fact.StartedAt)
	done.RecordEvidence(true)
	run.finishTrace(done)
	return done, result, nil
}

func mediaClass(f *transport.Failure) string {
	if f.Ambiguous {
		return kernel.ClassAmbiguous
	}
	return string(f.Class)
}
