package kernel

import (
	"context"
	"maps"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/routinginputs"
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

type RetainedListEntry struct {
	Resource  *resources.Resource
	Pin       *Pin
	Route     *routing.Route
	Admission RetainedAdmissionPlan
}

// A continuation candidate has no effect on the caller's page admission until
// it is actually read. Refills can acquire cost admission before a paid read.
func retainedPageFree(entries []RetainedListEntry, limit int) bool {
	for _, entry := range entries[:min(len(entries), limit)] {
		if entry.Admission.billing != retainedFree {
			return false
		}
	}
	return true
}

// An initially free page may need paid reads after provider tombstones are
// removed. Add cost leases without reserving its request rates a second time.
func (s *Server) admitRetainedPageCost(ctx context.Context, x *Call, authority keyauthority.Authority, ttl time.Duration) *fault.Error {
	authority = retainedCostAuthority(authority)
	authority.Attribution = x.attribution
	authority.Policy.RouteLimits = nil // each route has its own page lease
	lease, failure := s.deps.Admission.ReserveKey(ctx, authority, x.clientSurface(), ResourceEstimate, ttl)
	if failure != nil {
		return failure
	}
	x.JoinLease(lease)
	return nil
}

func retainedCostAuthority(authority keyauthority.Authority) keyauthority.Authority {
	authority.Policy.RequestsPerMinute, authority.Policy.TokensPerMinute, authority.Policy.MaxConcurrency = nil, nil, nil
	authority.BudgetGroupRPM, authority.BudgetGroupTPM, authority.BudgetGroupConcurrency = nil, nil, nil
	authority.Policy.RouteLimits = maps.Clone(authority.Policy.RouteLimits)
	for slug, policy := range authority.Policy.RouteLimits {
		policy.RequestsPerMinute, policy.TokensPerMinute, policy.MaxConcurrency = nil, nil, nil
		authority.Policy.RouteLimits[slug] = policy
	}
	copyEndUser := func(policy *keyauthority.EndUserPolicy) *keyauthority.EndUserPolicy {
		if policy == nil {
			return nil
		}
		copy := *policy
		copy.Defaults.RequestsPerMinute, copy.Defaults.TokensPerMinute, copy.Defaults.MaxConcurrency = nil, nil, nil
		copy.Overrides = maps.Clone(policy.Overrides)
		for digest, limits := range copy.Overrides {
			limits.RequestsPerMinute, limits.TokensPerMinute, limits.MaxConcurrency = nil, nil, nil
			copy.Overrides[digest] = limits
		}
		return &copy
	}
	authority.Policy.EndUserPolicy = copyEndUser(authority.Policy.EndUserPolicy)
	authority.ProjectEndUserPolicy = copyEndUser(authority.ProjectEndUserPolicy)
	return authority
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

func (s *Server) ReserveRetainedPage(ctx context.Context, x *Call, authority keyauthority.Authority, entries []RetainedListEntry, limit int, ttl time.Duration) (*RetainedPageLedger, *fault.Error) {
	free := retainedPageFree(entries, limit)
	ledger := &RetainedPageLedger{server: s, x: x, authority: authority, callerCosts: !free, routes: map[string]*retainedRouteAccount{}}
	if len(entries) == 0 {
		return ledger, nil
	}
	authority.Attribution = x.attribution
	if free {
		authority = quota.RequestRateAuthority(authority, false)
	}
	lease, failure := s.deps.Admission.ReserveKey(ctx, authority, x.clientSurface(), max(ResourceEstimate, x.estimate), ttl)
	x.lease = lease
	return ledger, failure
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
	if x.routingInputs == nil || x.request.startedAt.Sub(x.routingInputs.RefreshedAt) > routinginputs.PerformanceMaxAge {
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

func ObserveRetainedUsage(exchange *PinnedExchange, source oif.Document, generation bool) error {
	fact := exchange.fact()
	if !generation {
		// A completed control/search request has no generated tokens. Its
		// per-request price still applies through observed request usage.
		fact.ObserveUsage(&wire.Usage{}, true)
		fact.TokenlessUsage = true
		return nil
	}
	observation, err := openai.ObserveResponseDocumentUsage(source)
	if err != nil {
		return err
	}
	if observation.Usage == nil {
		return &wire.ProtocolError{Detail: "compaction response is missing usage"}
	}
	// Compaction is a terminal unary result and has no response status field.
	fact.ObserveUsage(observation.Usage, true)
	return nil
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
	authority := x.authority
	authority.Attribution = x.attribution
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
