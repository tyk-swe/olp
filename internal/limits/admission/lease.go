package admission

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

const (
	cleanupAttempts = 3
	cleanupTimeout  = 250 * time.Millisecond
	cleanupBackoff  = 25 * time.Millisecond
	settleTimeout   = 100 * time.Millisecond
)

type Lease struct {
	limiter *Limiter
	rate    *rateHold
	cost    *costHold
	joined  *Lease
}

type rateHold struct {
	hold             scripts.RateHold
	tokens           int64
	inputTokens      int64
	outputTokens     int64
	countsTokens     bool
	countsInput      bool
	countsOutput     bool
	countsRequest    bool
	holdsConcurrency bool
	creditCombined   bool
	reported         *rateAnswer
}

func (h *rateHold) countsAnyTokens() bool {
	return h.countsTokens || h.countsInput || h.countsOutput
}

type TokenUsage struct {
	Input  int64
	Output int64
	Total  int64
	Credit bool
}

type rateAnswer struct {
	state limits.RateState
	at    time.Time
}

type costHold struct {
	budget      limits.CostBudget
	reservation *costReservation
	actual      string
}

type costReservation struct {
	hold scripts.CostHold
}

func (le *Lease) Join(other *Lease) {
	if le == nil || other == nil || le == other {
		return
	}
	if le.joined == nil {
		le.joined = other
		return
	}
	le.joined.Join(other)
}

func (le *Lease) CostOwnerIDs() []string {
	if le == nil {
		return nil
	}
	if le.cost == nil {
		return le.joined.CostOwnerIDs()
	}
	return append([]string{le.cost.budget.Owner.ID}, le.joined.CostOwnerIDs()...)
}

func (le *Lease) GrowCost(ctx context.Context, cost, charge, requestID string, ttl time.Duration) error {
	if le == nil {
		return nil
	}
	if err := le.joined.GrowCost(ctx, cost, charge, requestID, ttl); err != nil {
		return err
	}
	if le.cost == nil {
		return nil
	}
	grown := le.cost.budget
	grown.Estimate = &limits.Estimate{Amount: grown.Owner.Basis.Pick(cost, charge), RequestID: requestID}
	if err := grown.Validate(); err != nil {
		return err
	}
	reservation, err := le.limiter.reserveCost(ctx, grown, ttl, le.cost.reservation != nil)
	if err != nil {
		return err
	}
	le.cost.reservation = reservation
	return nil
}

func (le *Lease) RateState() limits.RateState {
	if le == nil || le.rate == nil || le.rate.reported == nil {
		return limits.RateState{}
	}
	return le.rate.reported.state
}

func (le *Lease) RateReset() time.Duration {
	state := le.RateState()
	if !state.Limited() {
		return 0
	}
	left := state.ResetAfter - time.Since(le.rate.reported.at)
	if left <= 0 {
		return 0
	}
	return (left + time.Millisecond - 1).Truncate(time.Millisecond)
}

func (le *Lease) HasCostReservation() bool {
	return le != nil && (le.cost != nil && le.cost.reservation != nil || le.joined.HasCostReservation())
}

func (le *Lease) SetActualCost(cost, charge string) {
	if le == nil {
		return
	}
	if le.cost != nil {
		le.cost.actual = le.cost.budget.Owner.Basis.Pick(cost, charge)
	}
	le.joined.SetActualCost(cost, charge)
}

func (le *Lease) held() *costReservation {
	if le.cost == nil {
		return nil
	}
	return le.cost.reservation
}

func zeroAmount(amount string) bool {
	digits := strings.Replace(amount, ".", "", 1)
	return digits != "" && strings.Trim(digits, "0") == ""
}

func (l *Limiter) release(ctx context.Context, hold scripts.CostHold) error {
	return cleanup(ctx, func(ctx context.Context) error { return l.scripts.SettleCost(ctx, hold, "0", 0) })
}

func (l *Limiter) releaseOnce(ctx context.Context, hold scripts.CostHold) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	_ = l.scripts.SettleCost(ctx, hold, "0", 0)
}

func (le *Lease) abandonCost(ctx context.Context, outage bool) {
	held := le.held()
	switch {
	case held == nil:
	case outage:
		le.limiter.releaseOnce(ctx, held.hold)
	default:
		_ = le.limiter.release(ctx, held.hold)
	}
}

func (h *rateHold) refundAmounts() (tokens, input, output int64) {
	if h.countsTokens {
		tokens = h.tokens
	}
	if h.countsInput {
		input = h.inputTokens
	}
	if h.countsOutput {
		output = h.outputTokens
	}
	return tokens, input, output
}

