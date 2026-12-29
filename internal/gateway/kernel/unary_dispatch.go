package kernel

import (
	"context"
	"errors"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

type unaryRun struct {
	server   *Executor
	ctx      context.Context
	x        *Run
	target   routing.Attempt
	provider *routing.Provider
	slot     routing.Slot
	state    *attemptState
	traced   context.Context
	trace    *telemetry.AttemptTrace
}

type unarySent struct {
	fact     events.AttemptFact
	plan     *unary.Plan
	raw      []byte
	cancel   context.CancelFunc
	timer    *time.Timer
	parallel *guardeval.Parallel
}

func (sent unarySent) release() {
	if sent.parallel != nil {
		sent.parallel.Cancel()
	}
	if sent.timer != nil {
		sent.timer.Stop()
	}
	if sent.cancel != nil {
		sent.cancel()
	}
}

func (s *Executor) unaryAttempt(ctx context.Context, x *Run, a routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, unary.Result, *AttemptFailure) {
	if x.Accounting.guard.Engine != nil {
		x.Accounting.guard.Context = ctx
	}
	state := &attemptState{parent: ctx, classifier: upstream.Classifier{ContextWindow: true, AtMostOnce: true, Declared: provider.Connector().Classification()}}
	traced, trace := x.Identity.trace.Attempt(ctx, string(provider.Kind), a.ProviderRevisionID, a.UpstreamModel)
	run := unaryRun{server: s, ctx: ctx, x: x, target: a, provider: provider, slot: slot, state: state, traced: traced, trace: trace}
	sent, end := run.send(fact)
	defer sent.release()
	if end != nil {
		return run.fail(sent.fact, sent.parallel, end)
	}
	result, measured, end := run.decode(sent)
	if end != nil {
		return run.fail(measured, sent.parallel, end)
	}
	if end := run.inspect(sent, result); end != nil {
		return run.fail(measured, sent.parallel, end)
	}
	return run.succeed(measured, result)
}

func (run unaryRun) send(fact events.AttemptFact) (unarySent, *attemptEnd) {
	s, x, state := run.server, run.x, run.state
	plan, err := x.preparation().unaryPlan(run.provider, run.target.TargetID, run.target.UpstreamModel)
	if err != nil {
		return unarySent{fact: fact}, ended(ClassProtocol, nil)
	}
	submit, err := plan.RequestURL()
	if err != nil {
		return unarySent{fact: fact, plan: plan}, ended(ClassProtocol, nil)
	}
	bound := s.services.bindExchange(x, run.provider, run.slot, run.target.UpstreamModel, plan.Config(), state)
	if err := bound.validateEndpoint(submit); err != nil {
		return unarySent{fact: fact, plan: plan}, ended(ClassConnect, nil)
	}
	deadline, _ := run.ctx.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return unarySent{fact: fact, plan: plan}, ended(ClassTimeout, &AttemptFailure{overall: true})
	}
	sending, cancel := context.WithCancel(run.traced)
	timer := time.AfterFunc(min(run.target.Timeout, remaining), func() { state.reason.CompareAndSwap(0, 1); cancel() })
	client, err := bound.client(sending)
	if err != nil {
		return unarySent{fact: fact, plan: plan, cancel: cancel, timer: timer}, ended(ClassCredential, nil)
	}
	parallel := x.inspection().StartParallel(sending, s.Log, cancel)
	observed := fact
	exchange := &unaryExchange{now: s.Now, dispatched: s.sessions.MarkSessionDispatched, ctx: sending, x: x, state: state, plan: plan, client: client, bound: bound, fact: &observed, bodyCap: run.replyLimit(plan), inject: run.trace.InjectUpstream}
	raw, failure := exchange.run(plan.Method(), submit, plan.WireBody())
	sent := unarySent{fact: observed, plan: plan, raw: raw, cancel: cancel, timer: timer, parallel: parallel}
	if failure != nil {
		return sent, ended(failure.class, failure.failure)
	}
	return sent, nil
}

func (run unaryRun) replyLimit(plan *unary.Plan) int {
	limit := plan.Receipt().Obligations.MaxBodyBytes
	if run.server.Config.MaxResponseBytes > 0 {
		return min(limit, int(run.server.Config.MaxResponseBytes))
	}
	return limit
}

func (run unaryRun) decode(sent unarySent) (unary.Result, events.AttemptFact, *attemptEnd) {
	run.state.settled = true
	result, err := sent.plan.Decode(sent.raw)
	measured := sent.fact
	measured.Usage = accountingUsage(result.Usage)
	if err == nil {
		return result, measured, nil
	}
	var incompatible *oif.Incompatibility
	if errors.As(err, &incompatible) && incompatible.Code == "policy_conflict" {
		return result, measured, ended(classPolicy, &AttemptFailure{policyCode: incompatible.Code})
	}
	return result, measured, ended(ClassProtocol, &AttemptFailure{contractCode: "fidelity_protocol_violation"})
}

