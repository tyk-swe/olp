package admission

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

func (l *Limiter) ReserveAll(ctx context.Context, requests []Request) ([]*Lease, int, error) {
	if len(requests) == 0 {
		return nil, -1, nil
	}
	if len(requests) == 1 {
		lease, err := l.Reserve(ctx, requests[0])
		if err != nil {
			return nil, 0, err
		}
		return []*Lease{lease}, -1, nil
	}
	for i := range requests {
		if err := requests[i].validate(); err != nil {
			return nil, i, err
		}
	}
	costs, failIdx, err := l.reserveCostBatch(ctx, requests)
	if err != nil {
		return nil, failIdx, err
	}
	rates, failIdx, err := l.reserveRateBatch(ctx, requests)
	if err != nil {
		leases := make([]*Lease, 0, len(requests))
		for i := range requests {
			if costs[i] != nil || rates[i] != nil {
				leases = append(leases, &Lease{limiter: l, cost: costs[i], rate: rates[i]})
			}
		}
		_ = RefundAll(ctx, leases...)
		return nil, failIdx, err
	}
	leases := make([]*Lease, len(requests))
	for i := range requests {
		leases[i] = &Lease{limiter: l, cost: costs[i], rate: rates[i]}
	}
	return leases, -1, nil
}

type costBatchEntry struct {
	reqIdx int
	budget limits.CostBudget
	held   *costReservation
	call   scripts.Call
}

func (l *Limiter) reserveCostBatch(ctx context.Context, requests []Request) ([]*costHold, int, error) {
	entries := make([]costBatchEntry, 0, len(requests))
	for i, r := range requests {
		if r.Cost == nil {
			continue
		}
		b := *r.Cost
		var held *costReservation
		var call scripts.Call
		if b.Estimate == nil {
			call = l.scripts.ReserveCostCall(scripts.BudgetCaps(b), "0", "", 0)
		} else {
			held = &costReservation{hold: scripts.CostHold{Owner: b.Owner, LeaseID: limits.HyphenatedUUID(b.Estimate.RequestID)}}
			call = l.scripts.ReserveCostCall(scripts.BudgetCaps(b), b.Estimate.Amount, held.hold.LeaseID, r.LeaseTTL+costGrace)
		}
		entries = append(entries, costBatchEntry{reqIdx: i, budget: b, held: held, call: call})
	}
	holds := make([]*costHold, len(requests))
	if len(entries) == 0 {
		return holds, -1, nil
	}
	calls := make([]scripts.Call, len(entries))
	for i, e := range entries {
		calls[i] = e.call
	}
	errs := l.scripts.RunCalls(ctx, calls)
	errs = l.repairCostBatch(ctx, entries, errs)
	failIdx := -1
	var firstErr error
	for i, err := range errs {
		if err != nil {
			if failIdx < 0 {
				failIdx, firstErr = entries[i].reqIdx, err
			}
		}
	}
	if failIdx >= 0 {
		l.refundFailedCostBatch(ctx, entries, errs)
		return nil, failIdx, firstErr
	}
	for _, e := range entries {
		holds[e.reqIdx] = &costHold{budget: e.budget, reservation: e.held}
	}
	return holds, -1, nil
}

func (l *Limiter) repairCostBatch(ctx context.Context, entries []costBatchEntry, errs []error) []error {
	var missing []int
	for i, err := range errs {
		if errors.Is(err, scripts.ErrDurableMissing) {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return errs
	}
	syncResults := make(map[string]error, len(missing))
	var retryIdx []int
	var retryCalls []scripts.Call
	for _, idx := range missing {
		ownerID := entries[idx].budget.Owner.ID
		syncErr, synced := syncResults[ownerID]
		if !synced {
			syncErr = l.durable.SyncOwner(ctx, ownerID)
			syncResults[ownerID] = syncErr
		}
		if syncErr != nil {
			errs[idx] = syncErr
			continue
		}
		retryIdx = append(retryIdx, idx)
		retryCalls = append(retryCalls, entries[idx].call)
	}
	if len(retryCalls) == 0 {
		return errs
	}
	retryErrs := l.scripts.RunCalls(ctx, retryCalls)
	for i, err := range retryErrs {
		errs[retryIdx[i]] = err
	}
	return errs
}

func (l *Limiter) refundFailedCostBatch(ctx context.Context, entries []costBatchEntry, errs []error) {
	var leases []*Lease
	for i, e := range entries {
		if e.held == nil {
			continue
		}
		if errs[i] == nil || ambiguous(errs[i]) {
			leases = append(leases, &Lease{limiter: l, cost: &costHold{budget: e.budget, reservation: e.held}})
		}
	}
	if len(leases) > 0 {
		_ = RefundAll(ctx, leases...)
	}
}

func (l *Limiter) reserveRateBatch(ctx context.Context, requests []Request) ([]*rateHold, int, error) {
	type rateEntry struct {
		reqIdx      int
		reservation scripts.RateReservation
		grant       scripts.RateGrant
	}
	entries := make([]rateEntry, 0, len(requests))
	for i, r := range requests {
		if !r.Rate.applies() {
			continue
		}
		entries = append(entries, rateEntry{reqIdx: i, reservation: buildRateReservation(r)})
	}
	holds := make([]*rateHold, len(requests))
	if len(entries) == 0 {
		return holds, -1, nil
	}
	calls := make([]scripts.Call, len(entries))
	for i := range entries {
		calls[i] = l.scripts.ReserveRateCall(entries[i].reservation, &entries[i].grant)
	}
	errs := l.scripts.RunCalls(ctx, calls)
	failIdx := -1
	var firstErr error
	for i, err := range errs {
		if err != nil {
			if failIdx < 0 {
				failIdx, firstErr = entries[i].reqIdx, err
			}
			continue
		}
		holds[entries[i].reqIdx] = buildRateHold(requests[entries[i].reqIdx], entries[i].reservation, entries[i].grant)
	}
	if failIdx >= 0 {
		return holds, failIdx, firstErr
	}
	return holds, -1, nil
}

type taggedCall struct {
	limiter *Limiter
	label   string
	call    scripts.Call
	once    bool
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

func settleBatch(ctx context.Context, retryable, finalCosts []taggedCall) error {
	if len(retryable) == 0 {
		return runOnceBatch(ctx, settleTimeout, finalCosts)
	}
	if len(finalCosts) == 0 {
		return cleanupBatch(ctx, retryable)
	}
	combined := make([]taggedCall, 0, len(retryable)+len(finalCosts))
	combined = append(combined, retryable...)
	for _, op := range finalCosts {
		op.once = true
		combined = append(combined, op)
	}
	return executeCleanupBatch(ctx, combined)
}

func cleanupBatch(ctx context.Context, ops []taggedCall) error {
	if len(ops) == 0 {
		return nil
	}
	return executeCleanupBatch(ctx, ops)
}

func executeCleanupBatch(ctx context.Context, ops []taggedCall) error {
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
				if err == nil {
					continue
				}
				if pending[i].once {
					failures = append(failures, wrapTagged(pending[i].label, err))
					continue
				}
				nextPending = append(nextPending, pending[i])
				nextErrs = append(nextErrs, err)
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
