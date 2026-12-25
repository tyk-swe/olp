package kernel

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

// gateVerdict is the shared pre-dispatch decision for one candidate slot.
type gateVerdict int

const (
	// gateSkip marks a slot unusable at dispatch time — a credential no longer
	// eligible or cooled since the plan ranked it — so the sibling slot is tried.
	gateSkip gateVerdict = iota
	// gateDenied means the provider circuit refused its half-open probe, a
	// decision every sibling credential on the endpoint shares.
	gateDenied
	// gateRejected carries a quota refusal the request budget pays for.
	gateRejected
	// gateUnmeterable marks a target whose mandatory quota cannot be
	// consulted; it is passed over rather than served unmetered.
	gateUnmeterable
	// gateExpired reports the route deadline is spent; the request stops.
	gateExpired
	// gateAdmitted owns the quota reservation and any half-open probe the
	// dispatch must settle.
	gateAdmitted
)

// gateResult carries one candidate slot's verdict plus the resources or the
// refusal attached to it.
type gateResult struct {
	verdict   gateVerdict
	rejection *AttemptFailure // gateRejected: the refusing quota
	hold      *dispatchHold   // gateAdmitted: the resources to settle
	quota     string          // gateUnmeterable: the unreadable cap's scope
}

// dispatchHold owns what one admitted slot holds until its upstream attempt
// settles: the target quota reservation and, while the provider circuit is
// recovering, the exclusive half-open probe.
type dispatchHold struct {
	provider    string
	reservation *quota.TargetReservation
	modelLease  *admission.Lease
	modelLog    *slog.Logger
	probed      bool
	settled     bool
	budgets     []string
	demand      quota.TokenDemand
	pinned      []*PinnedExchange
}

// gateAttempt adds request spend caps to the shared slot admission boundary.
// Its hold carries the owners that accounting and settlement must charge.
func (s *Executor) gateAttempt(ctx context.Context, x *Run, attempt routing.Attempt, provider *routing.Provider, slot *routing.Slot, demand quota.TokenDemand, deadline time.Time) gateResult {
	return s.gateAttemptForRoute(ctx, x, attempt, x.Plan.Leg.Route, provider, slot, demand, deadline, x.Bindings.freeRetainedControl())
}

func (s *Executor) gateAttemptForRoute(ctx context.Context, x *Run, attempt routing.Attempt, route *routing.Route, provider *routing.Provider, slot *routing.Slot, demand quota.TokenDemand, deadline time.Time, freeControl bool) gateResult {
	if route == nil {
		return gateResult{verdict: gateUnmeterable, quota: quota.Route}
	}
	if end, ok := ctx.Deadline(); ok && (deadline.IsZero() || end.Before(deadline)) {
		deadline = end
	}
	if deadline.IsZero() {
		deadline = s.Now().Add(time.Duration(route.OverallTimeout) * time.Millisecond)
	}
	if ctx.Err() != nil || time.Until(deadline) < time.Millisecond {
		return gateResult{verdict: gateExpired}
	}
	var caps quota.CapResult
	if !freeControl && !(x.CallerCostExempt() && provider.CredentialSource == "caller") {
		if x.model.workflow != nil {
			// The workflow debit owns the supply and caller cost holds.
			for _, owner := range quota.AttemptCaps(route, provider, slot) {
				if owner.Limits != nil {
					caps.Owners = append(caps.Owners, owner.ID)
				}
			}
		} else {
			x.mu.Lock()
			x.Pricing.commitmentsAt = s.Now()
			caps = x.Accounting.holds.Reserve(ctx, s.Admission, quota.AttemptCaps(route, provider, slot), x.Identity.accountingID(), deadline, func() rates.Cost { return x.attemptBoundsForRoute(attempt, route).Cost })
			x.mu.Unlock()
		}
	}
	if caps.Refusal != nil {
		return gateResult{verdict: gateRejected, rejection: &AttemptFailure{class: classBudget, quota: caps.Quota, retryAfter: caps.Refusal.RetryAfter}}
	}
	if caps.Quota != "" {
		return gateResult{verdict: gateUnmeterable, quota: caps.Quota}
	}
	gate := s.gateSlot(ctx, provider, slot, demand, deadline, x.lineage.priority, attempt.UpstreamModel, generationOrdinal(x))
	if gate.hold == nil {
		return gate
	}
	gate.hold.budgets = caps.Owners
	if !freeControl && attempt.UpstreamModel != "" && x.Caller.authority.ID != "" && x.Caller.authority.Policy.ModelLimits[attempt.UpstreamModel].Limited() {
		failure := s.reserveModel(ctx, x, route, attempt, gate.hold, deadline)
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			s.core.settle.ReleaseHold(ctx, gate.hold)
			return gateResult{verdict: gateExpired}
		}
		if failure != nil {
			s.core.settle.ReleaseHold(ctx, gate.hold)
			if failure.Status == http.StatusServiceUnavailable {
				return gateResult{verdict: gateUnmeterable, quota: quota.Model}
			}
			class := classRateLimit
			if failure.Code == "budget_exhausted" {
				class = classBudget
			}
			return gateResult{verdict: gateRejected, rejection: &AttemptFailure{class: class, quota: quota.Model, retryAfter: failure.RetryAfter, faultErr: failure}}
		}
	}
	return gate
}

