package kernel

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/routing"
)

type Executor struct {
	Admission    *quota.Admission
	Config       Config
	Log          *slog.Logger
	Now          func() time.Time
	Refs         *refs.Service
	Runtime      Runtime
	taskAttempts TaskAttemptAdmitter
	plan         *Planner
	settle       *Settlement
	services     *Services
	sessions     *Sessions
	health       *health.Coordinator
	flow         *workflow.Engine
}

type AttemptAdapter[Result any] struct {
	Demand   func(routing.Attempt, *routing.Provider) quota.TokenDemand
	Dispatch func(context.Context, routing.Attempt, *routing.Provider, routing.Slot, events.AttemptFact) (events.AttemptFact, Result, *AttemptFailure)
}

type AttemptOutcome[Result any] struct {
	Result    Result
	Err       *fault.Error
	Committed bool
	Cancelled bool
}

func dispatchWithLease[Result any](ctx context.Context, hold *dispatchHold, adapter AttemptAdapter[Result], s *Executor, x *Run, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, Result, *AttemptFailure, *fault.Error) {
	dispatchCtx, finish, err := hold.authorize(ctx, s, x)
	if err != nil {
		var result Result
		return fact, result, &AttemptFailure{class: ClassLimitsUnavailable, noRetry: true}, err
	}
	completed, result, failure := adapter.Dispatch(dispatchCtx, attempt, provider, slot, fact)
	return completed, result, failure, finish()
}

// RunAttempts owns the bounded attempt loop against the request's pinned
// release. The caller supplies the overall deadline in ctx; request-wide key
// settlement and final downstream delivery continue after the loop returns.
// When a route's attempts fail for a condition one of its fallbacks names,
// the loop continues on the fallback route within the same deadline and
// attempt budget.
func RunAttempts[Result any](ctx context.Context, s *Executor, x *Run, adapter AttemptAdapter[Result]) AttemptOutcome[Result] {
	if x.Accounting.guard.Engine != nil {
		x.Accounting.guard.Context = ctx
	}
	var generation string
	if x.Identity.release != nil && x.Identity.release.Snapshot() != nil {
		generation = x.Identity.release.Snapshot().Generation().ID
	}
	x.Identity.trace.RecordSessionContext(x.Identity.surfaceName(), x.OperationName(), string(x.Identity.family), x.Plan.named().Slug, generation)
	for {
		out, trigger := runRoute(ctx, s, x, adapter)
		if len(trigger.conditions) == 0 || !s.plan.fallBack(ctx, x, trigger) {
			if x.Plan.Leg.costExcluded && out.Err != nil && out.Err.Status >= 500 {
				return AttemptOutcome[Result]{Err: costLimitExceeded()}
			}
			return out
		}
		if e := s.plan.ReserveFallbackCost(ctx, x); e != nil {
			return AttemptOutcome[Result]{Err: e}
		}
	}
}

// runRoute tries the attempts planned for the request's current route. When
// they all fail before anything is committed, it also returns the fallback
// conditions and exhausted model_limits models the route met.
func runRoute[Result any](ctx context.Context, s *Executor, x *Run, adapter AttemptAdapter[Result]) (AttemptOutcome[Result], fallbackTrigger) {
	deadline, _ := ctx.Deadline()
	run := routeRun[Result]{ctx: ctx, server: s, call: x, adapter: adapter, deadline: deadline}
	var seen routeEvidence
	for _, attempt := range x.Plan.Leg.attempts {
		if run.over() {
			break
		}
		provider, ok := x.attemptProvider(attempt)
		if !ok || s.health.Open(provider.ID) {
			continue
		}
		if x.Plan.Leg.lazyPrepare != nil && !x.Plan.Leg.prepared.hasAttempt(attempt) {
			prepared, err := x.Plan.Leg.lazyPrepare(provider, routing.Target{ID: attempt.TargetID, ProviderID: attempt.ProviderID, ProviderModel: attempt.UpstreamModel})
			if err != nil || routing.CheckPrepared(x.Plan.Leg.policy, provider, attempt.UpstreamModel, attempt.Price, prepared) != "" {
				continue
			}
		}
		if e := x.CheckCallerTarget(&provider, attempt.UpstreamModel); e != nil {
			return AttemptOutcome[Result]{Err: e}, fallbackTrigger{}
		}
		step := run.target(attempt, &provider)
		if step.then == finished {
			return step.out, fallbackTrigger{conditions: step.conditions}
		}
		seen = seen.and(step.seen)
		if step.then == leaveRoute {
			break
		}
	}
	return run.exhausted(seen)
}

