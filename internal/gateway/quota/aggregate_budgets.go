package quota

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (a *Admission) ReserveAggregateBudgets(ctx context.Context, authority *keyauthority.Authority, ttl time.Duration, hold CostReservation, costChecked *bool) (*admission.Lease, *fault.Error) {
	tracker := &pendingTracker{costChecked: *costChecked}
	lease, err := a.reserveAggregateBudgets(ctx, authority, ttl, hold, tracker)
	*costChecked = tracker.costChecked
	return lease, err
}

type aggregateCostBoundary struct {
	owner     string
	subject   string
	label     string
	param     string
	increases string
	policy    *keyauthority.BudgetPolicy
}

func aggregateCostBoundaries(authority *keyauthority.Authority) []aggregateCostBoundary {
	boundaries := make([]aggregateCostBoundary, 0, 3)
	for _, boundary := range [...]struct {
		level, subject string
		policy         *keyauthority.BudgetPolicy
	}{
		{"installation", authority.InstallationID, authority.InstallationBudget},
		{"organization", ptr.Value(authority.OrganizationID), authority.OrganizationBudget},
		{"project", ptr.Value(authority.ProjectID), authority.ProjectBudget},
	} {
		if !boundary.policy.Limited() {
			continue
		}
		owner := ""
		if boundary.subject != "" {
			owner = limits.AggregateBudgetID(boundary.level, boundary.subject)
		}
		boundaries = append(boundaries, aggregateCostBoundary{
			owner: owner, subject: boundary.subject, label: boundary.level, param: "budget." + boundary.level,
			increases: authority.BudgetIncreases[owner], policy: boundary.policy,
		})
	}
	projectID := ptr.Value(authority.ProjectID)
	labels := authority.BudgetAttribution()
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		value := labels[key]
		policy, ok := authority.ProjectAttributionBudgets[key][value]
		if !ok || !policy.Limited() {
			continue
		}
		owner := ""
		if projectID != "" {
			owner = limits.AttributionBudgetID(projectID, key, value)
		}
		boundaries = append(boundaries, aggregateCostBoundary{
			owner: owner, subject: projectID, label: "project attribution", param: "attribution_budgets." + key + "." + value,
			increases: authority.BudgetIncreases[owner], policy: &policy,
		})
	}
	return boundaries
}

func (a *Admission) reserveAggregateBudgets(ctx context.Context, authority *keyauthority.Authority, ttl time.Duration, hold CostReservation, tracker *pendingTracker) (*admission.Lease, *fault.Error) {
	labels := authority.BudgetAttribution()
	if !authority.OrganizationBudget.Limited() && !authority.InstallationBudget.Limited() && !authority.ProjectBudget.Limited() && !authority.ProjectAttributionBudgets.Matches(labels) {
		return nil, nil
	}
	if a.Ready() {
		owners := collectAggregateCostOwners(authority)
		unchecked := make([]string, 0, len(owners))
		for _, owner := range owners {
			if !tracker.costOwners[owner] {
				unchecked = append(unchecked, owner)
			}
		}
		if len(unchecked) > 0 {
			if e := a.checkCostAccountingOnce(ctx, &tracker.costChecked); e != nil {
				return nil, e
			}
			if e := a.CheckPendingCostOwners(ctx, unchecked); e != nil {
				return nil, e
			}
			tracker.markCostChecked(unchecked)
		}
	}
	var chain *admission.Lease
	for _, boundary := range aggregateCostBoundaries(authority) {
		if e := a.checkCostAccountingOnce(ctx, &tracker.costChecked); e != nil {
			SettleKey(ctx, chain, false, nil, a.Logger())
			return nil, e
		}
		if !a.Ready() || boundary.subject == "" {
			SettleKey(ctx, chain, false, nil, a.Logger())
			return nil, LimitsUnavailable()
		}
		lease, failure := a.reserveCostBoundary(ctx, authority.ID, boundary.owner, boundary.label, boundary.param, boundary.increases, boundary.policy, ttl, hold, tracker)
		if failure != nil {
			SettleKey(ctx, chain, false, nil, a.Logger())
			return nil, failure
		}
		lease.Join(chain)
		chain = lease
	}
	return chain, nil
}

// budgetKind names what an owner enforces in a refusal.
func budgetKind(basis limits.Basis) string {
	if basis == limits.BasisCharge {
		return "charge budget"
	}
	return "cost budget"
}

// Every aggregate boundary uses the same reservation and fail-closed semantics.
// The caller attaches successful leases or refunds earlier boundaries on refusal.
func (a *Admission) reserveCostBoundary(ctx context.Context, keyID, owner, label, param string, increases string, policy *keyauthority.BudgetPolicy, ttl time.Duration, hold CostReservation, tracker *pendingTracker) (*admission.Lease, *fault.Error) {
	if e := a.checkCostAccountingOnce(ctx, &tracker.costChecked); e != nil {
		return nil, e
	}
	if e := tracker.checkCost(ctx, a, owner); e != nil {
		return nil, e
	}
	request := hold.On(admission.Request{
		Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: ttl,
		Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: policy.Basis()},
			policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, increases),
	})
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	lease, err := a.limiter.Reserve(decision, request)
	if err == nil {
		return lease, nil
	}
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		a.RecordRejection(exceeded.Dimension)
		failure := RateLimitedBasis(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate, exceeded.Basis)
		failure.Message = "The " + label + " " + budgetKind(policy.Basis()) + " was exhausted. Unpriced attempts accrue 0."
		failure.Param = &param
		return nil, failure
	}
	return nil, a.Outage(keyID, true, err)
}

func budgetBoundaryError(e *fault.Error, name, param string) *fault.Error {
	e.Message = strings.Replace(e.Message, "API key", name, 1)
	e.Param = &param
	return e
}

// BudgetBoundary retains only a fixed hierarchy label, never a request label/value,
// route name, owner identifier or provider error text.
func BudgetBoundary(err *fault.Error) string {
	if err == nil || err.Code != "budget_exhausted" {
		return ""
	}
	if err.Param != nil {
		switch *err.Param {
		case "budget.installation":
			return "installation"
		case "budget.organization":
			return "organization"
		case "budget.project":
			return "project"
		case "budget_group":
			return "budget_group"
		case "end_user.key":
			return "key_end_user"
		case "end_user.project":
			return "project_end_user"
		}
		if strings.HasPrefix(*err.Param, "route_limits.") {
			return "key_route"
		}
		if strings.HasPrefix(*err.Param, "attribution_budgets.") {
			return "attribution"
		}
	}
	return "api_key"
}
