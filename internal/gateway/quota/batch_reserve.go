package quota

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

type callerBoundary struct {
	request      admission.Request
	costBudgeted bool
	isKey        bool
	onExceeded   func(*limits.ExceededError) *fault.Error
}

func (a *Admission) collectCallerBoundaries(authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, named string) ([]callerBoundary, *fault.Error) {
	var out []callerBoundary
	if agent := authority.DelegationAgentLimits; agent != nil {
		principal := keyauthority.Authority{ID: agent.ID, LookupID: agent.LookupID, BudgetIncreases: authority.BudgetIncreases, Policy: keyauthority.KeyPolicy{
			RequestsPerMinute: agent.Limits.RequestsPerMinute, TokensPerMinute: agent.Limits.TokensPerMinute, MaxConcurrency: agent.Limits.MaxConcurrency,
			DailyCostLimit: agent.Limits.DailyCostLimit, WeeklyCostLimit: agent.Limits.WeeklyCostLimit, MonthlyCostLimit: agent.Limits.MonthlyCostLimit, CostBasis: agent.Limits.CostBasis,
		}}
		if keyHasHardLimits(&principal.Policy) {
			stated := keyRequest(principal, estimate, ttl)
			req := hold.On(admission.Request{Lookup: stated.Lookup, LeaseTTL: ttl, Cost: stated.Cost, Rate: reporting(stated.Rate, false)})
			if req.Rate.TokensPerMinute != nil && estimate > *req.Rate.TokensPerMinute {
				return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request needs more tokens than the API key tokens per minute limit allows.", nil)
			}
			out = append(out, callerBoundary{request: req, costBudgeted: req.Cost != nil, onExceeded: func(ex *limits.ExceededError) *fault.Error {
				e := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
				e.Rate = ex.Rate
				return e
			}})
		}
	}
	var err *fault.Error
	out, err = a.appendAggregateBoundaries(out, authority, ttl, hold)
	if err != nil {
		return nil, err
	}
	out, err = a.appendEndUserBoundaries(out, authority, estimate, ttl, hold)
	if err != nil {
		return nil, err
	}
	out, err = a.appendRouteAndKeyBoundaries(out, authority, surface, estimate, ttl, hold, named)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *Admission) appendAggregateBoundaries(out []callerBoundary, authority *keyauthority.Authority, ttl time.Duration, hold CostReservation) ([]callerBoundary, *fault.Error) {
	labels := authority.BudgetAttribution()
	if !authority.OrganizationBudget.Limited() && !authority.InstallationBudget.Limited() && !authority.ProjectBudget.Limited() && !authority.ProjectAttributionBudgets.Matches(labels) {
		return out, nil
	}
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
		if !a.Ready() || b.subject == "" {
			return nil, LimitsUnavailable()
		}
		owner := limits.AggregateBudgetID(b.level, b.subject)
		level, param, basis := b.level, "budget."+b.level, b.policy.Basis()
		req := hold.On(admission.Request{
			Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: ttl,
			Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: basis},
				b.policy.DailyCostLimit, b.policy.WeeklyCostLimit, b.policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
		})
		out = append(out, callerBoundary{request: req, costBudgeted: true, onExceeded: func(ex *limits.ExceededError) *fault.Error {
			f := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
			f.Message = "The " + level + " " + budgetKind(basis) + " was exhausted. Unpriced attempts accrue 0."
			p := param
			f.Param = &p
			return f
		}})
	}
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		value := labels[key]
		policy, ok := authority.ProjectAttributionBudgets[key][value]
		if !ok || !policy.Limited() {
			continue
		}
		if !a.Ready() || authority.ProjectID == nil {
			return nil, LimitsUnavailable()
		}
		owner := limits.AttributionBudgetID(*authority.ProjectID, key, value)
		param, basis := "attribution_budgets."+key+"."+value, policy.Basis()
		req := hold.On(admission.Request{
			Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: ttl,
			Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: basis},
				policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
		})
		out = append(out, callerBoundary{request: req, costBudgeted: true, onExceeded: func(ex *limits.ExceededError) *fault.Error {
			f := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
			f.Message = "The project attribution " + budgetKind(basis) + " was exhausted. Unpriced attempts accrue 0."
			p := param
			f.Param = &p
			return f
		}})
	}
	return out, nil
}

func (a *Admission) appendEndUserBoundaries(out []callerBoundary, authority *keyauthority.Authority, estimate int64, ttl time.Duration, hold CostReservation) ([]callerBoundary, *fault.Error) {
	if authority.Policy.EndUserPolicy == nil && authority.ProjectEndUserPolicy == nil {
		return out, nil
	}
	if authority.EndUserDigest == "" {
		return nil, fault.InvalidRequest("invalid_end_user", "An end-user identity is required by policy.", nil)
	}
	if authority.Policy.EndUserPolicy.Blocks(authority.EndUserDigest) || authority.ProjectEndUserPolicy.Blocks(authority.EndUserDigest) {
		return nil, &fault.Error{Status: http.StatusForbidden, Type: "permission_error", Code: "end_user_blocked", Message: "This end user is blocked by policy."}
	}
	for _, b := range [...]struct {
		policy  *keyauthority.EndUserPolicy
		project bool
	}{
		{authority.ProjectEndUserPolicy, true}, {authority.Policy.EndUserPolicy, false},
	} {
		policy := b.policy.Limits(authority.EndUserDigest)
		if !policy.Limited() {
			continue
		}
		owner := limits.EndUserKeyID(authority.ID, authority.EndUserDigest)
		if b.project {
			if authority.ProjectID == nil {
				return nil, LimitsUnavailable()
			}
			owner = limits.EndUserProjectID(*authority.ProjectID, authority.EndUserDigest)
		}
		if !a.Ready() {
			return nil, LimitsUnavailable()
		}
		if policy.TokensPerMinute != nil && estimate > *policy.TokensPerMinute {
			return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request exceeds the end-user token limit.", nil)
		}
		req := hold.On(admission.Request{
			Lookup: limits.EndUserLookup(owner), LeaseTTL: ttl,
			Rate: admission.RateLimits{RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency, Tokens: estimate},
			Cost: limits.Budget(limits.Owner{ID: owner, Kind: limits.OwnerEndUser, Basis: limits.Basis(policy.CostBasis)},
				policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
		})
		isProject := b.project
		out = append(out, callerBoundary{request: req, costBudgeted: policy.CostBudgeted(), onExceeded: func(ex *limits.ExceededError) *fault.Error {
			name, param := "key end-user", "end_user.key"
			if isProject {
				name, param = "project end-user", "end_user.project"
			}
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis), name, param)
		}})
	}
	return out, nil
}

