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
	totalBudgetRejections       atomic.Int64
	dailyBudgetThrottles        atomic.Int64
	weeklyBudgetThrottles       atomic.Int64
	monthlyBudgetThrottles      atomic.Int64
	totalBudgetThrottles        atomic.Int64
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
	case limits.DimensionTotalCost:
		return a.totalBudgetRejections.Load()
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
	case limits.DimensionTotalCost:
		a.totalBudgetRejections.Add(1)
	}
}

func isCostDimension(dimension limits.Dimension) bool {
	return dimension == limits.DimensionDailyCost || dimension == limits.DimensionWeeklyCost || dimension == limits.DimensionMonthlyCost || dimension == limits.DimensionTotalCost
}

func (a *Admission) BudgetThrottles(dimension limits.Dimension) int64 {
	if a == nil {
		return 0
	}
	switch dimension {
	case limits.DimensionDailyCost:
		return a.dailyBudgetThrottles.Load()
	case limits.DimensionWeeklyCost:
		return a.weeklyBudgetThrottles.Load()
	case limits.DimensionMonthlyCost:
		return a.monthlyBudgetThrottles.Load()
	case limits.DimensionTotalCost:
		return a.totalBudgetThrottles.Load()
	}
	return 0
}

func (a *Admission) recordThrottledAdmission(dimension limits.Dimension, owner string, percent int) {
	switch dimension {
	case limits.DimensionDailyCost:
		a.dailyBudgetThrottles.Add(1)
	case limits.DimensionWeeklyCost:
		a.weeklyBudgetThrottles.Add(1)
	case limits.DimensionMonthlyCost:
		a.monthlyBudgetThrottles.Add(1)
	case limits.DimensionTotalCost:
		a.totalBudgetThrottles.Add(1)
	}
	a.Logger().Warn("budget exhausted; admitting request under throttled rate limits", "dimension", string(dimension), "owner", owner, "throttle_percent", percent)
}

func (a *Admission) recordSoftExhaustion(dimension limits.Dimension, owner string) {
	a.RecordRejection(dimension)
	a.Logger().Warn("soft budget exhausted; allowing request", "dimension", string(dimension), "owner", owner)
}

const (
	ReserveTimeout          = time.Second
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
	return RateLimitedBasis(dimension, retryAfter, estimate, limits.BasisCost, false)
}

func RateLimitedBasis(dimension limits.Dimension, retryAfter time.Duration, estimate bool, basis limits.Basis, noRetry bool) *fault.Error {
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
	case limits.DimensionDailyCost, limits.DimensionWeeklyCost, limits.DimensionMonthlyCost, limits.DimensionTotalCost:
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
	err := &fault.Error{
		Status:  http.StatusTooManyRequests,
		Type:    "rate_limit_error",
		Code:    code,
		Message: message,
		NoRetry: noRetry,
	}
	if !noRetry {
		err.RetryAfter = retryHint(dimension, retryAfter)
	}
	return err
}

func retryHint(dimension limits.Dimension, retryAfter time.Duration) time.Duration {
	if dimension == limits.DimensionConcurrency {
		retryAfter = min(retryAfter, maxConcurrencyRetryHint)
	}
	return max(retryAfter, time.Second)
}

type KeyRequest struct {
	Exclude keyauthority.Dimensions
	Surface string
	Tokens  int64
	TTL     time.Duration
	Cost    CostReservation
}

func (a *Admission) ReserveKey(ctx context.Context, applicable keyauthority.ApplicableLimits, req KeyRequest) (*admission.Lease, *fault.Error) {
	selected := applicable.Without(req.Exclude)
	boundaries := req.callerBoundaries(&selected)
	if len(boundaries) == 0 {
		return nil, nil
	}
	tracker := &pendingTracker{}
	if a.Ready() {
		if failure := a.precheckCallerOwners(ctx, boundaries, tracker); failure != nil {
			return nil, failure
		}
		if lease, failure, handled := a.reserveCallerBatch(ctx, applicable.KeyID(), boundaries); handled {
			return lease, failure
		}
	}
	return a.reserveCallerSequential(ctx, applicable.KeyID(), boundaries, tracker)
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
	SettleKeys(ctx, dispatched, actual, log, lease)
}

func SettleKeys(ctx context.Context, dispatched bool, actual *int64, log *slog.Logger, leases ...*admission.Lease) {
	var usage *admission.TokenUsage
	if actual != nil {
		usage = &admission.TokenUsage{Total: *actual}
	}
	settleLeases(ctx, dispatched, usage, log, leases...)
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
