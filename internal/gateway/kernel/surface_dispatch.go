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
	Attempt  routing.Attempt
	Provider *routing.Provider
	Slots    []routing.Slot
}

type SingleSlotHold struct {
	hold *dispatchHold
	Slot routing.Slot
}

func (s *Server) FirstPlannedTarget(x *Call) (SingleTarget, *fault.Error) {
	attempt := x.attempts[0]
	provider, ok := x.request.release.Snapshot().LookupProvider(attempt.ProviderID)
	if !ok {
		return SingleTarget{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider is currently able to serve `"+x.Route.Slug+"`.")
	}
	if e := x.checkCallerTarget(&provider, attempt.UpstreamModel); e != nil {
		return SingleTarget{}, e
	}
	slots := s.slots(x, attempt, &provider)
	if len(slots) == 0 {
		return SingleTarget{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider credential is currently able to serve `"+x.Route.Slug+"`.")
	}
	return SingleTarget{Attempt: attempt, Provider: &provider, Slots: slots}, nil
}

func (s *Server) AdmitSingleTarget(ctx context.Context, x *Call, target SingleTarget, demand quota.TokenDemand, deadline time.Time) (*SingleSlotHold, *fault.Error) {
	used := 0
	unmeterable := false
	var last *AttemptFailure
	for _, slot := range target.Slots {
		if used >= x.budget || ctx.Err() != nil {
			break
		}
		gate := s.gateAttempt(ctx, x, target.Attempt, target.Provider, &slot, demand, deadline)
		switch gate.verdict {
		case gateExpired:
			return nil, (&AttemptFailure{class: ClassTimeout}).Fault()
		case gateDenied:
			return nil, s.singleAdmissionError(ctx, x, last, unmeterable)
		case gateRejected:
			used++
			x.facts = append(x.facts, s.rejectedFact(x, target.Attempt, slot, used, gate.rejection))
			last = gate.rejection
			if gate.rejection.quota == quota.Connection || gate.rejection.quota == quota.Route {
				return nil, s.singleAdmissionError(ctx, x, last, unmeterable)
			}
		case gateUnmeterable:
			unmeterable = true
			if gate.quota == quota.Connection || gate.quota == quota.Route {
				return nil, s.singleAdmissionError(ctx, x, last, unmeterable)
			}
		case gateAdmitted:
			return &SingleSlotHold{hold: gate.hold, Slot: slot}, nil
		}
	}
	return nil, s.singleAdmissionError(ctx, x, last, unmeterable)
}

func (s *Server) singleAdmissionError(ctx context.Context, x *Call, last *AttemptFailure, unmeterable bool) *fault.Error {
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
	return fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No provider credential is currently able to serve `"+x.Route.Slug+"`.")
}

func (s *Server) SettleSingleHold(ctx context.Context, x *Call, hold *SingleSlotHold) {
	if hold == nil || hold.hold == nil {
		return
	}
	hold.hold.settle(ctx, x.dispatched, totalUsage(x.settledTokens()))
}

func (s *Server) ReleaseSingleHold(ctx context.Context, hold *SingleSlotHold) {
	if hold == nil {
		return
	}
	s.ReleaseHold(ctx, hold.hold)
}

func (s *Server) NewSingleAttemptFact(x *Call, attempt routing.Attempt, hold *SingleSlotHold) events.AttemptFact {
	planned := s.newFact(x, attempt, hold.Slot, len(x.facts)+1)
	planned.Budgets = hold.hold.budgets
	return planned
}

func (s *Server) CompleteSingleAttempt(x *Call, hold *SingleSlotHold, attempt routing.Attempt, providerID string, fact events.AttemptFact, failure *AttemptFailure) {
	x.dispatched = failure == nil || failure.dispatched
	if x.dispatched {
		x.spendCaps(hold.hold.budgets, attempt)
	}
	x.facts = append(x.facts, fact)
	s.health.Record(providerID, fact, hold.hold.probed)
}

func (s *Server) RecordProviderHealth(providerID string, fact events.AttemptFact, probed bool) {
	s.health.Record(providerID, fact, probed)
}

func RateLimitedTarget(refusal *quota.TargetRefusal) *AttemptFailure {
	return rateLimitedTarget(refusal)
}

func (s *Server) SelectBoundTarget(ctx context.Context, x *Call, operation, surface, mode string) (Pin, *fault.Error) {
	target := x.Route.Targets[0]
	provider, ok := x.Snapshot().LookupProvider(target.ProviderID)
	if !ok || !provider.Enabled {
		return Pin{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "The bound connection is unavailable.")
	}
	options := s.selectionOptions(ctx, x)
	options.CheckSlots = false
	plan, planErr := routing.Select(x.Snapshot(), x.Route.Slug, operation, surface, mode, x.affinity, options)
	if planErr != nil {
		return Pin{}, selectionError(planErr, x.Route.Slug)
	}
	i := slices.IndexFunc(plan.Attempts, func(planned routing.Attempt) bool { return planned.TargetID == target.ID })
	if i < 0 {
		return Pin{}, selectionError(&routing.SelectionError{Code: routing.NoEligibleTargets}, x.Route.Slug)
	}
	return Pin{Target: target, Provider: provider, attempt: plan.Attempts[i]}, nil
}

func (s *Server) GateBoundPin(ctx context.Context, x *Call, p Pin, demand quota.TokenDemand, deadline time.Time) (Pin, *fault.Error) {
	unmeterable := false
	for _, candidate := range s.slots(x, p.attempt, &p.Provider) {
		gate := s.gateAttempt(ctx, x, p.attempt, &p.Provider, &candidate, demand, deadline)
		switch gate.verdict {
		case gateAdmitted:
			return Pin{Target: p.Target, Provider: p.Provider, attempt: p.attempt, Slot: candidate, Hold: gate.hold}, nil
		case gateRejected:
			x.facts = append(x.facts, s.rejectedFact(x, p.attempt, candidate, 1, gate.rejection))
			return Pin{}, gate.rejection.Fault()
		case gateExpired:
			return Pin{}, ClassFailure(ClassTimeout)
		case gateUnmeterable:
			unmeterable = true
		case gateDenied:
			return unslottedPin(x, p, unmeterable)
		}
	}
	return unslottedPin(x, p, unmeterable)
}

func unslottedPin(x *Call, p Pin, unmeterable bool) (Pin, *fault.Error) {
	if unmeterable {
		return Pin{}, quota.LimitsUnavailable()
	}
	if len(p.Provider.Slots) > 0 {
		return Pin{}, fault.ServerError(http.StatusServiceUnavailable, "upstream_unavailable", "No credential slot is currently able to serve `"+x.Route.Slug+"`.")
	}
	return p, nil
}

func (s *Server) SettleBoundPin(ctx context.Context, x *Call, p *Pin, settled *int64) {
	if p != nil {
		if x.dispatched && p.Hold != nil {
			x.spendCaps(p.Hold.budgets, p.attempt)
		}
		s.SettleSessionHold(ctx, x, p.Hold, settled)
	}
	s.SettleCaps(ctx, x)
}

func (s *Server) BeginDirectAttempt(ctx context.Context, x *Call, p Pin, req *http.Request, body []byte) (*http.Client, *events.AttemptFact, *fault.Error) {
	deadline, _ := ctx.Deadline()
	if e := s.reserveSessionCost(ctx, x, x.authority, p.attempt, time.Until(deadline)); e != nil {
		return nil, nil, e
	}
	fact := s.newFact(x, p.attempt, p.Slot, 1, &p.Provider)
	fact.Mode = "unary"
	fact.PricingPinned = p.attempt.Price != nil
	if p.Hold != nil {
		fact.Budgets = p.Hold.budgets
	}
	x.facts = append(x.facts, fact)
	recorded := &x.facts[len(x.facts)-1]
	if err := s.applySlotCredential(ctx, x, req, p.Provider.Connector(), p.Slot, body, &p.Provider, p.Target.ProviderModel); err != nil {
		recorded.Class, recorded.Duration = ClassCredential, s.Now().Sub(recorded.StartedAt)
		recorded.RecordEvidence(false)
		return nil, recorded, fault.ServerError(http.StatusBadGateway, "upstream_error", "The bound credential could not be applied.")
	}
	client, err := s.providerClient(ctx, x.request.release, &p.Provider, p.Slot)
	if err != nil {
		recorded.Class, recorded.Duration = ClassCredential, s.Now().Sub(recorded.StartedAt)
		recorded.RecordEvidence(false)
		return nil, recorded, fault.ServerError(http.StatusBadGateway, "upstream_error", "The bound connection could not be reached.")
	}
	x.dispatched = true
	return client, recorded, nil
}
