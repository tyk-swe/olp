package quota

import (
	"context"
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
	boundaries := buildAggregateBoundaries(authority, ttl, hold)
	tracker := &pendingTracker{costChecked: *costChecked}
	defer func() { *costChecked = tracker.costChecked }()
	if a.Ready() {
		if failure := a.precheckCallerOwners(ctx, boundaries, tracker); failure != nil {
			return nil, failure
		}
	}
	return a.reserveCallerSequential(ctx, authority.ID, boundaries, tracker)
}

func buildAggregateBoundaries(authority *keyauthority.Authority, ttl time.Duration, hold CostReservation) []callerBoundary {
	var boundaries []callerBoundary
	for _, b := range [...]struct {
		level, subject string
		policy         *keyauthority.BudgetPolicy
	}{
		{"installation", authority.InstallationID, authority.InstallationBudget},
		{"organization", ptr.Value(authority.OrganizationID), authority.OrganizationBudget},
		{"project", ptr.Value(authority.ProjectID), authority.ProjectBudget},
	} {
		if !b.policy.Limited() {
			continue
		}
		owner := ""
		if b.subject != "" {
			owner = limits.AggregateBudgetID(b.level, b.subject)
		}
		boundary := aggregateBoundary(authority, owner, b.level, "budget."+b.level, b.policy, ttl, hold)
		boundary.missingOwner = b.subject == ""
		boundaries = append(boundaries, boundary)
	}
	if len(authority.ProjectAttributionBudgets) == 0 {
		return boundaries
	}
	projectID := ptr.Value(authority.ProjectID)
	labels := authority.BudgetAttribution()
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		value := labels[key]
		policy, ok := authority.ProjectAttributionBudgets[key][value]
		if !ok || !policy.Limited() {
			continue
		}
		owner := limits.AttributionBudgetID(projectID, key, value)
		boundary := aggregateBoundary(authority, owner, "project attribution", "attribution_budgets."+key+"."+value, &policy, ttl, hold)
		boundary.missingOwner = authority.ProjectID == nil
		boundary.missingSequentialOwner = projectID == ""
		boundaries = append(boundaries, boundary)
	}
	return boundaries
}

func aggregateBoundary(authority *keyauthority.Authority, owner, label, param string, policy *keyauthority.BudgetPolicy, ttl time.Duration, hold CostReservation) callerBoundary {
	basis := policy.Basis()
	request := hold.On(admission.Request{
		Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: ttl,
		Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: basis},
			policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
	})
	return newCallerBoundary(request, owner, "", func(ex *limits.ExceededError) *fault.Error {
		failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
		failure.Message = "The " + label + " " + budgetKind(basis) + " was exhausted. Unpriced attempts accrue 0."
		failure.Param = &param
		return failure
	})
}

func budgetKind(basis limits.Basis) string {
	if basis == limits.BasisCharge {
		return "charge budget"
	}
	return "cost budget"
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
