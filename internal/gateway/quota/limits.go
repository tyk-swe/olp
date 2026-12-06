package quota

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/routing"
)

type Admission struct {
	CostAccountingReady         func(context.Context) error
	PendingCostAccountingReady  func(context.Context, string) error
	PendingCostOwnersReady      func(context.Context, []string) error
	PendingTokenAccountingReady func(context.Context, string) error
	PendingTokenOwnersReady     func(context.Context, []string) error
	limiter                     *admission.Limiter
	fleet                       *fleet.State
	policy                      func() admission.OutagePolicy
	log                         *slog.Logger
	failOpen                    atomic.Int64
	dailyBudgetRejections       atomic.Int64
	monthlyBudgetRejections     atomic.Int64
	weeklyBudgetRejections      atomic.Int64
}

func NewAdmission(limiter *admission.Limiter, shared *fleet.State, policy func() admission.OutagePolicy, log *slog.Logger) *Admission {
	return &Admission{limiter: limiter, fleet: shared, policy: policy, log: log}
}

func (a *Admission) FailOpenTotal() int64 {
	if a == nil {
		return 0
	}
	return a.failOpen.Load()
}

func (a *Admission) BudgetRejections(dimension limits.Dimension) int64 {
	if a == nil {
		return 0
	}
	switch dimension {
	case limits.DimensionDailyCost:
		return a.dailyBudgetRejections.Load()
	case limits.DimensionWeeklyCost:
		return a.weeklyBudgetRejections.Load()
	case limits.DimensionMonthlyCost:
		return a.monthlyBudgetRejections.Load()
	}
	return 0
}

func (a *Admission) RecordRejection(dimension limits.Dimension) {
	switch dimension {
	case limits.DimensionDailyCost:
		a.dailyBudgetRejections.Add(1)
	case limits.DimensionWeeklyCost:
		a.weeklyBudgetRejections.Add(1)
	case limits.DimensionMonthlyCost:
		a.monthlyBudgetRejections.Add(1)
	}
}

const (
	ReserveTimeout          = time.Second
	coordinationTimeout     = 250 * time.Millisecond
	maxConcurrencyRetryHint = 5 * time.Second
)

func (a *Admission) Ready() bool { return a != nil && a.limiter != nil }

var discard = slog.New(slog.DiscardHandler)

func (a *Admission) Logger() *slog.Logger {
	if a == nil {
		return discard
	}
	return a.log
}

func LimitsUnavailable() *fault.Error {
	return fault.ServerError(http.StatusServiceUnavailable, "distributed_limits_unavailable", "Request limits cannot be enforced right now; retry shortly.")
}

func RateLimited(dimension limits.Dimension, retryAfter time.Duration, estimate bool) *fault.Error {
	return RateLimitedBasis(dimension, retryAfter, estimate, limits.BasisCost)
}

func RateLimitedBasis(dimension limits.Dimension, retryAfter time.Duration, estimate bool, basis limits.Basis) *fault.Error {
	code, message := "rate_limit_exceeded", "The API key rate limit was exceeded."
	switch dimension {
	case limits.DimensionRequests:
		message = "The API key requests per minute limit was exceeded."
	case limits.DimensionTokens:
		message = "The API key tokens per minute limit was exceeded."
	case limits.DimensionInputTokens:
		message = "The API key input tokens per minute limit was exceeded."
	case limits.DimensionOutputTokens:
		message = "The API key output tokens per minute limit was exceeded."
	case limits.DimensionConcurrency:
		message = "The API key concurrency limit was exceeded."
	case limits.DimensionDailyCost, limits.DimensionWeeklyCost, limits.DimensionMonthlyCost:
		code = "budget_exhausted"
		budgetKind := "cost budget"
		if basis == limits.BasisCharge {
			budgetKind = "charge budget"
		}
		if estimate {
			message = "The API key " + budgetKind + " cannot cover this request's estimated cost beside the spend and requests already counted against it. Lower max_tokens, wait for requests in flight to finish, or raise the budget."
		} else {
			message = "The API key " + budgetKind + " was exhausted. Unpriced attempts accrue 0."
		}
	}
	return &fault.Error{
		Status:     http.StatusTooManyRequests,
		Type:       "rate_limit_error",
		Code:       code,
		Message:    message,
		RetryAfter: retryHint(dimension, retryAfter),
	}
}

func retryHint(dimension limits.Dimension, retryAfter time.Duration) time.Duration {
	if dimension == limits.DimensionConcurrency {
		retryAfter = min(retryAfter, maxConcurrencyRetryHint)
	}
	return max(retryAfter, time.Second)
}

