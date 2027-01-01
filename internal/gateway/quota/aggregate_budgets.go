package quota

import (
	"context"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (a *Admission) ReserveAggregateBudgets(ctx context.Context, applicable keyauthority.ApplicableLimits, ttl time.Duration, hold CostReservation, tokens int64, costChecked bool) (*admission.Lease, *fault.Error) {
	boundaries := buildAggregateBoundaries(&applicable, ttl, hold, tokens)
	tracker := &pendingTracker{costChecked: costChecked}
	if a.Ready() {
		if failure := a.precheckCallerOwners(ctx, boundaries, tracker); failure != nil {
			return nil, failure
		}
	}
	return a.reserveCallerSequential(ctx, applicable.KeyID(), boundaries, tracker)
}

func buildAggregateBoundaries(l *keyauthority.ApplicableLimits, ttl time.Duration, hold CostReservation, tokens int64) []callerBoundary {
	var boundaries []callerBoundary
	for b := range l.Aggregates {
		account := b.Aggregate
		label, param := account.Level, "budget."+account.Level
		if account.Level == "attribution" {
			label, param = "project attribution", "attribution_budgets."+account.Key+"."+account.Value
		}
		basis := b.Owner.Basis
		request := hold.On(admission.Request{
			Lookup:   b.Lookup,
			LeaseTTL: ttl,
			Cost:     b.Budget,
			Rate: admission.RateLimits{
				RequestsPerMinute: b.RequestsPerMinute,
				TokensPerMinute:   b.TokensPerMinute,
				MaxConcurrency:    b.MaxConcurrency,
				Tokens:            tokens,
			},
		})
		boundary := newCallerBoundary(request, b.Owner.ID, "This request exceeds the "+label+" token limit.", func(ex *limits.ExceededError) *fault.Error {
			failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry)
			if isCostDimension(ex.Dimension) {
				failure.Message = "The " + label + " " + budgetKind(basis) + " was exhausted. Unpriced attempts accrue 0."
				failure.Param = &param
				return failure
			}
			return budgetBoundaryError(failure, label, param)
		})
		boundary.onThrottledExceeded = func(ex *limits.ExceededError) *fault.Error {
			failure := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis, ex.NoRetry)
			failure.Message = "The " + label + " throttled rate limit was exceeded."
			failure.Param = &param
			return failure
		}
		boundary.softCost = b.Soft
		boundary.throttleCost = b.EnforcementMode == "throttle"
		boundary.throttlePercent = b.ThrottlePercent
		boundary.throttleRPM = b.ThrottleRequestsPerMinute
		boundary.throttleTPM = b.ThrottleTokensPerMinute
		boundary.missingOwner = b.Owner.ID == ""
		if account.Level == "attribution" {
			boundary.missingOwner = l.ProjectID() == nil
			boundary.missingSequentialOwner = ptr.Value(l.ProjectID()) == ""
		}
		boundaries = append(boundaries, boundary)
	}
	return boundaries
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