func generationOrdinal(x *Run) int64 {
	if x.Identity.release == nil {
		return 0
	}
	snapshot := x.Identity.release.Snapshot()
	if snapshot == nil {
		return 0
	}
	return snapshot.Generation().Ordinal
}

// settle reconciles and releases the quota reservation once the attempt has
// ended. It runs at most once so a pre-dispatch release cannot double-refund.
func (h *dispatchHold) settle(ctx context.Context, dispatched bool, usage *admission.TokenUsage) {
	if h == nil || h.settled {
		return
	}
	h.settled = true
	h.reservation.Settle(ctx, dispatched, usage)
	if h.modelLease != nil {
		quota.SettleLease(ctx, h.modelLease, dispatched, usage, h.modelLog)
	}
}

func totalUsage(actual *int64) *admission.TokenUsage {
	if actual == nil {
		return nil
	}
	return &admission.TokenUsage{Total: *actual}
}

// releaseHold abandons an admitted slot before its dispatch: the quota
// reservation is refunded in full and a held half-open probe is released so
// a sibling can still try the recovering endpoint.
func (s *Settlement) ReleaseHold(ctx context.Context, hold *dispatchHold) {
	if hold == nil {
		return
	}
	hold.settle(ctx, false, nil)
	if hold.probed {
		hold.probed = false
		s.core.health.ReleaseProbe(hold.provider)
	}
}

func (s *Sessions) SettleSession(ctx context.Context, x *Run, p *Pin) {
	s.FinishSessionDebit(ctx, x, x.Accounting.Failure != nil)
	settled := sessionSettlement(x)
	if p != nil {
		s.SettleSessionHold(ctx, x, p.Hold, settled)
	}
	s.core.settle.reconcile(ctx, x, settled)
}

func (s *Sessions) FinishObservedSession(ctx context.Context, x *Run, p *Pin, observed *wire.Usage, pending, rejected bool, failure *fault.Error, failureClass string) {
	if fact := x.Accounting.LastAttemptFact(); fact != nil {
		if fact.Interaction != nil {
			if observed != nil {
				fact.Interaction.ClientState = usage.ClientPartial
			}
			if failure == nil || rejected {
				fact.Interaction.UpstreamState = upstream.Terminal
				fact.Interaction.ClientState = usage.ClientTerminal
			} else {
				fact.Interaction.UpstreamState = upstream.Unknown
			}
		}
		if observed != nil {
			fact.Usage = observed
			fact.UsageObserved = true
			fact.UsageComplete = failure == nil && !pending
			fact.BillingUncertain = !fact.UsageComplete
		} else if x.Accounting.dispatched && !rejected {
			fact.UsageComplete = false
			fact.BillingUncertain = true
		}
		if failure != nil && fact.Class == "success" {
			fact.Class = failureClass
		}
	}
	status := http.StatusOK
	var out *Outcome
	if failure != nil {
		x.Accounting.Failure = failure
		status = failure.Status
		out = &Outcome{Err: failure, Committed: x.Accounting.dispatched}
	} else {
		out = &Outcome{Committed: true}
	}
	s.core.settle.Finish(x, out, status)
	settled := sessionSettlement(x)
	s.SettleSessionHold(ctx, x, p.Hold, settled)
	s.core.settle.reconcile(ctx, x, settled)
}