func keyRequest(authority keyauthority.Authority, estimate int64, ttl time.Duration) admission.Request {
	policy := authority.Policy
	return admission.Request{
		Lookup: authority.LimitsLookup(), LeaseTTL: ttl,
		Rate: admission.RateLimits{
			RequestsPerMinute: policy.RequestsPerMinute, TokensPerMinute: policy.TokensPerMinute, MaxConcurrency: policy.MaxConcurrency,
			Tokens: estimate, Report: true,
		},
		Cost: authority.KeyCostBoundary().Budget,
	}
}

func groupRequest(authority *keyauthority.Authority, estimate int64, ttl time.Duration) *admission.Request {
	if authority.BudgetGroupID == nil {
		return nil
	}
	owner := limits.Owner{ID: *authority.BudgetGroupID, Kind: limits.OwnerGroup, Basis: limits.Basis(authority.BudgetGroupCostBasis)}
	request := admission.Request{
		Lookup: limits.BudgetGroupLookup(owner.ID), LeaseTTL: ttl,
		Rate: admission.RateLimits{
			RequestsPerMinute: authority.BudgetGroupRPM, TokensPerMinute: authority.BudgetGroupTPM, MaxConcurrency: authority.BudgetGroupConcurrency,
			Tokens: estimate,
		},
		Cost: limits.Budget(owner, authority.BudgetGroupDailyCostLimit, authority.BudgetGroupWeeklyCostLimit, authority.BudgetGroupMonthlyCostLimit, authority.BudgetIncreases[owner.ID]),
	}
	if !request.HasHardLimits() {
		return nil
	}
	return &request
}

func (a *Admission) ReserveKey(ctx context.Context, authority keyauthority.Authority, surface string, estimate int64, ttl time.Duration, route ...string) (*admission.Lease, *fault.Error) {
	return a.ReserveKeyCosted(ctx, &authority, surface, estimate, ttl, CostReservation{}, route...)
}

func (a *Admission) ReserveKeyCosted(ctx context.Context, authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, route ...string) (*admission.Lease, *fault.Error) {
	if authority.DelegationAgentLimits == nil && keyBoundariesOnly(authority) && authority.BudgetGroupID == nil && !keyHasHardLimits(&authority.Policy) {
		return nil, nil
	}
	return a.reserveKeyWithLimits(ctx, authority, surface, estimate, ttl, hold, route...)
}

func (a *Admission) reserveKeyWithLimits(ctx context.Context, authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, route ...string) (*admission.Lease, *fault.Error) {
	var named string
	if len(route) > 0 {
		named = route[0]
	}
	tracker := &pendingTracker{}
	if failure := a.precheckCallerOwners(ctx, authority, named, tracker); failure != nil {
		return nil, failure
	}
	if a.Ready() {
		if lease, failure, handled := a.reserveCallerBatch(ctx, authority, surface, estimate, ttl, hold, named); handled {
			return lease, failure
		}
	}
	if authority.DelegationAgentLimits == nil {
		return a.reserveCallerLimits(ctx, authority, surface, estimate, ttl, hold, named, tracker)
	}
	agent := authority.DelegationAgentLimits
	principal := keyauthority.Authority{ID: agent.ID, LookupID: agent.LookupID, BudgetIncreases: authority.BudgetIncreases, Policy: keyauthority.KeyPolicy{
		RequestsPerMinute: agent.Limits.RequestsPerMinute,
		TokensPerMinute:   agent.Limits.TokensPerMinute,
		MaxConcurrency:    agent.Limits.MaxConcurrency,
		DailyCostLimit:    agent.Limits.DailyCostLimit,
		WeeklyCostLimit:   agent.Limits.WeeklyCostLimit,
		MonthlyCostLimit:  agent.Limits.MonthlyCostLimit,
		CostBasis:         agent.Limits.CostBasis,
	}}
	agentLease, failure := a.reserveKeyAndGroup(ctx, &principal, "", estimate, ttl, hold, tracker)
	if failure != nil {
		return nil, failure
	}
	lease, failure := a.reserveCallerLimits(ctx, authority, surface, estimate, ttl, hold, named, tracker)
	if failure != nil {
		SettleKey(ctx, agentLease, false, nil, a.Logger())
		return nil, failure
	}
	if lease == nil {
		return agentLease, nil
	}
	lease.Join(agentLease)
	return lease, nil
}

