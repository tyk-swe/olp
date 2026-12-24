package quota

import (
	"cmp"
	"context"
	"errors"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (a *Admission) reserveCallerBatch(ctx context.Context, keyID string, boundaries []callerBoundary) (*admission.Lease, *fault.Error, bool) {
	if len(boundaries) == 0 {
		return nil, nil, true
	}
	requests := make([]admission.Request, len(boundaries))
	for i, b := range boundaries {
		if failure := b.validate(); failure != nil {
			return nil, failure, true
		}
		requests[i] = b.request
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	leases, failIdx, err := a.limiter.ReserveAll(decision, requests)
	cancel()
	if err == nil {
		return joinBoundaryLeases(boundaries, leases), nil, true
	}
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		if boundaries[failIdx].softCost && isCostDimension(exceeded.Dimension) {
			return nil, nil, false
		}
		a.RecordRejection(exceeded.Dimension)
		return nil, boundaries[failIdx].onExceeded(exceeded), true
	}
	if a.policy != nil && a.policy() == admission.FailOpen && len(boundaries) > 1 {
		return nil, nil, false
	}
	if refusal := a.Outage(keyID, boundaries[failIdx].costBudgeted, err); refusal != nil {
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

func (a *Admission) reserveCallerSequential(ctx context.Context, keyID string, boundaries []callerBoundary, tracker *pendingTracker) (*admission.Lease, *fault.Error) {
	var chain *admission.Lease
	for _, boundary := range boundaries {
		lease, failure := a.reserveCallerBoundary(ctx, keyID, boundary, tracker)
		if failure != nil {
			SettleKey(ctx, chain, false, nil, a.Logger())
			return nil, failure
		}
		if lease != nil {
			lease.Join(chain)
			chain = lease
		}
	}
	return chain, nil
}

func (a *Admission) reserveCallerBoundary(ctx context.Context, keyID string, boundary callerBoundary, tracker *pendingTracker) (*admission.Lease, *fault.Error) {
	if boundary.endUserFailure != nil {
		return nil, boundary.endUserFailure
	}
	if failure := tracker.checkBoundary(ctx, a, boundary); failure != nil {
		return nil, failure
	}
	if !a.Ready() || boundary.missingSequentialOwner {
		return nil, LimitsUnavailable()
	}
	if failure := boundary.validate(); failure != nil {
		return nil, failure
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	lease, err := a.limiter.Reserve(decision, boundary.request)
	if err == nil {
		return lease, nil
	}
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		if boundary.softCost && isCostDimension(exceeded.Dimension) {
			a.recordSoftExhaustion(exceeded.Dimension, boundary.costOwner)
			rate := boundary.request.Rate
			if rate.RequestsPerMinute == nil && rate.TokensPerMinute == nil && rate.MaxConcurrency == nil {
				return nil, nil
			}
			rateOnly := boundary.request
			rateOnly.Cost = nil
			rateLease, rateErr := a.limiter.Reserve(decision, rateOnly)
			if rateErr == nil {
				return rateLease, nil
			}
			if rateExceeded, ok := errors.AsType[*limits.ExceededError](rateErr); ok {
				a.RecordRejection(rateExceeded.Dimension)
				return nil, boundary.onExceeded(rateExceeded)
			}
			return nil, a.Outage(cmp.Or(boundary.outageKeyID, keyID), false, rateErr)
		}
		a.RecordRejection(exceeded.Dimension)
		return nil, boundary.onExceeded(exceeded)
	}
	return nil, a.Outage(cmp.Or(boundary.outageKeyID, keyID), boundary.costBudgeted, err)
}