func sessionSettlement(x *Run) *int64 {
	if !x.Accounting.dispatched {
		return new(int64(0))
	}
	actual := quota.TotalTokens(x.Accounting.usage())
	if len(x.Accounting.facts) == 0 || !x.Accounting.facts[len(x.Accounting.facts)-1].BillingUncertain {
		return actual
	}
	if actual == nil {
		return new(x.Input.estimate)
	}
	return new(max(x.Input.estimate, *actual))
}

func (s *Sessions) SettleSessionHold(ctx context.Context, x *Run, hold *dispatchHold, actual *int64) {
	if hold == nil {
		return
	}
	hold.settle(ctx, x.Accounting.dispatched, totalUsage(actual))
	if !hold.probed {
		return
	}
	hold.probed = false
	if x.Accounting.dispatched && len(x.Accounting.facts) > 0 {
		s.core.health.Record(hold.provider, x.Accounting.facts[len(x.Accounting.facts)-1], true)
		return
	}
	s.core.health.ReleaseProbe(hold.provider)
}

type attemptCompletion struct {
	fact        events.AttemptFact
	failure     *AttemptFailure
	authority   *fault.Error
	attempt     routing.Attempt
	finishLease func() *fault.Error
}

func (h *dispatchHold) begin(ctx context.Context, s *Executor, x *Run, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot) (bool, *fault.Error) {
	if !x.servingAllowed(provider, attempt.TargetID, attempt.UpstreamModel, slot, true) {
		s.core.settle.ReleaseHold(ctx, h)
		return false, nil
	}
	if x.model.workflow == nil {
		return true, nil
	}
	authority, err := s.core.sessions.checkWorkflowAuthority(ctx, x, x.Plan.Leg.Route, "")
	if err != nil {
		s.core.settle.ReleaseHold(ctx, h)
		return false, err
	}
	x.Accounting.sessionDebit = nil
	caps := quota.AttemptCaps(x.Plan.Leg.Route, provider, &slot)
	if x.CallerCostExempt() && provider.CredentialSource == "caller" {
		caps = [3]quota.CappedOwner{}
	}
	if err := s.core.sessions.reserveSessionDebit(ctx, x, *authority, attempt, caps[:]); err != nil {
		s.core.settle.ReleaseHold(ctx, h)
		return false, err
	}
	return true, nil
}

func (h *dispatchHold) authorize(ctx context.Context, s *Executor, x *Run) (context.Context, func() *fault.Error, *fault.Error) {
	if x.Caller.authority.TaskCapability != nil {
		admitter := s.taskAttempts
		ok := admitter != nil
		var err error
		if ok {
			err = admitter.AdmitTaskCapabilityAttempt(ctx, x.Caller.authority, "inference", x.Plan.Leg.Route.Slug, x.Plan.Leg.Route.RevisionID, x.Plan.Leg.Route.ProjectID, x.Identity.accountingID())
		}
		if !ok || err != nil {
			if errors.Is(err, release.ErrTaskAttemptLimit) {
				return ctx, nil, &fault.Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "task_limit_exceeded", Message: "The task attempt limit was exceeded."}
			}
			return ctx, nil, fault.PermissionError("permission_denied", "The task capability is no longer authorized.")
		}
	}
	if x.model.workflow == nil {
		return ctx, func() *fault.Error { return nil }, nil
	}
	dispatchCtx, finish := s.core.sessions.monitorWorkflowAuthority(ctx, x, "")
	return dispatchCtx, finish, nil
}

func (h *dispatchHold) dispatchContext(ctx context.Context, s *Executor, x *Run) (context.Context, func() *fault.Error) {
	if x.model.workflow == nil {
		return ctx, func() *fault.Error { return nil }
	}
	return s.core.flow.MonitorModelLease(ctx, x.Accounting.sessionDebit)
}

