package kernel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
)

type SingleTarget struct {
	server   *Executor
	call     *Run
	Attempt  routing.Attempt
	provider *routing.Provider
	slots    []routing.Slot
}

type SingleAttempt struct {
	target SingleTarget
	hold   *dispatchHold
	Slot   routing.Slot
}

func (s *Executor) FirstPlannedTarget(x *Run) (SingleTarget, *fault.Error) {
	attempt := x.Plan.Leg.attempts[0]
	provider, ok := x.Identity.release.Snapshot().FindProvider(attempt.ProviderID)
	if !ok {
		return SingleTarget{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider is currently able to serve `"+x.Plan.Leg.Route.Slug+"`.")
	}
	if e := x.CheckCallerTarget(&provider, attempt.UpstreamModel); e != nil {
		return SingleTarget{}, e
	}
	slots := s.slots(x, attempt, &provider)
	if len(slots) == 0 {
		return SingleTarget{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider credential is currently able to serve `"+x.Plan.Leg.Route.Slug+"`.")
	}
	return SingleTarget{server: s, call: x, Attempt: attempt, provider: &provider, slots: slots}, nil
}

func (target SingleTarget) Admit(ctx context.Context, demand quota.TokenDemand, deadline time.Time) (*SingleAttempt, *fault.Error) {
	s, x := target.server, target.call
	used := 0
	unmeterable := false
	var last *AttemptFailure
	for _, slot := range target.slots {
		if used >= x.Plan.Leg.budget || ctx.Err() != nil {
			break
		}
		gate := s.gateAttempt(ctx, x, target.Attempt, target.provider, &slot, demand, deadline)
		switch gate.verdict {
		case gateExpired:
			return nil, (&AttemptFailure{class: ClassTimeout}).Fault()
		case gateDenied:
			return nil, singleAdmissionError(ctx, x, last, unmeterable)
		case gateRejected:
			used++
			x.Accounting.facts = append(x.Accounting.facts, s.core.settle.rejectedFact(x, target.Attempt, slot, used, gate.rejection))
			last = gate.rejection
			if gate.rejection.quota == quota.Connection || gate.rejection.quota == quota.Route {
				return nil, singleAdmissionError(ctx, x, last, unmeterable)
			}
		case gateUnmeterable:
			unmeterable = true
			if gate.quota == quota.Connection || gate.quota == quota.Route {
				return nil, singleAdmissionError(ctx, x, last, unmeterable)
			}
		case gateAdmitted:
			return &SingleAttempt{target: target, hold: gate.hold, Slot: slot}, nil
		}
	}
	return nil, singleAdmissionError(ctx, x, last, unmeterable)
}

func singleAdmissionError(ctx context.Context, x *Run, last *AttemptFailure, unmeterable bool) *fault.Error {
	switch {
	case ctx.Err() != nil && errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		return (&AttemptFailure{class: ClassTimeout}).Fault()
	case ctx.Err() != nil:
		return (&AttemptFailure{class: ClassCancelled}).Fault()
	case last != nil:
		return last.Fault()
	case unmeterable:
		return quota.LimitsUnavailable()
	}
	return fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider credential is currently able to serve `"+x.Plan.Leg.Route.Slug+"`.")
}

func (a *SingleAttempt) Settle(ctx context.Context) {
	x := a.target.call
	a.hold.settle(ctx, x.Accounting.dispatched, totalUsage(x.settledTokens()))
}

func (a *SingleAttempt) Release(ctx context.Context) {
	a.target.server.core.settle.ReleaseHold(ctx, a.hold)
}

func ExecuteSingle[T any](a *SingleAttempt, dispatch func(routing.Attempt, *routing.Provider, routing.Slot, events.AttemptFact) (events.AttemptFact, T, *AttemptFailure)) (T, *AttemptFailure) {
	target := a.target
	s, x := target.server, target.call
	planned := s.core.settle.newFact(x, target.Attempt, a.Slot, len(x.Accounting.facts)+1)
	planned.Budgets = a.hold.budgets
	fact, result, failure := dispatch(target.Attempt, target.provider, a.Slot, planned)
	x.Accounting.dispatched = failure == nil || failure.dispatched
	if x.Accounting.dispatched {
		x.Accounting.holds.Spend(a.hold.budgets, x.attemptBounds(target.Attempt))
	}
	x.Accounting.facts = append(x.Accounting.facts, fact)
	s.core.health.Record(target.provider.ID, fact, a.hold.probed)
	return result, failure
}

func (s *Executor) RecordProviderHealth(providerID string, fact events.AttemptFact, probed bool) {
	s.core.health.Record(providerID, fact, probed)
}

type BoundTarget struct {
	server   *Executor
	call     *Run
	Target   routing.Target
	Provider routing.Provider
	attempt  routing.Attempt
}

func (s *Executor) SelectBoundTarget(ctx context.Context, x *Run, operation, surface, mode string) (BoundTarget, *fault.Error) {
	target := x.Plan.Leg.Route.Targets[0]
	provider, ok := x.Snapshot().LookupProvider(target.ProviderID)
	if !ok || !provider.Enabled() {
		return BoundTarget{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "The bound connection is unavailable.")
	}
	options := s.core.plan.selectionOptions(ctx, x)
	options.CheckSlots = false
	plan, planErr := routing.Select(x.Snapshot(), x.Plan.Leg.Route.Slug, operation, surface, mode, x.Plan.Leg.affinity, options)
	if planErr != nil {
		return BoundTarget{}, selectionError(planErr, x.Plan.Leg.Route.Slug)
	}
	i := slices.IndexFunc(plan.Attempts, func(planned routing.Attempt) bool { return planned.TargetID == target.ID })
	if i < 0 {
		return BoundTarget{}, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, x.Plan.Leg.Route.Slug)
	}
	return BoundTarget{server: s, call: x, Target: target, Provider: provider.Clone(), attempt: plan.Attempts[i]}, nil
}

func (b BoundTarget) Admit(ctx context.Context, demand quota.TokenDemand, deadline time.Time) (*BoundAttempt, *fault.Error) {
	s, x := b.server, b.call
	unmeterable := false
	for _, candidate := range s.slots(x, b.attempt, &b.Provider) {
		gate := s.gateAttempt(ctx, x, b.attempt, &b.Provider, &candidate, demand, deadline)
		switch gate.verdict {
		case gateAdmitted:
			return &BoundAttempt{target: b, slot: candidate, hold: gate.hold}, nil
		case gateRejected:
			x.Accounting.facts = append(x.Accounting.facts, s.core.settle.rejectedFact(x, b.attempt, candidate, 1, gate.rejection))
			return nil, gate.rejection.Fault()
		case gateExpired:
			return nil, ClassFailure(ClassTimeout)
		case gateUnmeterable:
			unmeterable = true
		case gateDenied:
			return b.admitWithoutSlot(unmeterable)
		}
	}
	return b.admitWithoutSlot(unmeterable)
}

func (b BoundTarget) admitWithoutSlot(unmeterable bool) (*BoundAttempt, *fault.Error) {
	if unmeterable {
		return nil, quota.LimitsUnavailable()
	}
	if len(b.Provider.Slots) > 0 {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No credential slot is currently able to serve `"+b.call.Plan.Leg.Route.Slug+"`.")
	}
	return &BoundAttempt{target: b}, nil
}

type BoundAttempt struct {
	target BoundTarget
	slot   routing.Slot
	hold   *dispatchHold
}

func (b *BoundAttempt) Settle(ctx context.Context, settled *int64) {
	s, x := b.target.server, b.target.call
	if x.Accounting.dispatched && b.hold != nil {
		x.Accounting.holds.Spend(b.hold.budgets, x.attemptBounds(b.target.attempt))
	}
	s.core.sessions.SettleSessionHold(ctx, x, b.hold, settled)
}

func (b *BoundAttempt) Begin(ctx context.Context, req *http.Request, body []byte) (*http.Client, *events.AttemptFact, *fault.Error) {
	target := b.target
	s, x := target.server, target.call
	deadline, _ := ctx.Deadline()
	if e := s.core.plan.reserveSessionCost(ctx, x, x.Caller.authority, target.attempt, time.Until(deadline)); e != nil {
		return nil, nil, e
	}
	fact := s.core.settle.newFact(x, target.attempt, b.slot, 1, &target.Provider)
	fact.Mode = "unary"
	fact.PricingPinned = target.attempt.Price != nil
	if b.hold != nil {
		fact.Budgets = b.hold.budgets
	}
	x.Accounting.facts = append(x.Accounting.facts, fact)
	recorded := &x.Accounting.facts[len(x.Accounting.facts)-1]
	if err := s.core.services.applySlotCredential(ctx, x, req, target.Provider.Connector(), b.slot, body, &target.Provider, target.Target.ProviderModel); err != nil {
		recorded.Class, recorded.Duration = ClassCredential, s.Now().Sub(recorded.StartedAt)
		recorded.RecordEvidence(false)
		return nil, recorded, fault.ServerError(http.StatusBadGateway, "upstream_error", "The bound credential could not be applied.")
	}
	client, err := s.core.services.providerClient(ctx, x.Identity.release, &target.Provider, b.slot)
	if err != nil {
		recorded.Class, recorded.Duration = ClassCredential, s.Now().Sub(recorded.StartedAt)
		recorded.RecordEvidence(false)
		return nil, recorded, fault.ServerError(http.StatusBadGateway, "upstream_error", "The bound connection could not be reached.")
	}
	x.Accounting.dispatched = true
	return client, recorded, nil
}
