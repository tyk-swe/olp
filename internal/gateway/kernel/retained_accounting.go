package kernel

import (
	"context"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"time"
)

func (x *Bindings) freeRetainedControl() bool {
	return x.retainedAdmission != nil && x.retainedAdmission.Free
}

func (x *Bindings) unpricedRetainedControl() bool {
	return x.retainedAdmission == nil && !x.retained.Metered
}

func (x *Bindings) HousekeepingOperation(operation string) {
	x.retainedOperation = operation
	x.retained = pinned.Operation{Use: pinned.RetainedHousekeeping, Tokenless: true}
}

func (x *Run) BeginRetainedUpload(operation string) {
	x.Bindings.retainedOperation = operation
	x.Input.mode = "unary"
	x.Caller.actor = "api_key_resource"
	x.Bindings.retained = pinned.Operation{Use: pinned.RetainedNewWork, Tokenless: true}
}

func (x *Bindings) MarkRetainedDisplayChange() {
	x.retained = pinned.Operation{Use: pinned.RetainedHousekeeping}
}

func (x *Input) EstimateRetainedBody(bodyBytes int) {
	x.estimate = int64(bodyBytes)
}

func (x *Accounting) JoinLease(lease *admission.Lease) {
	if x.lease == nil {
		x.lease = lease
		return
	}
	x.lease.Join(lease)
}

func (x *Bindings) bindRetainedAdmission(p *Pin, plan pinned.AdmissionPlan) {
	x.retainedAdmission = &plan
	p.Attempt = plan.Attempt
}

func (s *Retained) AdmitRetainedRequest(ctx context.Context, x *Run, a keyauthority.Authority, p *Pin, route *routing.Route, deferred bool) *fault.Error {
	admission, err := s.PrepareRetainedAdmission(x, p, deferred)
	if err != nil {
		return err
	}
	x.Bindings.bindRetainedAdmission(p, admission)
	if err := s.ReserveState(ctx, x, a, time.Duration(route.OverallTimeout)*time.Millisecond); err != nil {
		return err
	}
	if _, err := s.reserveRetainedCost(ctx, x, p, route); err != nil {
		return err
	}
	return s.GateRetainedSlot(ctx, x, p, route)
}

func (s *Retained) retainedPricing(x *Run) pinned.Pricing {
	if x.Pricing.routingInputs == nil && s.Runtime != nil {
		x.Pricing.routingInputs = s.Runtime.RoutingInputs()
	}
	return pinned.Pricing{Inputs: x.Pricing.routingInputs, StartedAt: x.Identity.startedAt, Operation: x.OperationName()}
}

func (s *Retained) PrepareRetainedAdmission(x *Run, p *Pin, deferred bool) (pinned.AdmissionPlan, *fault.Error) {
	if p.Provider.CredentialSource == "caller" {
		return pinned.AdmissionPlan{}, fault.PolicyUnavailable("unsupported_provider_credentials", "Retained resources require managed provider credentials.")
	}
	if deferred {
		current := x.Caller.authority.WithRequestContext(x.Caller.attribution, x.Caller.authority.EndUserDigest)
		if err := p.DeferredLimits(current, x.Plan.Leg.Route, s.services.currentView(), x.OperationName()); err != nil {
			return pinned.AdmissionPlan{}, err
		}
	}
	return p.Plan(s.retainedPricing(x), x.Bindings.retained.Use, x.attemptBounds)
}

func (s *Retained) reserveRetainedCost(ctx context.Context, x *Run, p *Pin, route *routing.Route) (quota.Bounds, *fault.Error) {
	s.plan.refreshCommitments(x)
	bounds := x.attemptBounds(p.Attempt)
	if x.Accounting.lease == nil || !x.costBudgeted(x.Caller.authority) || bounds.Cost.IsZero() && bounds.Charge.IsZero() {
		return bounds, nil
	}
	hold := x.Accounting.holds.Including(bounds).Reservation(x.Identity.accountingID())
	return bounds, s.Admission.GrowCost(ctx, x.Accounting.lease, hold, time.Duration(route.OverallTimeout)*time.Millisecond)
}

func (s *Retained) reserveRetainedCostForEntry(ctx context.Context, x *Run, p *Pin, route *routing.Route, plan pinned.AdmissionPlan) (quota.Bounds, *fault.Error) {
	x.mu.Lock()
	s.plan.refreshCommitments(x)
	bounds := x.attemptBoundsForRoute(p.Attempt, route)
	lease := x.Accounting.lease
	admitted := plan.Authority(x.Caller.authority.WithRequestContext(x.Caller.attribution, x.Caller.authority.EndUserDigest), x.CallerCostExempt())
	costBudgeted := admitted.LimitsFor(route.Slug).CostBudgeted()
	if lease == nil || !costBudgeted || bounds.Cost.IsZero() && bounds.Charge.IsZero() {
		x.mu.Unlock()
		return bounds, nil
	}
	hold := x.Accounting.holds.Including(bounds).Reservation(x.Identity.accountingID())
	x.mu.Unlock()

	ttl := time.Duration(route.OverallTimeout) * time.Millisecond
	x.Accounting.costGrowMu.Lock()
	err := s.Admission.GrowCost(ctx, lease, hold, ttl)
	x.Accounting.costGrowMu.Unlock()
	return bounds, err
}

func (s *Retained) BatchAccount(x *Run, p *Pin) pinned.BatchAccount {
	now := s.Now()
	inputs := s.Runtime.RoutingInputs()
	fact := s.settle.buildFact(x, p.Attempt, p.Slot, 1, now, inputs, &p.Provider)
	if p.Hold != nil {
		fact.Budgets = append([]string(nil), p.Hold.budgets...)
	}
	accountingID := x.Identity.accountingID()
	return pinned.BatchAccount{
		Route: x.Plan.Leg.Route, Binding: &p.Binding, Inputs: inputs, Fact: fact,
		Envelope: events.Envelope{
			SpanContext: x.Identity.trace.SpanContext(),
			RequestID:   accountingID, AccountingID: accountingID, KeyID: x.Caller.keyID,
			AgentPrincipalID: x.Caller.authority.DelegationAgentID, MemberPrincipalID: x.Caller.authority.DelegationMemberID,
			DelegationPairDigest: x.Caller.authority.DelegationPairDigest,
			EndUserDigest:        x.Caller.endUserDigest, Origin: usage.OriginBatchSettlement, ParentRequestID: accountingID,
			BudgetGroupID: x.Caller.budgetGroupID, Attribution: x.Caller.attribution,
			EvaluatorGuardrailID: x.lineage.evaluatorGuardrailID, GuardrailDecisions: x.Accounting.guard.Evidence(),
			Route: x.Plan.Leg.Route.Slug, RouteRevisionID: x.Plan.Leg.Route.RevisionID,
			RuntimeGenerationID: x.Identity.release.Snapshot().Generation().ID, StartedAt: now, CompletedAt: now,
		},
	}
}