func (le *Lease) Reconcile(ctx context.Context, actualTokens int64) error {
	return le.reconcileUsage(ctx, TokenUsage{Total: actualTokens})
}

func tokenAdjustment(counts, credit bool, actual, reserved int64) int64 {
	if !counts {
		return 0
	}
	if credit {
		return actual - reserved
	}
	return max(int64(0), actual-reserved)
}

func (h *rateHold) adjustments(usage TokenUsage) (combined, input, output int64) {
	return tokenAdjustment(h.countsTokens, usage.Credit && h.creditCombined, usage.Total, h.tokens),
		tokenAdjustment(h.countsInput, usage.Credit, usage.Input, h.inputTokens),
		tokenAdjustment(h.countsOutput, usage.Credit, usage.Output, h.outputTokens)
}

func validateTokenUsage(usage TokenUsage) error {
	for _, actual := range [...]int64{usage.Input, usage.Output, usage.Total} {
		if actual < 0 || actual > limits.MaxCounter {
			return invalid("actual tokens must be a non-negative Lua-safe integer")
		}
	}
	return nil
}

func flattenLeases(leases ...*Lease) []*Lease {
	var all []*Lease
	for _, root := range leases {
		for cur := root; cur != nil; cur = cur.joined {
			all = append(all, cur)
		}
	}
	return all
}

func (le *Lease) reconcileUsage(ctx context.Context, usage TokenUsage) error {
	all := flattenLeases(le)
	if len(all) == 0 {
		return nil
	}
	var ops []taggedCall
	for _, lease := range all {
		rate := lease.rate
		if rate == nil || !rate.countsAnyTokens() {
			continue
		}
		if err := validateTokenUsage(usage); err != nil {
			return err
		}
		combined, input, output := rate.adjustments(usage)
		if combined == 0 && input == 0 && output == 0 {
			continue
		}
		ops = append(ops, taggedCall{
			limiter: lease.limiter,
			call:    lease.limiter.scripts.AdjustTokensCall(rate.hold, combined, input, output),
		})
	}
	return cleanupBatch(ctx, ops)
}

func (le *Lease) Refund(ctx context.Context) error {
	return RefundAll(ctx, le)
}

func RefundAll(ctx context.Context, leases ...*Lease) error {
	all := flattenLeases(leases...)
	if len(all) == 0 {
		return nil
	}
	ops := make([]taggedCall, 0, len(all)*2)
	for _, lease := range all {
		if held := lease.held(); held != nil {
			ops = append(ops, taggedCall{
				limiter: lease.limiter,
				call:    lease.limiter.scripts.SettleCostCall(held.hold, "0", 0),
			})
		}
		if rate := lease.rate; rate != nil {
			tokens, input, output := rate.refundAmounts()
			ops = append(ops, taggedCall{
				limiter: lease.limiter,
				call:    lease.limiter.scripts.RefundRateCall(rate.hold, rate.countsRequest, tokens, input, output),
			})
		}
	}
	if err := cleanupBatch(ctx, ops); err != nil {
		return fmt.Errorf("refund limit reservation: %w", err)
	}
	return nil
}

// Settle keeps what a dispatched request consumed and gives back the rest.
// Any cost recorded with SetActualCost settles last in a single attempt,
// since a lost settle only leaves the reservation to lapse and be removed
// by the request's spend accounting records.
func (le *Lease) Settle(ctx context.Context, actualTokens *int64) error {
	if actualTokens == nil {
		return le.SettleUsage(ctx, nil)
	}
	return le.SettleUsage(ctx, &TokenUsage{Total: *actualTokens})
}

func (le *Lease) SettleUsage(ctx context.Context, usage *TokenUsage) error {
	return SettleUsageAll(ctx, usage, le)
}