func (a *Admission) appendRouteAndKeyBoundaries(out []callerBoundary, authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, named string) ([]callerBoundary, *fault.Error) {
	if policy := authority.Policy.RouteLimits[named]; policy.Limited() {
		if !a.Ready() {
			return nil, LimitsUnavailable()
		}
		if policy.TokensPerMinute != nil && estimate > *policy.TokensPerMinute {
			return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request exceeds the API key token limit for this route.", nil)
		}
		owner := limits.KeyRouteBudgetID(authority.ID, named)
		basis := limits.Owner{ID: owner, Kind: limits.OwnerAggregate, Basis: limits.Basis(policy.CostBasis)}
		req := hold.On(admission.Request{
			Lookup: limits.AggregateBudgetLookup(owner), LeaseTTL: ttl,
			Rate: admission.RateLimits{RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency, Tokens: estimate},
			Cost: limits.Budget(basis, policy.DailyCostLimit, policy.WeeklyCostLimit, policy.MonthlyCostLimit, authority.BudgetIncreases[owner]),
		})
		routeName := named
		out = append(out, callerBoundary{request: req, costBudgeted: policy.CostBudgeted(), onExceeded: func(ex *limits.ExceededError) *fault.Error {
			e := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
			p := "route_limits." + routeName
			e.Param = &p
			e.Message = "The API key limit for this route was exhausted."
			return e
		}})
	}
	if req := groupRequest(authority, estimate, ttl); req != nil {
		if !a.Ready() {
			return nil, LimitsUnavailable()
		}
		if req.Rate.TokensPerMinute != nil && estimate > *req.Rate.TokensPerMinute {
			return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request exceeds the budget group token limit.", nil)
		}
		out = append(out, callerBoundary{request: hold.On(*req), costBudgeted: req.Cost != nil, onExceeded: func(ex *limits.ExceededError) *fault.Error {
			return budgetBoundaryError(RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis), "budget group", "budget_group")
		}})
	}
	if keyHasHardLimits(&authority.Policy) {
		if !a.Ready() {
			return nil, LimitsUnavailable()
		}
		stated := keyRequest(*authority, estimate, ttl)
		req := hold.On(admission.Request{Lookup: stated.Lookup, LeaseTTL: ttl, Cost: stated.Cost, Rate: reporting(stated.Rate, fault.ReportsRate(surface))})
		if req.Rate.TokensPerMinute != nil && estimate > *req.Rate.TokensPerMinute {
			return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request needs more tokens than the API key tokens per minute limit allows.", nil)
		}
		out = append(out, callerBoundary{request: req, costBudgeted: req.Cost != nil, isKey: true, onExceeded: func(ex *limits.ExceededError) *fault.Error {
			e := RateLimitedBasis(ex.Dimension, ex.RetryAfter, ex.Estimate, ex.Basis)
			e.Rate = ex.Rate
			return e
		}})
	}
	return out, nil
}

func (a *Admission) reserveCallerBatch(ctx context.Context, authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, named string) (*admission.Lease, *fault.Error, bool) {
	boundaries, failure := a.collectCallerBoundaries(authority, surface, estimate, ttl, hold, named)
	if failure != nil {
		return nil, failure, true
	}
	if len(boundaries) == 0 {
		return nil, nil, true
	}
	requests := make([]admission.Request, len(boundaries))
	for i, b := range boundaries {
		requests[i] = b.request
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	leases, failIdx, err := a.limiter.ReserveAll(decision, requests)
	cancel()
	if err == nil {
		return joinBoundaryLeases(boundaries, leases), nil, true
	}
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		a.RecordRejection(exceeded.Dimension)
		return nil, boundaries[failIdx].onExceeded(exceeded), true
	}
	if a.policy != nil && a.policy() == admission.FailOpen && len(boundaries) > 1 {
		return nil, nil, false
	}
	if refusal := a.Outage(authority.ID, boundaries[failIdx].costBudgeted, err); refusal != nil {
		return nil, refusal, true
	}
	return nil, nil, true
}

func joinBoundaryLeases(boundaries []callerBoundary, leases []*admission.Lease) *admission.Lease {
	var head *admission.Lease
	for i, b := range boundaries {
		if b.isKey && leases[i] != nil {
			head = leases[i]
			break
		}
	}
	for _, lease := range leases {
		if lease == nil || lease == head {
			continue
		}
		if head == nil {
			head = lease
			continue
		}
		head.Join(lease)
	}
	return head
}
