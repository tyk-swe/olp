package kernel

import (
	"context"
	"encoding/json"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"time"
)

func (s *Settlement) pendingGeneration(x *Run, fact *events.AttemptFact) (*events.Deferred, json.RawMessage, error) {
	current := *fact
	if decisions, active := x.Accounting.guard.DuringAttempt(); active {
		current.GuardrailDecisions = decisions
	}
	now := s.Now()
	return events.PendingHTTP(events.Envelope{
		SpanContext:  x.Identity.trace.SpanContext(),
		AccountingID: x.Identity.accountingID(), KeyID: x.Caller.keyID,
		AgentPrincipalID:     x.Caller.authority.DelegationAgentID,
		MemberPrincipalID:    x.Caller.authority.DelegationMemberID,
		DelegationPairDigest: x.Caller.authority.DelegationPairDigest,
		BudgetGroupID:        x.Caller.budgetGroupID, Attribution: x.Caller.attribution, EndUserDigest: x.Caller.endUserDigest,
		EvaluatorGuardrailID: x.lineage.evaluatorGuardrailID, GuardrailDecisions: x.Accounting.guard.Evidence(), Route: x.Plan.named().Slug,
		Operation: x.Identity.family.Operation(), Surface: x.Identity.family.Surface(),
		RuntimeGenerationID: x.Identity.release.Snapshot().Generation().ID,
		StartedAt:           x.Identity.startedAt, CompletedAt: now,
		Duration: now.Sub(x.Identity.startedAt),
		Attempts: x.Accounting.facts,
	}, current)
}

func (s *Settlement) PendingGenerationUsage(x *Run, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	pending, encoded, err := s.pendingGeneration(x, fact)
	if err != nil {
		return false
	}
	metadata["pending_usage"] = encoded
	x.Accounting.deferred = pending
	return true
}

func AttachGenerationHTTP(x *Run, resource *resources.Resource) error {
	return x.Accounting.deferred.Attach(resource)
}

func (s *Inference) bindGenerationReferences(ctx context.Context, x *Run) *fault.Error {
	bindings, failure := s.Refs.Bind(ctx, refs.GenerationRequest{
		Parsed: x.model.generation.parsed, KeyID: x.Caller.keyID, AllowProviderState: x.Caller.authority.Policy.AllowProviderState,
		Pin: x.Bindings.pin, Serving: x.Bindings.serving,
	}, func(ctx context.Context, resource *resources.Resource, doc *refs.DurableDocument) (refs.GenerationTarget, *fault.Error) {
		p, route, err := s.retained.AdmitDurable(ctx, x, x.Caller.authority, resource, doc, "generation", pinned.RetainedNewWork)
		if err != nil {
			return refs.GenerationTarget{}, err
		}
		target := refs.GenerationTarget{Provider: p.Provider, Model: p.Model, PublicModel: p.PublicModel}
		if resource.Kind != "context_cache" {
			authority := x.Caller.authority.WithRequestContext(x.Caller.attribution, x.Caller.authority.EndUserDigest)
			target.BudgetError = s.services.UnboundedPinLimits(authority, p, route)
		}
		return target, nil
	})
	if failure != nil || bindings == nil {
		return failure
	}
	x.Bindings.pin = bindings.Pin
	x.Bindings.serving, x.Bindings.servingSlot, x.Bindings.servingBinding = bindings.Serving, bindings.Slot, bindings.Model
	x.Bindings.providerState = x.Bindings.providerState || bindings.Conversation
	x.model.generation.parsed, x.model.generation.resources = bindings.Parsed, bindings
	return nil
}

func (s *Retained) ReserveGeneration(ctx context.Context, x *Run, authority keyauthority.Authority, bodyBytes int, route *routing.Route) *fault.Error {
	x.Input.SizedBody(bodyBytes)
	var e *fault.Error
	admitted := x.admissionLimits(authority)
	x.Accounting.lease, e = s.Admission.ReserveKey(ctx, admitted, x.keyRequest(x.Input.estimate, time.Duration(route.OverallTimeout)*time.Millisecond, quota.CostReservation{}))
	return e
}

