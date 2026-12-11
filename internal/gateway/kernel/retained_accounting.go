package kernel

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type retainedUsage uint8

const (
	retainedTokenUsage retainedUsage = iota
	retainedTokenlessUsage
)

type retainedBilling uint8

const (
	retainedUnpriced retainedBilling = iota
	retainedMeteredWork
	retainedPriced
	retainedFree
)

type retainedOperation struct {
	use     RetainedUse
	usage   retainedUsage
	billing retainedBilling
}

type RetainedAdmissionPlan struct {
	attempt routing.Attempt
	billing retainedBilling
}

func retainedOperationForAction(action string) retainedOperation {
	switch action {
	case "list", "get", "delete", "cancel", "content":
		return retainedOperation{use: RetainedHousekeeping}
	default:
		return retainedOperation{use: RetainedNewWork}
	}
}

func (p RetainedAdmissionPlan) authority(authority keyauthority.Authority, costExempt bool) keyauthority.Authority {
	if p.billing == retainedFree {
		return quota.RequestRateAuthority(authority, false)
	}
	if costExempt {
		return quota.WithoutCostBudgets(authority)
	}
	return authority
}

func (x *Call) freeRetainedControl() bool {
	return x.retainedAdmission != nil && x.retainedAdmission.billing == retainedFree
}

func (x *Call) unpricedRetainedControl() bool {
	return x.retainedAdmission == nil && x.retained.billing != retainedMeteredWork
}

// An initially free page may need paid reads after provider tombstones are
// removed. Add cost leases without reserving its request rates a second time.
func (s *Server) AdmitRetainedPageCost(ctx context.Context, x *Call, authority keyauthority.Authority, ttl time.Duration) *fault.Error {
	current := retainedCostAuthority(authority.WithRequestContext(x.attribution, authority.EndUserDigest))
	current.Policy.RouteLimits = nil // each route has its own page lease
	lease, failure := s.deps.Admission.ReserveKey(ctx, current, x.clientSurface(), ResourceEstimate, ttl)
	if failure != nil {
		return failure
	}
	x.JoinLease(lease)
	return nil
}

func retainedCostAuthority(authority keyauthority.Authority) keyauthority.Authority {
	return quota.FilterAuthorityLimits(authority, quota.LimitFilter{Budgets: true})
}

func (x *Call) HousekeepingOperation(operation string) {
	x.operationOverride = operation
	x.retained = retainedOperation{use: RetainedHousekeeping, usage: retainedTokenlessUsage}
}

func (x *Call) BeginRetainedResource(operation string) {
	x.operationOverride = operation
	x.mode = "unary"
	x.actor = "api_key_resource"
}

func (x *Call) BeginRetainedAction(operation, action string) {
	x.BeginRetainedResource(operation)
	x.retained = retainedOperationForAction(action)
}

func (x *Call) BeginRetainedWork(operation string) {
	x.BeginRetainedResource(operation)
	x.retained = retainedOperation{use: RetainedNewWork, billing: retainedMeteredWork}
}

func (x *Call) BeginRetainedUpload(operation string) {
	x.BeginRetainedResource(operation)
	x.retained = retainedOperation{use: RetainedNewWork, usage: retainedTokenlessUsage}
}

func (x *Call) MarkRetainedDisplayChange() {
	x.retained = retainedOperation{use: RetainedHousekeeping}
}

func (x *Call) EstimateRetainedBody(bodyBytes int) {
	x.estimate = int64(bodyBytes)
}

func (x *Call) JoinLease(lease *admission.Lease) {
	if x.lease == nil {
		x.lease = lease
		return
	}
	x.lease.Join(lease)
}

func (x *Call) bindRetainedAdmission(p *Pin, plan RetainedAdmissionPlan) {
	x.retainedAdmission = &plan
	p.attempt = plan.attempt
}

func (s *Server) AdmitRetainedRequest(ctx context.Context, x *Call, a keyauthority.Authority, p *Pin, route *routing.Route, deferred bool) *fault.Error {
	admission, err := s.PrepareRetainedAdmission(x, p, deferred)
	if err != nil {
		return err
	}
	x.bindRetainedAdmission(p, admission)
	if err := s.ReserveState(ctx, x, a, time.Duration(route.OverallTimeout)*time.Millisecond); err != nil {
		return err
	}
	if err := s.reserveRetainedCost(ctx, x, p, route); err != nil {
		return err
	}
	return s.GateRetainedSlot(ctx, x, p, route)
}

func (s *Server) PrepareRetainedAdmission(x *Call, p *Pin, deferred bool) (RetainedAdmissionPlan, *fault.Error) {
	if p.Provider.CredentialSource == "caller" {
		return RetainedAdmissionPlan{}, PolicyUnavailable("unsupported_provider_credentials", "Retained resources require managed provider credentials.")
	}
	if deferred {
		if err := s.retainedUnboundedLimits(x, p); err != nil {
			return RetainedAdmissionPlan{}, err
		}
	}
	if x.routingInputs == nil && s.deps.Runtime != nil {
		x.routingInputs = s.deps.Runtime.RoutingInputs()
	}
	if x.routingInputs == nil || x.request.startedAt.Sub(x.routingInputs.RefreshedAt()) > signals.PerformanceMaxAge {
		return RetainedAdmissionPlan{}, fault.ServerError(http.StatusServiceUnavailable, "pricing_unavailable", "Current resource pricing is unavailable; retry shortly.")
	}
	attempt := p.attempt
	attempt.Price = x.routingInputs.Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, x.OperationName(), x.request.startedAt)
	attempt.Discount = x.routingInputs.Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, x.request.startedAt)
	if x.retained.use == RetainedHousekeeping {
		bound := x.attemptCostBound(attempt)
		charge := x.attemptChargeBound(attempt, bound)
		if bound.IsZero() && charge.IsZero() {
			return RetainedAdmissionPlan{attempt: attempt, billing: retainedFree}, nil
		}
	}
	return RetainedAdmissionPlan{attempt: attempt, billing: retainedPriced}, nil
}