func (a *Admission) reserveCallerLimits(ctx context.Context, authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, named string, tracker *pendingTracker) (*admission.Lease, *fault.Error) {
	if keyBoundariesOnly(authority) {
		return a.reserveKeyAndGroup(ctx, authority, surface, estimate, ttl, hold, tracker)
	}
	aggregate, err := a.reserveAggregateBudgets(ctx, authority, ttl, hold, tracker)
	if err != nil {
		return nil, err
	}

	endUsers, err := a.reserveEndUsers(ctx, authority, estimate, ttl, hold, tracker)
	if err != nil {
		SettleKey(ctx, aggregate, false, nil, a.Logger())
		return nil, err
	}
	if endUsers == nil {
		endUsers = aggregate
	} else {
		endUsers.Join(aggregate)
	}
	routeLease, refusal := a.reserveRouteLimits(ctx, authority, named, estimate, ttl, hold, tracker)
	if refusal != nil {
		SettleKey(ctx, endUsers, false, nil, a.Logger())
		return nil, refusal
	}
	if routeLease != nil {
		routeLease.Join(endUsers)
		endUsers = routeLease
	}
	lease, failure := a.reserveKeyAndGroup(ctx, authority, surface, estimate, ttl, hold, tracker)
	if failure != nil {
		SettleKey(ctx, endUsers, false, nil, a.Logger())
		return nil, failure
	}
	if lease == nil {
		return endUsers, nil
	}
	lease.Join(endUsers)
	return lease, nil
}

func (a *Admission) checkCostAccountingOnce(ctx context.Context, checked *bool) *fault.Error {
	if *checked {
		return nil
	}
	*checked = true
	return a.CheckCostAccounting(ctx)
}

func (a *Admission) CheckCostAccounting(ctx context.Context) *fault.Error {
	if a == nil || a.CostAccountingReady == nil {
		return nil
	}
	check, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	if err := a.CostAccountingReady(check); err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "cost_accounting_incomplete", "Cost budgets cannot admit work while accounting is incomplete.")
	}
	return nil
}

func (a *Admission) CheckPendingCostAccounting(ctx context.Context, owner string) *fault.Error {
	return a.CheckPendingCostOwners(ctx, []string{owner})
}

func keyBoundariesOnly(authority *keyauthority.Authority) bool {
	return authority.InstallationBudget == nil && authority.OrganizationBudget == nil && authority.ProjectBudget == nil && len(authority.ProjectAttributionBudgets) == 0 &&
		authority.Policy.EndUserPolicy == nil && authority.ProjectEndUserPolicy == nil && len(authority.Policy.RouteLimits) == 0
}

func keyHasHardLimits(policy *keyauthority.KeyPolicy) bool {
	return policy.RequestsPerMinute != nil || policy.TokensPerMinute != nil || policy.MaxConcurrency != nil ||
		policy.DailyCostLimit != nil || policy.MonthlyCostLimit != nil || policy.WeeklyCostLimit != nil
}

func (a *Admission) reserveKeyAndGroup(ctx context.Context, authority *keyauthority.Authority, surface string, estimate int64, ttl time.Duration, hold CostReservation, tracker *pendingTracker) (*admission.Lease, *fault.Error) {
	var group *admission.Lease
	if request := groupRequest(authority, estimate, ttl); request != nil {
		if request.Rate.TokensPerMinute != nil {
			if e := tracker.checkToken(ctx, a, *authority.BudgetGroupID); e != nil {
				return nil, e
			}
		}
		if request.Cost != nil {
			if e := a.checkCostAccountingOnce(ctx, &tracker.costChecked); e != nil {
				return nil, e
			}
			if e := tracker.checkCost(ctx, a, request.Cost.Owner.ID); e != nil {
				return nil, e
			}
		}
		if !a.Ready() {
			return nil, LimitsUnavailable()
		}
		if request.Rate.TokensPerMinute != nil && estimate > *request.Rate.TokensPerMinute {
			return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request exceeds the budget group token limit.", nil)
		}
		decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
		lease, err := a.limiter.Reserve(decision, hold.On(*request))
		cancel()
		if err != nil {
			if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
				a.RecordRejection(exceeded.Dimension)
				return nil, budgetBoundaryError(RateLimitedBasis(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate, exceeded.Basis), "budget group", "budget_group")
			}
			if failure := a.Outage(authority.ID, request.Cost != nil, err); failure != nil {
				return nil, failure
			}
		}
		group = lease
	}
	if !keyHasHardLimits(&authority.Policy) {
		return group, nil
	}
	stated := keyRequest(*authority, estimate, ttl)
	request := hold.On(admission.Request{Lookup: stated.Lookup, LeaseTTL: ttl, Cost: stated.Cost, Rate: reporting(stated.Rate, fault.ReportsRate(surface))})
	if request.Rate.TokensPerMinute != nil {
		if e := tracker.checkToken(ctx, a, authority.ID); e != nil {
			SettleKey(ctx, group, false, nil, a.Logger())
			return nil, e
		}
	}
	if request.Cost != nil {
		if e := a.checkCostAccountingOnce(ctx, &tracker.costChecked); e != nil {
			SettleKey(ctx, group, false, nil, a.Logger())
			return nil, e
		}
		if e := tracker.checkCost(ctx, a, authority.ID); e != nil {
			SettleKey(ctx, group, false, nil, a.Logger())
			return nil, e
		}
	}
	if !a.Ready() {
		return nil, LimitsUnavailable()
	}
	if request.Rate.TokensPerMinute != nil && estimate > *request.Rate.TokensPerMinute {
		SettleKey(ctx, group, false, nil, a.Logger())
		return nil, fault.InvalidRequest("request_exceeds_token_limit", "This request needs more tokens than the API key tokens per minute limit allows.", nil)
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	lease, err := a.limiter.Reserve(decision, request)
	if err == nil {
		lease.Join(group)
		return lease, nil
	}
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		a.RecordRejection(exceeded.Dimension)
		SettleKey(ctx, group, false, nil, a.Logger())
		e := RateLimitedBasis(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate, exceeded.Basis)
		e.Rate = exceeded.Rate
		return nil, e
	}
	if e := a.Outage(authority.ID, request.Cost != nil, err); e != nil {
		SettleKey(ctx, group, false, nil, a.Logger())
		return nil, e
	}
	return group, nil
}