type routeRun[Result any] struct {
	ctx      context.Context
	server   *Executor
	call     *Run
	adapter  AttemptAdapter[Result]
	deadline time.Time
}

type fallbackTrigger struct {
	conditions   []string
	budgetModels []string
}

type routeEvidence struct {
	last         *AttemptFailure
	unmeterable  bool
	met          []string
	budgetModels []string
}

func (e routeEvidence) and(later routeEvidence) routeEvidence {
	met := slices.Clone(e.met)
	for _, condition := range later.met {
		if !slices.Contains(met, condition) {
			met = append(met, condition)
		}
	}
	budgetModels := slices.Clone(e.budgetModels)
	for _, model := range later.budgetModels {
		if !slices.Contains(budgetModels, model) {
			budgetModels = append(budgetModels, model)
		}
	}
	return routeEvidence{last: cmp.Or(later.last, e.last), unmeterable: e.unmeterable || later.unmeterable, met: met, budgetModels: budgetModels}
}

func refusedBy(failure *AttemptFailure) routeEvidence {
	ev := routeEvidence{last: failure}
	if condition := fallbackCondition(failure.class); condition != "" {
		ev.met = []string{condition}
	}
	if failure.class == classBudget && failure.quota == quota.Model && failure.model != "" {
		ev.budgetModels = []string{failure.model}
	}
	return ev
}

type routeFlow int

const (
	tryNextSlot routeFlow = iota
	retrySlot
	tryNextTarget
	leaveRoute
	finished
)

type routeStep[Result any] struct {
	then       routeFlow
	out        AttemptOutcome[Result]
	conditions []string
	seen       routeEvidence
}

func (r routeRun[Result]) over() bool {
	return r.call.Plan.Budget.spent >= r.call.Plan.Leg.budget || r.ctx.Err() != nil
}

func (r routeRun[Result]) finish(out AttemptOutcome[Result], conditions ...string) routeStep[Result] {
	return routeStep[Result]{then: finished, out: out, conditions: conditions}
}

func (r routeRun[Result]) target(attempt routing.Attempt, provider *routing.Provider) routeStep[Result] {
	slots := r.server.slots(r.call, attempt, provider)
	retry := 0
	var seen routeEvidence
	for i := 0; i < len(slots) && !r.over(); {
		if !r.call.servingAllowed(provider, attempt.TargetID, attempt.UpstreamModel, slots[i], false) {
			i, retry = i+1, 0
			continue
		}
		step := r.slot(attempt, provider, slots[i], retry)
		seen = seen.and(step.seen)
		switch step.then {
		case retrySlot:
			retry++
		case tryNextSlot:
			i, retry = i+1, 0
		case finished:
			return step
		default:
			return routeStep[Result]{then: step.then, seen: seen}
		}
	}
	return routeStep[Result]{then: tryNextTarget, seen: seen}
}

func (r routeRun[Result]) slot(attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, retry int) routeStep[Result] {
	var demand quota.TokenDemand
	if r.call.Caller.authority.Policy.ModelLimits[attempt.UpstreamModel].TokensPerMinute != nil || provider.Limits.TokenLimited() || slot.TokenLimited() || len(provider.SharedTokenQuotas) > 0 {
		demand = r.adapter.Demand(attempt, provider)
	} else {
		demand = quota.TokenDemand{Total: 1}
	}
	gate := r.server.gateAttempt(r.ctx, r.call, attempt, provider, &slot, demand, r.deadline)
	switch gate.verdict {
	case gateExpired:
		return r.finish(AttemptOutcome[Result]{Err: (&AttemptFailure{class: ClassTimeout}).Fault()})
	case gateDenied:
		return routeStep[Result]{then: tryNextTarget}
	case gateRejected:
		return r.rejected(attempt, slot, gate.rejection)
	case gateUnmeterable:
		return routeStep[Result]{then: afterQuota(gate.quota), seen: routeEvidence{unmeterable: true}}
	case gateAdmitted:
		return r.dispatch(attempt, provider, slot, retry, gate.hold)
	}
	return routeStep[Result]{then: tryNextSlot}
}

