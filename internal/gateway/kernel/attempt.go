package kernel

import (
	"cmp"
	"context"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"net/http"
	"strconv"
	"time"
)

type attemptEnd struct {
	class     string
	failure   *AttemptFailure
	delivered string
}

func ended(class string, failure *AttemptFailure) *attemptEnd {
	return &attemptEnd{class: class, failure: failure}
}

type attemptRun struct {
	server    *Executor
	ctx       context.Context
	x         *Run
	target    routing.Attempt
	provider  *routing.Provider
	slot      routing.Slot
	connector connectors.Config
	state     *attemptState
	traced    context.Context
	trace     *telemetry.AttemptTrace
	retained  bool
}

type attemptPlan struct {
	config    connectors.Config
	format    wire.Format
	contract  *interaction.Plan
	reader    invoke.ResponseReader
	codec     protocols.ResponseCodec
	body      []byte
	sending   context.Context
	cancel    context.CancelFunc
	firstByte *time.Timer
}

func (plan attemptPlan) release() {
	plan.firstByte.Stop()
	plan.cancel()
}

type attemptSent struct {
	plan     attemptPlan
	config   connectors.Config
	fact     events.AttemptFact
	response *http.Response
	parallel *guardeval.Parallel
}

func (sent attemptSent) release() {
	if sent.response != nil {
		_ = sent.response.Body.Close()
	}
	if sent.parallel != nil {
		sent.parallel.Cancel()
	}
}

type attemptReply struct {
	fact       events.AttemptFact
	completion *wire.Completion
	committed  bool
}

// attempt performs one upstream call with one credential.
func (s *Executor) attempt(ctx context.Context, x *Run, a routing.Attempt, provider *routing.Provider, slot routing.Slot, started events.AttemptFact) (events.AttemptFact, *wire.Completion, *AttemptFailure) {
	run, fact := s.newAttemptRun(ctx, x, a, provider, slot, started)
	plan, end := run.prepare()
	if end != nil {
		return run.fail(fact, nil, end)
	}
	defer plan.release()
	sent, end := run.send(plan, fact)
	defer sent.release()
	if end != nil {
		return run.fail(sent.fact, sent.parallel, end)
	}
	clock := run.streamClock(plan)
	defer clock.stop()
	reply, end := run.receive(sent, clock)
	if end != nil {
		return run.fail(reply.fact, sent.parallel, end)
	}
	return run.succeed(reply)
}

func (s *Executor) newAttemptRun(ctx context.Context, x *Run, a routing.Attempt, provider *routing.Provider, slot routing.Slot, started events.AttemptFact) (attemptRun, events.AttemptFact) {
	if x.Accounting.guard.Engine != nil {
		x.Accounting.guard.Context = ctx
	}
	connector := provider.Connector()
	fact := started
	conversationBound := x.model.generation.resources != nil && x.model.generation.resources.Conversation
	retained := x.Identity.family == wire.Responses && x.Bindings.providerState && (refs.StoreRequested(x.model.generation.parsed) || conversationBound)
	atMostOnce := fact.Interaction != nil || retained
	state := &attemptState{parent: ctx, classifier: upstream.Classifier{ContextWindow: true, AtMostOnce: atMostOnce, Declared: connector.Classification()}}
	traced, trace := x.Identity.trace.Attempt(ctx, string(provider.Kind), a.ProviderRevisionID, a.UpstreamModel)
	return attemptRun{server: s, ctx: ctx, x: x, target: a, provider: provider, slot: slot, connector: connector, state: state, traced: traced, trace: trace, retained: retained}, fact
}

func (run attemptRun) receive(sent attemptSent, clock attemptClock) (attemptReply, *attemptEnd) {
	reply, end, err := run.reply(sent, clock)
	if end != nil {
		return reply, end
	}
	inspected, err := run.inspect(sent, reply, err)
	return run.failed(inspected, sent.response.StatusCode, err)
}

func (run attemptRun) reply(sent attemptSent, clock attemptClock) (attemptReply, *attemptEnd, error) {
	if run.x.model.generation.parsed.Stream {
		return run.stream(sent, clock)
	}
	reply, err := run.read(sent)
	return reply, nil, err
}

func (run attemptRun) finishTrace(fact events.AttemptFact) {
	if run.trace == nil {
		return
	}
	if u := fact.Usage; u != nil {
		run.trace.RecordUsage(telemetry.UsageFromWire(u))
	}
	run.trace.RecordResponse(fact.ResponseModel, fact.FinishReasons, fact.FirstChunk)
	run.trace.Finish(fact.Class, fact.Status)
}