func (a *Admission) Outage(keyID string, costBudget bool, cause error) *fault.Error {
	var service *limits.ServiceError
	if !errors.As(cause, &service) || costBudget || a == nil || a.policy == nil || a.policy() != admission.FailOpen {
		return LimitsUnavailable()
	}
	a.failOpen.Add(1)
	a.Logger().Warn("admitting request without distributed limits", "api_key_id", keyID, "error", cause.Error())
	return nil
}

func SettleKey(ctx context.Context, lease *admission.Lease, dispatched bool, actual *int64, log *slog.Logger) {
	var usage *admission.TokenUsage
	if actual != nil {
		usage = &admission.TokenUsage{Total: *actual}
	}
	SettleLease(ctx, lease, dispatched, usage, log)
}

func SettleLease(ctx context.Context, lease *admission.Lease, dispatched bool, usage *admission.TokenUsage, log *slog.Logger) {
	if dispatched {
		if err := lease.SettleUsage(ctx, usage); err != nil {
			log.Warn("limit reservation settlement failed", "error", err.Error())
		}
		return
	}
	if err := lease.Refund(ctx); err != nil {
		log.Warn("limit reservation refund failed", "error", err.Error())
	}
}

const maxEstimate = estimate.MaxTokens

func KeyReservationEstimate(perAttempt int64, attempts int) int64 {
	return multiplyBounded(perAttempt, int64(max(attempts, 1)))
}

func SettledAttemptTokens(fact *events.AttemptFact, estimate int64) *int64 {
	if fact == nil {
		return nil
	}
	actual := TotalTokens(fact.Usage)
	if actual != nil && fact.BillingUncertain {
		*actual = max(*actual, estimate)
	}
	return actual
}

func multiplyBounded(a, b int64) int64 {
	if a > maxEstimate/b {
		return maxEstimate
	}
	return a * b
}

func AddBounded(a, b int64) int64 {
	if a > maxEstimate-b {
		return maxEstimate
	}
	return a + b
}

func TotalTokens(usage *wire.Usage) *int64 {
	if usage == nil {
		return nil
	}
	if usage.InputTokens < 0 || usage.OutputTokens < 0 {
		return nil
	}
	total := AddBounded(min(usage.InputTokens, maxEstimate), min(usage.OutputTokens, maxEstimate))
	total = max(total, min(usage.TotalTokens, maxEstimate))
	return &total
}

func share(supply routing.Supply, priority string) admission.Share {
	if !supply.Shared() {
		return admission.Share{}
	}
	priority = cmp.Or(priority, routing.PriorityNormal)
	return admission.Share{Class: priority, Percent: supply.PriorityShares.Of(priority), SaturationPercent: *supply.SaturationPercent}
}

func (a *Admission) checkPendingTokenAccounting(ctx context.Context, owner string) *fault.Error {
	return a.checkPendingTokenOwners(ctx, []string{owner})
}