func SettleUsageAll(ctx context.Context, usage *TokenUsage, leases ...*Lease) error {
	all := flattenLeases(leases...)
	if len(all) == 0 {
		return nil
	}
	var validationErr error
	retryable := make([]taggedCall, 0, len(all)*2)
	finalCosts := make([]taggedCall, 0, len(all))
	for _, lease := range all {
		rate := lease.rate
		if usage != nil && rate != nil && rate.countsAnyTokens() && validationErr == nil {
			if err := validateTokenUsage(*usage); err != nil {
				validationErr = fmt.Errorf("reconcile limit reservation: %w", err)
			} else {
				combined, input, output := rate.adjustments(*usage)
				if combined != 0 || input != 0 || output != 0 {
					retryable = append(retryable, taggedCall{
						limiter: lease.limiter,
						label:   "reconcile limit reservation",
						call:    lease.limiter.scripts.AdjustTokensCall(rate.hold, combined, input, output),
					})
				}
			}
		}
		if rate != nil && rate.holdsConcurrency {
			retryable = append(retryable, taggedCall{
				limiter: lease.limiter,
				label:   "release limit reservation",
				call:    lease.limiter.scripts.ReleaseConcurrencyCall(rate.hold),
			})
		}
		if held := lease.held(); held != nil && lease.cost.actual != "" {
			if zeroAmount(lease.cost.actual) {
				retryable = append(retryable, taggedCall{
					limiter: lease.limiter,
					label:   "settle cost reservation",
					call:    lease.limiter.scripts.SettleCostCall(held.hold, "0", 0),
				})
			} else {
				finalCosts = append(finalCosts, taggedCall{
					limiter: lease.limiter,
					label:   "settle cost reservation",
					call:    lease.limiter.scripts.SettleCostCall(held.hold, lease.cost.actual, costGrace),
				})
			}
		}
	}
	return errors.Join(validationErr, cleanupBatch(ctx, retryable), runOnceBatch(ctx, settleTimeout, finalCosts))
}

type taggedCall struct {
	limiter *Limiter
	label   string
	call    scripts.Call
}

func wrapTagged(label string, err error) error {
	if label == "" {
		return err
	}
	return fmt.Errorf("%s: %w", label, err)
}

func groupByLimiter(ops []taggedCall) [][]taggedCall {
	if len(ops) == 0 {
		return nil
	}
	groups := make([][]taggedCall, 0, 1)
	byLimiter := make(map[*Limiter]int, 1)
	for _, op := range ops {
		index, ok := byLimiter[op.limiter]
		if !ok {
			index = len(groups)
			byLimiter[op.limiter] = index
			groups = append(groups, nil)
		}
		groups[index] = append(groups[index], op)
	}
	return groups
}

func cleanupBatch(ctx context.Context, ops []taggedCall) error {
	if len(ops) == 0 {
		return nil
	}
	detached := context.WithoutCancel(ctx)
	var failures []error
	for _, group := range groupByLimiter(ops) {
		pending := group
		lastErrs := make([]error, len(pending))
		for attempt := range cleanupAttempts {
			if attempt > 0 {
				time.Sleep(cleanupBackoff << (attempt - 1))
			}
			calls := make([]scripts.Call, len(pending))
			for i, op := range pending {
				calls[i] = op.call
			}
			attemptCtx, cancel := context.WithTimeout(detached, cleanupTimeout)
			errs := pending[0].limiter.scripts.RunCalls(attemptCtx, calls)
			cancel()
			nextPending := make([]taggedCall, 0, len(pending))
			nextErrs := make([]error, 0, len(pending))
			for i, err := range errs {
				if err != nil {
					nextPending = append(nextPending, pending[i])
					nextErrs = append(nextErrs, err)
				}
			}
			pending = nextPending
			lastErrs = nextErrs
			if len(pending) == 0 {
				break
			}
		}
		for i, op := range pending {
			failures = append(failures, wrapTagged(op.label, lastErrs[i]))
		}
	}
	return errors.Join(failures...)
}

func runOnceBatch(ctx context.Context, timeout time.Duration, ops []taggedCall) error {
	if len(ops) == 0 {
		return nil
	}
	detached := context.WithoutCancel(ctx)
	var failures []error
	for _, group := range groupByLimiter(ops) {
		calls := make([]scripts.Call, len(group))
		for i, op := range group {
			calls[i] = op.call
		}
		attemptCtx, cancel := context.WithTimeout(detached, timeout)
		errs := group[0].limiter.scripts.RunCalls(attemptCtx, calls)
		cancel()
		for i, err := range errs {
			if err != nil {
				failures = append(failures, wrapTagged(group[i].label, err))
			}
		}
	}
	return errors.Join(failures...)
}

func cleanup(ctx context.Context, run func(context.Context) error) error {
	// Cleanup must outlive the caller: a cancelled request still has to give back what it held.
	detached := context.WithoutCancel(ctx)
	failures := make([]error, 0, cleanupAttempts)
	for attempt := range cleanupAttempts {
		if attempt > 0 {
			time.Sleep(cleanupBackoff << (attempt - 1))
		}
		attemptCtx, cancel := context.WithTimeout(detached, cleanupTimeout)
		err := run(attemptCtx)
		cancel()
		if err == nil {
			return nil
		}
		failures = append(failures, err)
	}
	return failures[len(failures)-1]
}