func (run unaryRun) inspect(sent unarySent, result unary.Result) *attemptEnd {
	x := run.x
	if guardErr := sent.parallel.Join(true); guardErr != nil {
		return ended(classPolicy, &AttemptFailure{policyCode: fault.Guardrail(guardErr).Code, noRetry: true, overall: true})
	}
	if x.Accounting.guard.Engine.HasPhase(guardrail.Output) {
		if guardErr := run.inspectOutput(sent.plan, result); guardErr != nil {
			if errors.Is(guardErr, guardrails.ErrBlocked) {
				return ended(classGuardrailBlocked, &AttemptFailure{policyCode: fault.Guardrail(guardErr).Code})
			}
			return ended(classPolicy, &AttemptFailure{policyCode: fault.Guardrail(guardErr).Code, noRetry: true, overall: true})
		}
	}
	if x.Accounting.guard.Engine.HasPhase(guardrail.OutputAsync) {
		if texts, err := sent.plan.GuardrailOutput(result); err == nil {
			x.Accounting.guard.SetAsyncOutput(x.inspection().OperationSegments(texts), false)
		}
	}
	return nil
}

func (run unaryRun) inspectOutput(plan *unary.Plan, result unary.Result) error {
	x := run.x
	texts, err := plan.GuardrailOutput(result)
	if err != nil {
		unavailable, unavailableErr := x.Accounting.guard.Engine.Unavailable(guardrail.Output)
		x.Accounting.guard.Record(unavailable.Decisions)
		return unavailableErr
	}
	return x.inspection().OperationOutput(texts)
}

func (run unaryRun) finishTrace(fact events.AttemptFact) {
	if run.trace == nil {
		return
	}
	if u := fact.Usage; u != nil {
		run.trace.RecordUsage(telemetry.UsageFromWire(u))
	}
	run.trace.Finish(fact.Class, fact.Status)
}

func (run unaryRun) fail(fact events.AttemptFact, parallel *guardeval.Parallel, end *attemptEnd) (events.AttemptFact, unary.Result, *AttemptFailure) {
	f := run.failure(parallel, end)
	failed := fact
	failed.Class = f.class
	failed.Duration = run.server.Now().Sub(fact.StartedAt)
	if f.retryAfter > 0 {
		wait := f.retryAfter
		failed.RetryAfter = &wait
	}
	if failed.Interaction != nil {
		failed.Interaction.UpstreamState = f.Acceptance
	}
	failed.RecordEvidence(f.BillingUncertain())
	run.finishTrace(failed)
	return failed, unary.Result{}, f
}

func (run unaryRun) failure(parallel *guardeval.Parallel, end *attemptEnd) *AttemptFailure {
	state := run.state
	f := AttemptFailure{class: end.class}
	if end.failure != nil {
		f = *end.failure
		f.class = end.class
	}
	if err := parallel.Join(true); err != nil {
		f.class, f.policyCode, f.noRetry, f.overall = classPolicy, fault.Guardrail(err).Code, true, true
	}
	f.dispatched = state.dispatched.Load()
	f.Acceptance = state.evidence().Acceptance()
	f.accepted = state.accepted
	f.noRetry = f.noRetry || f.dispatched
	return &f
}

func (run unaryRun) succeed(fact events.AttemptFact, result unary.Result) (events.AttemptFact, unary.Result, *AttemptFailure) {
	done := fact
	done.Class = ClassSuccess
	done.Duration = run.server.Now().Sub(fact.StartedAt)
	if done.Interaction != nil {
		done.Interaction.UpstreamState = upstream.Terminal
	}
	// Moderation and search have no usage counters; a validated result
	// completes their evidence.
	operation := run.x.OperationName()
	done.RecordEvidence(operation != "moderation" && operation != "search")
	run.finishTrace(done)
	return done, result, nil
}

// accountingUsage converts operation usage into the usage an accounting fact
// records. It carries only observed usage; operation requests, results, vectors
// and token counts never enter generation.
func accountingUsage(value *operations.Usage) *wire.Usage {
	if value == nil {
		return nil
	}
	out := &wire.Usage{CachedInputTokens: value.CachedInputTokens, CacheWriteInputTokens: value.CacheWriteInputTokens, ReasoningTokens: value.ReasoningTokens}
	if value.InputTokens != nil {
		out.InputTokens = *value.InputTokens
	}
	if value.OutputTokens != nil {
		out.OutputTokens = *value.OutputTokens
	}
	if value.TotalTokens != nil {
		out.TotalTokens = *value.TotalTokens
	} else {
		out.TotalTokens = out.InputTokens + out.OutputTokens
	}
	if value.MediaUnits != nil {
		out.MediaUnits = value.MediaUnits
	}
	return out
}