func afterQuota(scope string) routeFlow {
	switch scope {
	case quota.Route:
		return leaveRoute
	case quota.Connection, quota.SharedGroup, quota.Model:
		return tryNextTarget
	}
	return tryNextSlot
}

// rejected records a local quota refusal. It consumes an attempt but provides
// no upstream evidence, so it never updates provider health.
func (r routeRun[Result]) rejected(attempt routing.Attempt, slot routing.Slot, rejection *AttemptFailure) routeStep[Result] {
	x := r.call
	x.Plan.Budget.spent++
	fact := r.server.settle.rejectedFact(x, attempt, slot, x.Plan.Budget.spent, rejection)
	x.Accounting.facts = append(x.Accounting.facts, fact)
	x.Accounting.attemptCount = x.Plan.Budget.spent
	x.Accounting.attemptVendor = fact.VendorID
	x.Accounting.attemptModel = fact.UpstreamModel
	x.Accounting.attemptStartedAt = time.Time{}
	x.Accounting.attemptRetry = 0
	return routeStep[Result]{then: afterQuota(rejection.quota), seen: refusedBy(rejection)}
}

func (r routeRun[Result]) dispatch(attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, retry int, hold *dispatchHold) routeStep[Result] {
	s, x := r.server, r.call
	ready, admissionErr := hold.begin(r.ctx, s, x, attempt, provider, slot)
	if admissionErr != nil {
		return r.finish(AttemptOutcome[Result]{Err: admissionErr})
	}
	if !ready {
		return routeStep[Result]{then: tryNextSlot}
	}
	x.Plan.Budget.spent++
	x.preparation().activate(attempt)
	x.Plan.Leg.grantGeneration = 0
	fact := s.settle.newFact(x, attempt, slot, x.Plan.Budget.spent)
	// Streams can persist accounting before dispatch returns.
	fact.Retry, fact.Budgets = retry, hold.budgets
	x.Accounting.attemptRetry = retry
	if x.Accounting.guard.Engine != nil {
		x.Accounting.guard.StartAttempt(fact.GuardrailDecisions)
	}
	dispatchCtx, finishLease := hold.dispatchContext(r.ctx, s, x)
	fact, result, failure, authorityErr := dispatchWithLease(dispatchCtx, hold, r.adapter, s, x, attempt, provider, slot, fact)
	if x.Accounting.guard.Engine != nil {
		fact.GuardrailDecisions = x.Accounting.guard.FinishAttempt()
	}
	if completionErr, cancelled := hold.complete(r.ctx, s, x, attemptCompletion{fact: fact, failure: failure, authority: authorityErr, attempt: attempt, finishLease: finishLease}); completionErr != nil {
		return r.finish(AttemptOutcome[Result]{Err: completionErr, Cancelled: cancelled})
	}
	if failure == nil {
		return r.finish(AttemptOutcome[Result]{Result: result, Committed: fact.Committed})
	}
	return r.failed(provider, slot, retry, failure, fact.CredentialSource == "caller")
}