func (h *dispatchHold) complete(ctx context.Context, s *Executor, x *Run, completion attemptCompletion) (*fault.Error, bool) {
	dispatched := completion.failure == nil || completion.failure.dispatched
	x.Accounting.dispatched = x.Accounting.dispatched || dispatched
	x.Accounting.stepDispatched = x.Accounting.stepDispatched || dispatched
	h.settle(ctx, dispatched, quota.SettledAttemptUsage(&completion.fact, h.demand))
	if dispatched {
		x.Accounting.holds.Spend(h.budgets, x.attemptBounds(completion.attempt))
	}
	x.Accounting.facts = append(x.Accounting.facts, completion.fact)
	s.core.health.Record(h.provider, completion.fact, h.probed)
	h.probed = false
	if x.model.workflow == nil {
		return completion.authority, false
	}
	if completion.failure == nil {
		settlementErr := s.core.flow.SettleModelAttempt(ctx, x.attemptEnvelope(completion.fact.Status, s.Now()), x.Accounting.sessionDebit)
		leaseErr := completion.finishLease()
		if settlementErr != nil {
			return settlementErr, false
		}
		if leaseErr != nil {
			return leaseErr, false
		}
		return completion.authority, false
	}
	var releaseErr *fault.Error
	if completion.failure.dispatched {
		s.core.flow.MarkUnknown(ctx, x.Accounting.sessionDebit)
	} else {
		releaseErr = s.core.sessions.abandonDebit(ctx, x)
	}
	leaseErr := completion.finishLease()
	if releaseErr != nil {
		return releaseErr, false
	}
	if leaseErr != nil {
		return leaseErr, false
	}
	if completion.authority != nil {
		return completion.authority, false
	}
	if completion.failure.dispatched {
		return completion.failure.Fault(), completion.failure.class == ClassCancelled
	}
	return nil, false
}

// gateSlot is the shared pre-dispatch boundary every new upstream attempt
// crosses — ordinary inference, media, and durable video create alike. A slot
// list filtered before an earlier call is not authority for a later sibling,
// so each candidate is revalidated in slot order: live API and network
// credential eligibility, the route deadline, the distributed or local cooldown,
// connection and slot quota reservations, and the provider circuit's exclusive
// half-open probe. An admitted slot's hold carries the reservation and the probe
// until the attempt settles or releaseHold abandons them before dispatch.
func (s *Executor) gateSlot(ctx context.Context, provider *routing.Provider, slot *routing.Slot, demand quota.TokenDemand, deadline time.Time, priority string, model string, generation int64) gateResult {
	// Authority can change while an earlier credential attempt is pending.
	if connectors.SecretRequired(provider.AuthMode) && slot.CredentialID != nil && s.Runtime.Eligibility(*slot.CredentialID) != routing.Eligible {
		return gateResult{verdict: gateSkip}
	}
	if provider.Network != nil && provider.Network.CredentialID != "" && s.Runtime.Eligibility(provider.Network.CredentialID) != routing.Eligible {
		return gateResult{verdict: gateSkip}
	}
	// attempt.Timeout bounds first-byte/idle waits, not the lifetime of a
	// stream. Hold concurrency through the overall deadline.
	ttl := time.Until(deadline)
	if ttl <= 0 {
		// The route deadline is spent, so there is no window left to reserve
		// and nothing further to try.
		return gateResult{verdict: gateExpired}
	}
	// A cooldown another replica recorded is read here rather than while the
	// slots are ranked, so a limiter answering slowly costs one round trip
	// per slot actually tried instead of one per candidate slot.
	if s.core.health.Cooling(ctx, provider.ID, slot) {
		return gateResult{verdict: gateSkip}
	}
	reservation, rejection, skip := s.Admission.ReserveTarget(ctx, provider, slot, demand, ttl, priority, model, generation)
	if skip {
		return gateResult{verdict: gateUnmeterable}
	}
	if rejection != nil {
		return gateResult{verdict: gateRejected, rejection: RateLimitedTarget(rejection)}
	}
	probed, granted := s.core.health.Claim(provider.ID)
	if !granted {
		reservation.Settle(ctx, false, nil)
		return gateResult{verdict: gateDenied}
	}
	return gateResult{verdict: gateAdmitted, hold: &dispatchHold{provider: provider.ID, reservation: reservation, probed: probed, demand: demand}}
}

func (f *AttemptFailure) healthFailure(caller bool) health.Failure {
	return health.Failure{Class: f.class, Status: f.Status, RetryAfter: f.retryAfter, CredentialRefused: f.credentialRefused, CallerCredential: caller, Dispatched: f.dispatched}
}

func (s *Services) GrantRefreshed(providerID, credentialID string) {
	s.core.health.GrantRefreshed(providerID, credentialID)
}

func RateLimitedTarget(refusal *quota.TargetRefusal) *AttemptFailure {
	return &AttemptFailure{class: classRateLimit, quota: refusal.Quota, dimension: refusal.Dimension, retryAfter: refusal.RetryAfter}
}
