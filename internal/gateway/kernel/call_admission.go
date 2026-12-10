package kernel

import (
	"context"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

// System work has no key/group/end-user spend but shares aggregate invoice caps.
func (s *Server) reserveSystemBudgets(ctx context.Context, x *Call) *fault.Error {
	source := s.deps.BudgetAuthority
	if source == nil {
		return nil
	}
	authority, err := source.BudgetAuthority(x.Route.ProjectID)
	if err != nil {
		return quota.LimitsUnavailable()
	}
	x.authority.BudgetIncreases = authority.BudgetIncreases
	x.authority.OrganizationID = authority.OrganizationID
	x.authority.OrganizationBudget = authority.OrganizationBudget
	x.authority.InstallationID = authority.InstallationID
	x.authority.InstallationBudget = authority.InstallationBudget
	x.authority.ProjectBudget = authority.ProjectBudget
	x.authority.ProjectAttributionBudgets = authority.ProjectAttributionBudgets
	authority = authority.WithRequestContext(x.attribution, authority.EndUserDigest)

	if x.callerCostExempt() {
		authority = quota.WithoutCostBudgets(authority)
	}
	costChecked := callerCostBudgeted(&authority, x.limitRoute())
	if costChecked {
		if failure := s.deps.Admission.CheckCostAccounting(ctx); failure != nil {
			return failure
		}
	}
	var failure *fault.Error
	x.lease, failure = s.deps.Admission.ReserveAggregateBudgets(ctx, &authority, time.Duration(x.Route.OverallTimeout)*time.Millisecond, s.costReservation(x, authority), &costChecked)
	return failure
}

func (x *Call) AdmissionAuthority(authority keyauthority.Authority) keyauthority.Authority {
	if x == nil {
		return authority
	}
	current := authority.WithRequestContext(x.attribution, authority.EndUserDigest)
	if x.retainedAdmission != nil {
		return x.retainedAdmission.authority(current, x.callerCostExempt())
	}
	if (x.actor == "api_key_resource" && x.unpricedRetainedControl()) || x.callerCostExempt() {
		return quota.WithoutCostBudgets(current)
	}
	return current
}

// limitRoute matches the route used by request accounting. Collection reads have
// no single route; collection readers admit each represented route separately.
func (x *Call) limitRoute() string {
	if route := x.named(); route != nil {
		return route.Slug
	}
	return ""
}

// requestEstimate covers any provider the pinned route may select. Connection
// defaults affect what is actually sent, even when the client omitted a bound.
// Each attempt is priced once, for its own provider and model, so the cost
// grows with the targets of a route and not with their square.
func requestEstimate(x *Call) int64 {
	var reserved int64
	snapshot := x.Snapshot()
	for _, attempt := range x.attempts {
		provider, _ := snapshot.LookupProvider(attempt.ProviderID)
		reserved = max(reserved, x.attemptReservation(attempt, &provider))
	}
	return max(reserved, 1)
}

// settledTokens accounts for every attempted provider, not just the last one.
// Uncertain attempts retain an estimate rather than refunding unknown work.
func (x *Call) settledTokens() *int64 {
	return x.settledTokensFor(x.facts, x.estimate)
}

func (x *Call) settledTokensFor(facts []events.AttemptFact, estimate int64) *int64 {
	var total int64
	for index := range facts {
		fact := &facts[index]
		if fact.Cache != nil && x.cache != nil && !slices.Contains(x.cache.policy.CountHitsAgainst, "tokens") {
			continue
		}
		actual := quota.SettledAttemptTokens(fact, estimate)
		switch {
		case actual != nil:
			total = quota.AddBounded(total, *actual)
		case fact.BillingUncertain || fact.UsageObserved:
			total = quota.AddBounded(total, estimate)
		}
	}
	return &total
}

func (s *Server) ReserveRouteKey(ctx context.Context, x *Call, authority keyauthority.Authority) *fault.Error {
	overall := time.Duration(x.primary.OverallTimeout) * time.Millisecond
	var e *fault.Error
	x.lease, e = s.deps.Admission.ReserveKey(ctx, x.AdmissionAuthority(authority), x.clientSurface(), x.estimate, overall, x.limitRoute())
	return e
}

func (s *Server) ReserveAttemptKeyCosted(ctx context.Context, x *Call, authority keyauthority.Authority, attempt routing.Attempt) *fault.Error {
	overall := time.Duration(x.Route.OverallTimeout) * time.Millisecond
	admitted := x.AdmissionAuthority(authority)
	var e *fault.Error
	x.lease, e = s.deps.Admission.ReserveKeyCosted(ctx, &admitted, x.clientSurface(), x.estimate, overall, x.attemptCostReservation(authority, attempt), x.limitRoute())
	return e
}

func (s *Server) AdmitKeyRequest(parent context.Context, x *Call, authority keyauthority.Authority, ttl time.Duration) (context.Context, func(), *fault.Error) {
	x.budgetGroupID = authority.BudgetGroup.ID
	ctx, cancel := context.WithTimeout(parent, ttl)
	var e *fault.Error
	x.lease, e = s.deps.Admission.ReserveKey(ctx, x.AdmissionAuthority(authority), x.clientSurface(), ResourceEstimate, ttl, x.limitRoute())
	if e != nil {
		cancel()
		return nil, nil, e
	}
	return ctx, func() {
		quota.SettleKey(ctx, x.lease, x.dispatched, x.settledTokens(), s.Log)
		cancel()
	}, nil
}
