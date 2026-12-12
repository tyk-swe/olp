package quota

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Holds struct {
	spent   Bounds
	caps    []capHold
	checked bool
}

func (h *Holds) AccountingChecked() { h.checked = true }

func (h *Holds) Including(next Bounds) Bounds { return h.spent.Add(next) }

type CapResult struct {
	Owners  []string
	Quota   string
	Refusal *TargetRefusal
}

type capHold struct {
	owner      string
	lease      *admission.Lease
	dispatched bool
	reserved   rates.Cost
	spent      rates.Cost
}

type pendingCap struct {
	owner CappedOwner
	index int
	bound rates.Cost
}

func (h *Holds) Reserve(ctx context.Context, a *Admission, candidates [3]CappedOwner, requestID string, deadline time.Time, cost func() rates.Cost) CapResult {
	active := make([]CappedOwner, 0, 3)
	for _, owner := range candidates {
		if owner.Limits != nil {
			active = append(active, owner)
		}
	}
	if len(active) == 0 {
		return CapResult{}
	}
	if !h.checked {
		if e := a.CheckCostAccounting(ctx); e != nil {
			return CapResult{Quota: active[0].Quota}
		}
		h.checked = true
	}
	ownerIDs := make([]string, len(active))
	for i, owner := range active {
		ownerIDs[i] = owner.ID
	}
	if e := a.CheckPendingCostOwners(ctx, ownerIDs); e != nil {
		return CapResult{Quota: active[0].Quota}
	}
	toReserve, toGrow, skipQuota := h.planCapUpdates(a, cost(), active)
	if skipQuota != "" {
		return CapResult{Quota: skipQuota}
	}
	ttl := max(time.Until(deadline), time.Second)
	if failed := h.reserveNewCaps(ctx, a, requestID, toReserve, ttl); failed.Quota != "" {
		return failed
	}
	if failed := h.growExistingCaps(ctx, a, requestID, toGrow, ttl); failed.Quota != "" {
		return failed
	}
	return CapResult{Owners: ownerIDs}
}

func (h *Holds) planCapUpdates(a *Admission, attemptBound rates.Cost, active []CappedOwner) (toReserve, toGrow []pendingCap, skipQuota string) {
	for _, owner := range active {
		index := slices.IndexFunc(h.caps, func(h capHold) bool { return h.owner == owner.ID })
		bound := attemptBound
		if index >= 0 {
			bound = h.caps[index].spent.Add(bound)
			if bound.Cmp(h.caps[index].reserved) <= 0 {
				continue
			}
		}
		if !a.Ready() {
			return nil, nil, owner.Quota
		}
		if index < 0 || !h.caps[index].lease.HasCostReservation() {
			toReserve = append(toReserve, pendingCap{owner: owner, index: index, bound: bound})
		} else {
			toGrow = append(toGrow, pendingCap{owner: owner, index: index, bound: bound})
		}
	}
	return toReserve, toGrow, ""
}

func (h *Holds) reserveNewCaps(ctx context.Context, a *Admission, requestID string, items []pendingCap, ttl time.Duration) CapResult {
	if len(items) == 0 {
		return CapResult{}
	}
	requests := make([]admission.Request, len(items))
	for i, item := range items {
		amount := CostReservation{RequestID: requestID}
		if !item.bound.IsZero() {
			amount.Amount = item.bound.String()
		}
		requests[i] = amount.On(CapRequest(item.owner, ttl))
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	leases, failIdx, err := a.ReserveAll(decision, requests)
	cancel()
	if err != nil {
		return a.capError(items[failIdx].owner, err)
	}
	for i, item := range items {
		if item.index < 0 {
			h.caps = append(h.caps, capHold{owner: item.owner.ID, lease: leases[i], reserved: item.bound})
		} else {
			h.caps[item.index].lease, h.caps[item.index].reserved = leases[i], item.bound
		}
	}
	return CapResult{}
}

func (h *Holds) growExistingCaps(ctx context.Context, a *Admission, requestID string, items []pendingCap, ttl time.Duration) CapResult {
	for _, item := range items {
		amount := CostReservation{RequestID: requestID}
		if !item.bound.IsZero() {
			amount.Amount = item.bound.String()
		}
		decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
		err := h.caps[item.index].lease.GrowCost(decision, amount.Amount, amount.Amount, amount.RequestID, ttl)
		cancel()
		if err != nil {
			return a.capError(item.owner, err)
		}
		h.caps[item.index].reserved = item.bound
	}
	return CapResult{}
}

func (a *Admission) capError(owner CappedOwner, err error) CapResult {
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		return CapResult{Quota: owner.Quota, Refusal: &TargetRefusal{Dimension: exceeded.Dimension, Quota: owner.Quota, RetryAfter: exceeded.RetryAfter}}
	}
	a.Logger().Warn("skipping a target whose spend cap is unreadable", "owner_id", owner.ID, "error", err.Error())
	return CapResult{Quota: owner.Quota}
}

func (h *Holds) Spend(owners []string, bounds Bounds) {
	h.spent = h.spent.Add(bounds)
	for i := range h.caps {
		if slices.Contains(owners, h.caps[i].owner) {
			h.caps[i].dispatched = true
			h.caps[i].spent = h.caps[i].spent.Add(bounds.Cost)
		}
	}
}

func (h *Holds) takeCapLeases(evidence Evidence) (settled, refunded []*admission.Lease) {
	for _, hold := range h.caps {
		if hold.lease == nil {
			continue
		}
		if hold.dispatched {
			if hold.lease.HasCostReservation() {
				actual := evidence.Cost(hold.owner).String()
				hold.lease.SetActualCost(actual, actual)
			}
			settled = append(settled, hold.lease)
		} else {
			refunded = append(refunded, hold.lease)
		}
	}
	h.caps = nil
	return settled, refunded
}