func (run attemptRun) fail(fact events.AttemptFact, parallel *guardeval.Parallel, end *attemptEnd) (events.AttemptFact, *wire.Completion, *AttemptFailure) {
	f := run.failure(fact, parallel, end)
	failed := fact
	if failed.Interaction != nil {
		failed.Interaction.UpstreamState = f.Acceptance
	}
	failed.Class = f.class
	if failed.LocalRefusal || f.class == classPolicy || f.class == classGuardrailBlocked {
		failed.ProviderRequestID = ""
	}
	if end.delivered != "" {
		failed.Class = end.delivered
	} else if failed.LocalRefusal && run.state.settled {
		failed.Class = ClassSuccess
	}
	failed.Committed = f.committed
	failed.Duration = run.server.Now().Sub(fact.StartedAt)
	if f.retryAfter > 0 {
		retry := f.retryAfter
		failed.RetryAfter = &retry
	}
	failed.RecordEvidence(f.BillingUncertain())
	run.finishTrace(failed)
	return failed, nil, f
}

func (run attemptRun) failure(fact events.AttemptFact, parallel *guardeval.Parallel, end *attemptEnd) *AttemptFailure {
	x, st := run.x, run.state
	f := AttemptFailure{class: end.class}
	if end.failure != nil {
		f = *end.failure
		f.class = end.class
	}
	if parallel != nil {
		if guardErr := parallel.Join(true); guardErr != nil {
			f.class, f.policyCode, f.noRetry, f.overall = classPolicy, fault.Guardrail(guardErr).Code, true, true
		}
	}
	f.dispatched = st.dispatched.Load() || (x.model.workflow != nil && st.connected.Load() && !st.notSent.Load())
	f.credentialRefused = st.credentialRefused
	f.Acceptance = st.evidence().Acceptance()
	f.accepted = st.accepted
	x.model.generation.continuation.MarkUnknown(run.ctx)
	if fact.Interaction != nil || (run.retained && f.Acceptance.Unresolved()) {
		f.noRetry = f.noRetry || f.dispatched
	}
	return &f
}

func (run attemptRun) succeed(reply attemptReply) (events.AttemptFact, *wire.Completion, *AttemptFailure) {
	done := reply.fact
	done.Class = ClassSuccess
	if done.Interaction != nil {
		done.Interaction.UpstreamState = upstream.Terminal
		if run.x.model.generation.parsed.Stream {
			done.Interaction.ClientState = usage.ClientTerminal
		}
	}
	done.Committed = reply.committed
	done.Duration = run.server.Now().Sub(done.StartedAt)
	// Moderation intentionally has no usage counters. Other successful work
	// without usage may have been billed with nothing this gateway can meter.
	done.RecordEvidence(run.x.OperationName() != "moderation")
	run.finishTrace(done)
	return done, reply.completion, nil
}

func (run attemptRun) reasoning(prepared generationRequest) (oif.Document, *reasoning.Session, error) {
	x := run.x
	caller := x.model.generation.parsed
	switch caller.Family {
	case wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream, wire.AnthropicCount, wire.InputTokens, wire.GeminiCount:
	default:
		return prepared.document, nil, nil
	}
	if prepared.plan != nil {
		return prepared.document, nil, nil
	}
	client := caller.Family
	if client == wire.GeminiStream {
		client = wire.Gemini
	}
	onDrop := func(reason string) {
		run.server.services.Business.ReasoningDropped(x.Plan.named().Slug, reason)
	}
	if client == prepared.wire || client.Operation() != "generation" {
		owner := reasoning.Owner{Client: caller.Family, Upstream: prepared.wire}
		return reasoning.Prepare(nil, owner, caller.OIF().Document(), prepared.document, nil, 0, onDrop)
	}
	serving := prepared.config.ServingIdentity(run.provider.ID, run.provider.RevisionID, run.target.UpstreamModel)
	account := cmp.Or(serving.PrincipalID, run.slot.ID+"/"+ptr.Value(run.slot.CredentialID)+"/"+strconv.Itoa(ptr.Value(run.slot.CredentialVersion)))
	if x.IsCallerCredential(run.provider) || x.lineage.origin != "" {
		account = ""
	}
	headers := x.Input.semantics.semanticHeaders
	owner := reasoning.Owner{
		Client: caller.Family, Upstream: prepared.wire, Route: x.Plan.named().ID, Key: x.Caller.keyID, EndUser: x.Caller.endUserDigest,
		Serving: serving, Account: account, Vendor: prepared.config.VendorID,
		Organization: headers.Get("OpenAI-Organization"), Project: headers.Get("OpenAI-Project"),
	}
	limit := int(run.server.Config.MaxResponseBytes)
	if caller.Stream {
		limit = int(run.server.Config.MaxEventBytes)
	}
	return reasoning.Prepare(run.server.services.Digester, owner, caller.OIF().Document(), prepared.document, headers, limit, onDrop)
}
