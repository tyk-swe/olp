package quota

import (
	"context"
	"errors"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

// CostReservation is what a request asks to hold against the cost budgets of its
// applicable caller and aggregate boundaries while it is in flight. The zero value holds nothing:
// the request is judged on the spend accrued so far, which is how a request that
// nobody can price is treated.
type CostReservation struct {
	// Amount is the cost estimate as canonical decimal text, empty for none;
	// charge is the estimate a charge-basis budget enforces, which equals the
	// cost estimate when the consumer holds no rate card.
	Amount, Charge string
	// RequestID is the identifier accounting will record the request's spend
	// under, which is how that spend later replaces the reservation.
	RequestID string
}

// amountFor is the estimate one owner's basis enforces.
func (r CostReservation) amountFor(basis limits.Basis) string {
	return basis.Pick(r.Amount, r.Charge)
}

func (r CostReservation) On(request admission.Request) admission.Request {
	if request.Cost == nil {
		return request
	}
	return admission.Request{
		Lookup: request.Lookup, LeaseTTL: request.LeaseTTL, Rate: request.Rate,
		Cost: request.Cost.Holding(r.amountFor(request.Cost.Owner.Basis), r.RequestID),
	}
}

// The quotas that can reject an attempt before it is dispatched.
const (
	Connection  = "connection"
	Slot        = "slot"
	SharedGroup = "shared_group"
	// quotaRoute is a route's own spend cap, which every target shares.
	Route = "route"
	// Model is an API key's per-model limit for a resolved upstream model.
	Model = "model"
)

func (a *Admission) GrowCost(ctx context.Context, lease *admission.Lease, hold CostReservation, ttl time.Duration) *fault.Error {
	if e := a.CheckCostAccounting(ctx); e != nil {
		return e
	}
	if e := a.CheckPendingCostOwners(ctx, lease.CostOwnerIDs()); e != nil {
		return e
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	err := lease.GrowCost(decision, hold.Amount, hold.Charge, hold.RequestID, ttl)
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		a.RecordRejection(exceeded.Dimension)
		return RateLimitedBasis(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate, exceeded.Basis, exceeded.NoRetry)
	}
	if err != nil {
		return LimitsUnavailable()
	}
	return nil
}