func (r routeRun[Result]) failed(provider *routing.Provider, slot routing.Slot, retry int, failure *AttemptFailure, callerCredential bool) routeStep[Result] {
	s, x := r.server, r.call
	if failure.class == classGuardrailBlocked {
		out := AttemptOutcome[Result]{Err: failure.Fault(), Committed: failure.committed}
		if failure.committed || failure.overall || failure.noRetry || x.Plan.Budget.fixed || x.Accounting.guard.Engine == nil {
			return r.finish(out)
		}
		// Once a block occurs, every later route, including selector delegates
		// and fallbacks after a different retry failure, must retain the checks.
		x.Plan.Budget.requiredGuards = x.Accounting.guard.Engine
		if wait, ok := s.retryWait(x, provider.ID, failure, retry, r.deadline); ok {
			if !pause(r.ctx, wait) {
				return routeStep[Result]{then: leaveRoute}
			}
			return routeStep[Result]{then: retrySlot}
		}
		// Never rotate credentials, try another target, or match exhausted.
		return r.finish(out, routing.FallbackGuardrailBlocked)
	}
	if failure.overall || !failoverAllowed(failure.class, failure.committed) {
		if failure.class != classPolicy {
			s.health.SkipSiblings(r.ctx, provider.ID, &slot, x.Plan.Leg.grantGeneration, failure.healthFailure(callerCredential))
		}
		out := AttemptOutcome[Result]{Err: failure.FaultForSurface(x.Identity.clientSurface()), Committed: failure.committed, Cancelled: failure.class == ClassCancelled}
		if failure.class == classContentFilter && !failure.committed {
			// A content filter refuses the request on every target of the
			// route; only a fallback route can serve it.
			return r.finish(out, routing.FallbackContentFilter)
		}
		return r.finish(out)
	}
	if wait, ok := s.retryWait(x, provider.ID, failure, retry, r.deadline); ok {
		// The slot is retried before it cools down, so the failure is
		// recorded against it only once.
		if !pause(r.ctx, wait) {
			return routeStep[Result]{then: leaveRoute}
		}
		return routeStep[Result]{then: retrySlot}
	}
	if s.health.SkipSiblings(r.ctx, provider.ID, &slot, x.Plan.Leg.grantGeneration, failure.healthFailure(callerCredential)) {
		return routeStep[Result]{then: tryNextTarget, seen: refusedBy(failure)}
	}
	return routeStep[Result]{then: tryNextSlot, seen: refusedBy(failure)}
}

func (r routeRun[Result]) exhausted(seen routeEvidence) (AttemptOutcome[Result], fallbackTrigger) {
	switch {
	case r.ctx.Err() != nil && errors.Is(context.Cause(r.ctx), context.DeadlineExceeded):
		return AttemptOutcome[Result]{Err: (&AttemptFailure{class: ClassTimeout}).Fault()}, fallbackTrigger{}
	case r.ctx.Err() != nil:
		return AttemptOutcome[Result]{Err: (&AttemptFailure{class: ClassCancelled}).Fault(), Cancelled: true}, fallbackTrigger{}
	}
	// Every attempt the route could make failed in a way another target, or
	// another route, might not.
	trigger := fallbackTrigger{
		conditions:   append(slices.Clone(seen.met), routing.FallbackExhausted),
		budgetModels: seen.budgetModels,
	}
	switch {
	case seen.last != nil:
		return AttemptOutcome[Result]{Err: seen.last.FaultForSurface(r.call.Identity.clientSurface())}, trigger
	case seen.unmeterable:
		// Every eligible target had a quota that could not be consulted.
		return AttemptOutcome[Result]{Err: quota.LimitsUnavailable()}, trigger
	}
	return AttemptOutcome[Result]{Err: fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider is currently able to serve `"+r.call.Plan.named().Slug+"`.")}, trigger
}

// retryWait reports how long to wait before retrying a failed attempt on the
// same slot, when the route's retry policy allows another try within the
// request's attempt budget and deadline. An open circuit ends retries.
func (s *Executor) retryWait(x *Run, providerID string, failure *AttemptFailure, retries int, deadline time.Time) (time.Duration, bool) {
	rule, ok := x.Plan.Leg.Route.Retry.Retries(failure.class)
	if !ok || retries >= rule.MaxRetries || x.Plan.Budget.spent >= x.Plan.Leg.budget || s.health.Open(providerID) {
		return 0, false
	}
	wait := rule.Backoff(retries+1, rand.Float64(), failure.retryAfter)
	if !deadline.IsZero() && s.Now().Add(wait).After(deadline) {
		return 0, false
	}
	return wait, true
}

// pause waits for d unless ctx ends first, reporting whether it waited.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// failoverAllowed reports whether a failure class may select another
// attempt when nothing has been committed to the client. Ambiguous work is
// terminal even without a committed response.
func failoverAllowed(class string, committed bool) bool {
	if committed {
		return false
	}
	switch class {
	case ClassConnect, ClassTimeout, classRateLimit, ClassUpstreamServer, ClassCredential, classContextWindow:
		return true
	}
	return false
}