func (s *Server) reserveRetainedCost(ctx context.Context, x *Call, p *Pin, route *routing.Route) *fault.Error {
	s.refreshCommitments(x)
	if x.routingInputs == nil && s.deps.Runtime != nil {
		x.routingInputs = s.deps.Runtime.RoutingInputs()
	}
	if x.lease == nil || !x.costBudgeted(x.authority) {
		return nil
	}
	bound := x.attemptCostBound(p.attempt)
	charge := x.attemptChargeBound(p.attempt, bound)
	if bound.IsZero() && charge.IsZero() {
		return nil
	}
	// GrowCost replaces the reservation with the supplied total, so a
	// collection page must reserve what its earlier reads already
	// dispatched (tracked in spentCost/spentCharge by spendCaps) plus
	// this read, not just this read alone.
	total := x.spentCost.Add(bound)
	totalCharge := x.spentCharge.Add(charge)
	return s.growCost(ctx, x.lease, total.String(), totalCharge.String(), x.request.accountingID(), time.Duration(route.OverallTimeout)*time.Millisecond)
}

func (s *Server) retainedUnboundedLimits(x *Call, p *Pin) *fault.Error {
	if x.Route == nil {
		return fault.ServerError(503, "provider_state_unavailable", "A retained operation requires a pinned route.")
	}
	authority := x.authority.WithRequestContext(x.attribution, x.authority.EndUserDigest)
	if x.OperationName() == "fine_tuning" || x.OperationName() == "eval" {
		return s.UnboundedPinLimits(authority, p, x.Route)
	}
	monetary := func(provider *routing.Provider, slot *routing.Slot, route *routing.Route) bool {
		return route != nil && route.Budget != nil && (route.Budget.DailyCostLimit != nil || route.Budget.MonthlyCostLimit != nil) || provider != nil && provider.Limits != nil && provider.Limits.Costs() != nil || slot != nil && slot.Costs() != nil
	}
	capped := authority.CostBudgetedForRoute(x.Route.Slug) || monetary(&p.Provider, &p.Slot, x.Route)
	if s.deps.Runtime != nil {
		if release := s.deps.Runtime.Release(); release != nil {
			var route *routing.Route
			if current, ok := release.Snapshot().FindRoute(x.Route.Slug); ok {
				route = &current
			}
			if provider, ok := release.Snapshot().FindProvider(p.Provider.ID); ok {
				var slot *routing.Slot
				for _, candidate := range provider.Slots {
					if candidate.ID == p.Slot.ID {
						v := candidate
						slot = &v
					}
				}
				capped = capped || monetary(&provider, slot, route)
			} else {
				capped = capped || monetary(nil, nil, route)
			}
		}
	}
	if capped {
		return fault.InvalidRequest("unbounded_work_budget", "This retained operation cannot bound future monetary usage under an applicable budget.", nil)
	}
	return nil
}

func (p RetainedAdmissionPlan) Free() bool {
	return p.billing == retainedFree
}

func (s *Server) ReserveRetainedPageKey(ctx context.Context, x *Call, authority keyauthority.Authority, free bool, ttl time.Duration) *fault.Error {
	current := authority.WithRequestContext(x.attribution, authority.EndUserDigest)
	if free {
		current = quota.RequestRateAuthority(current, false)
	}
	lease, failure := s.deps.Admission.ReserveKey(ctx, current, x.clientSurface(), max(ResourceEstimate, x.estimate), ttl)
	x.lease = lease
	return failure
}

func (x *Call) BindRetainedRead(p *Pin, route *routing.Route, plan RetainedAdmissionPlan) {
	x.bindRetainedAdmission(p, plan)
	x.Route = route
}

func (s *Server) ReserveRetainedReadCost(ctx context.Context, x *Call, p *Pin, route *routing.Route) (rates.Cost, rates.Cost, *fault.Error) {
	s.refreshCommitments(x)
	bound := x.attemptCostBound(p.attempt)
	charge := x.attemptChargeBound(p.attempt, bound)
	return bound, charge, s.reserveRetainedCost(ctx, x, p, route)
}

func (s *Server) ReserveRetainedPageRoute(ctx context.Context, x *Call, key keyauthority.Authority, route *routing.Route, plan RetainedAdmissionPlan, costsOnly bool, overall time.Duration, checked *bool) (*admission.Lease, *fault.Error) {
	current := plan.authority(key, x.callerCostExempt())
	authority := current.WithRequestContext(x.attribution, current.EndUserDigest)
	if costsOnly {
		authority = retainedCostAuthority(authority)
	}
	return s.deps.Admission.ReserveRouteLimits(ctx, &authority, route.Slug, ResourceEstimate, overall, quota.CostReservation{}, checked)
}

func (s *Server) GrowRetainedPageRoute(ctx context.Context, x *Call, lease *admission.Lease, route *routing.Route, cost, charge rates.Cost) *fault.Error {
	return s.growCost(ctx, lease, cost.String(), charge.String(), x.request.accountingID(), time.Duration(route.OverallTimeout)*time.Millisecond)
}