func (s *Retained) GatePinnedGeneration(ctx context.Context, x *Run, p *Pin, operation string, replyBound int64) *fault.Error {
	x.Bindings.pinnedSlot = &p.Slot
	p.Attempt.Price = s.Runtime.RoutingInputs().Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, operation, s.Now())
	p.Attempt.Discount = s.Runtime.RoutingInputs().Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, s.Now())
	deadline, _ := ctx.Deadline()
	gate := s.executor.gateAttempt(ctx, x, p.Attempt, &p.Provider, &p.Slot, quota.GenerationDemand(x.Input.estimate, replyBound, 1), deadline)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	x.Plan.Leg.attempts, x.Plan.Leg.budget = []routing.Attempt{p.Attempt}, 1
	return nil
}

func (s *Retained) ReserveRetrieval(ctx context.Context, x *Run, authority keyauthority.Authority, route *routing.Route) *fault.Error {
	if e := s.ReserveState(ctx, x, authority, time.Duration(route.OverallTimeout)*time.Millisecond); e != nil {
		return e
	}
	x.Input.estimate = quota.ResourceEstimate
	return nil
}

func (s *Retained) GatePinnedRetrieval(ctx context.Context, x *Run, p *Pin) *fault.Error {
	x.Bindings.pinnedSlot = &p.Slot
	deadline, _ := ctx.Deadline()
	gate := s.executor.gateSlot(ctx, &p.Provider, &p.Slot, quota.CombinedDemand(quota.ResourceEstimate), deadline, "", "", 0)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

func ClassFailure(class string) *fault.Error {
	return (&AttemptFailure{class: class}).Fault()
}

func (e *PinnedExchange) AcceptUnfinished() {
	fact := e.Fact()
	fact.Class = ClassSuccess
	fact.ObserveUsage(fact.Usage, false)
	e.end()
}

func (s *Inference) responsesStateGate(ctx context.Context, x *Run, authority keyauthority.Authority, parsed *wire.Request) *fault.Error {
	route, found := x.Snapshot().LookupRoute(parsed.Route)
	state, failure := s.Refs.ResponseState(ctx, &authority, parsed, found && route.Strict())
	if failure != nil {
		return failure
	}
	if state.Request != nil {
		x.model.generation.parsed = state.Request
	}
	if !state.Retained {
		return nil
	}
	if state.Contract != nil {
		if _, _, failure := s.retained.AdmitStoredResponse(ctx, x, authority, state.Previous, state.Contract, pinned.RetainedNewWork); failure != nil {
			return failure
		}
		x.Bindings.serving = &state.Contract.Receipt.Serving
		x.Bindings.servingSlot = state.Previous.SlotID
		x.Bindings.servingBinding = state.Contract.Binding
	}
	x.Bindings.providerState = true
	if state.Previous != nil {
		x.Bindings.pin = state.Previous
	}
	return nil
}

func (s *Inference) pinAttempts(ctx context.Context, x *Run) *fault.Error {
	if x.Bindings.pin == nil {
		return nil
	}
	p, historical, e := s.retained.ResolveResource(ctx, x, x.Caller.authority, x.Bindings.pin, x.Identity.family.Operation(), pinned.RetainedNewWork)
	if e != nil {
		return e
	}
	if x.model.generation.continuation != nil && x.model.generation.continuation.ParentState != nil {
		if e := s.authorizeContinuationPin(ctx, x, x.model.generation.continuation.Parent, x.model.generation.continuation.ParentState, p); e != nil {
			return e
		}
	}
	view, slot, err := p.View(x.Identity.release.Snapshot(), historical, x.Caller.keyID, x.Identity.family.Operation(), x.Identity.family.Surface(), x.Input.mode)
	if err != nil {
		return err
	}
	route := view.Route(historical.Slug)
	x.Plan.historicalSnapshot = view
	x.Plan.Leg.Route = &route
	x.Plan.Leg.attempts = []routing.Attempt{p.Attempt}
	x.Plan.Leg.budget = 1
	x.Bindings.pinnedSlot = &slot
	return nil
}
