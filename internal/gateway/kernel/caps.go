package kernel

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"

	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

// capHold is a request's reservation against one supply-side spend cap. The
// reservation grows before each dispatch to cover the estimates of all work
// handed to that owner. It settles once with the request.
type capHold struct {
	owner      string
	lease      *admission.Lease
	dispatched bool
	reserved   rates.Cost
	spent      rates.Cost
}

// capCheck is the outcome of holding an attempt's spend caps. Owners are the
// capped owners its spend counts against. Quota names the cap that stopped the
// attempt, if any: refusal is set when that cap is exhausted, and nil when its
// state could not be read.
type capCheck struct {
	owners  []string
	quota   string
	refusal *AttemptFailure
}

// holdCaps reserves the attempt's estimated cost against every spend cap it
// is subject to. An exhausted cap refuses the attempt; a cap whose state
// cannot be read skips the target, as an unreadable quota does.
type pendingCap struct {
	owner quota.CappedOwner
	index int
	bound rates.Cost
}

func (s *Server) holdCaps(ctx context.Context, x *Call, attempt routing.Attempt, provider *routing.Provider, slot *routing.Slot, deadline time.Time) capCheck {
	x.commitmentsAt = s.Now()
	if x.freeRetainedControl() || (x.callerCostExempt() && provider.CredentialSource == "caller") {
		return capCheck{}
	}
	active := make([]quota.CappedOwner, 0, 3)
	for _, owner := range quota.AttemptCaps(x.Route, provider, slot) {
		if owner.Limits != nil {
			active = append(active, owner)
		}
	}
	if len(active) == 0 {
		return capCheck{}
	}
	if !x.costChecked {
		if e := s.deps.Admission.CheckCostAccounting(ctx); e != nil {
			return capCheck{quota: active[0].Quota}
		}
		x.costChecked = true
	}
	ownerIDs := make([]string, len(active))
	for i, owner := range active {
		ownerIDs[i] = owner.ID
	}
	if e := s.deps.Admission.CheckPendingCostOwners(ctx, ownerIDs); e != nil {
		return capCheck{quota: active[0].Quota}
	}
	toReserve, toGrow, skipQuota := s.planCapUpdates(x, attempt, active)
	if skipQuota != "" {
		return capCheck{quota: skipQuota}
	}
	ttl := max(time.Until(deadline), time.Second)
	if failed := s.reserveNewCaps(ctx, x, toReserve, ttl); failed.quota != "" {
		return failed
	}
	if failed := s.growExistingCaps(ctx, x, toGrow, ttl); failed.quota != "" {
		return failed
	}
	return capCheck{owners: ownerIDs}
}

func (s *Server) planCapUpdates(x *Call, attempt routing.Attempt, active []quota.CappedOwner) (toReserve, toGrow []pendingCap, skipQuota string) {
	attemptBound := x.attemptCostBound(attempt)
	for _, owner := range active {
		index := slices.IndexFunc(x.caps, func(h capHold) bool { return h.owner == owner.ID })
		bound := attemptBound
		if index >= 0 {
			bound = x.caps[index].spent.Add(bound)
			if bound.Cmp(x.caps[index].reserved) <= 0 {
				continue
			}
		}
		if !s.deps.Admission.Ready() {
			return nil, nil, owner.Quota
		}
		if index < 0 || !x.caps[index].lease.HasCostReservation() {
			toReserve = append(toReserve, pendingCap{owner: owner, index: index, bound: bound})
		} else {
			toGrow = append(toGrow, pendingCap{owner: owner, index: index, bound: bound})
		}
	}
	return toReserve, toGrow, ""
}

func (s *Server) reserveNewCaps(ctx context.Context, x *Call, items []pendingCap, ttl time.Duration) capCheck {
	if len(items) == 0 {
		return capCheck{}
	}
	requests := make([]admission.Request, len(items))
	for i, item := range items {
		amount := quota.CostReservation{RequestID: x.request.accountingID()}
		if !item.bound.IsZero() {
			amount.Amount = item.bound.String()
		}
		requests[i] = amount.On(quota.CapRequest(item.owner, ttl))
	}
	decision, cancel := context.WithTimeout(ctx, quota.ReserveTimeout)
	leases, failIdx, err := s.deps.Admission.ReserveAll(decision, requests)
	cancel()
	if err != nil {
		return s.capError(items[failIdx].owner, err)
	}
	for i, item := range items {
		if item.index < 0 {
			x.caps = append(x.caps, capHold{owner: item.owner.ID, lease: leases[i], reserved: item.bound})
		} else {
			x.caps[item.index].lease, x.caps[item.index].reserved = leases[i], item.bound
		}
	}
	return capCheck{}
}

func (s *Server) growExistingCaps(ctx context.Context, x *Call, items []pendingCap, ttl time.Duration) capCheck {
	for _, item := range items {
		amount := quota.CostReservation{RequestID: x.request.accountingID()}
		if !item.bound.IsZero() {
			amount.Amount = item.bound.String()
		}
		decision, cancel := context.WithTimeout(ctx, quota.ReserveTimeout)
		err := x.caps[item.index].lease.GrowCost(decision, amount.Amount, amount.Amount, amount.RequestID, ttl)
		cancel()
		if err != nil {
			return s.capError(item.owner, err)
		}
		x.caps[item.index].reserved = item.bound
	}
	return capCheck{}
}

func (s *Server) capError(owner quota.CappedOwner, err error) capCheck {
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		return capCheck{quota: owner.Quota, refusal: &AttemptFailure{class: classBudget, quota: owner.Quota, retryAfter: exceeded.RetryAfter}}
	}
	s.deps.Admission.Logger().Warn("skipping a target whose spend cap is unreadable", "owner_id", owner.ID, "error", err.Error())
	return capCheck{quota: owner.Quota}
}

// spendCaps marks the caps an attempt was dispatched against, whose
// reservations settle at cost rather than being given back.
func (x *Call) spendCaps(owners []string, attempt routing.Attempt) {
	bound := x.attemptCostBound(attempt)
	x.spentCost = x.spentCost.Add(bound)
	x.spentCharge = x.spentCharge.Add(x.attemptChargeBound(attempt, bound))
	for i := range x.caps {
		if slices.Contains(owners, x.caps[i].owner) {
			x.caps[i].dispatched = true
			x.caps[i].spent = x.caps[i].spent.Add(bound)
		}
	}
}

func (s *Server) takeCapLeases(x *Call) (settled, refunded []*admission.Lease) {
	for _, hold := range x.caps {
		if hold.lease == nil {
			continue
		}
		if hold.dispatched {
			if hold.lease.HasCostReservation() {
				actual := x.costOf(hold.owner).String()
				hold.lease.SetActualCost(actual, actual)
			}
			settled = append(settled, hold.lease)
		} else {
			refunded = append(refunded, hold.lease)
		}
	}
	x.caps = nil
	return settled, refunded
}

// SettleCaps replaces each cap reservation with what the attempts counted
// against its owner cost, or gives it back when none of them was dispatched.
func (s *Server) SettleCaps(ctx context.Context, x *Call) {
	settled, refunded := s.takeCapLeases(x)
	if len(settled) > 0 {
		if err := admission.SettleUsageAll(ctx, nil, settled...); err != nil {
			s.Log.Warn("limit reservation settlement failed", "error", err.Error())
		}
	}
	if len(refunded) > 0 {
		if err := admission.RefundAll(ctx, refunded...); err != nil {
			s.Log.Warn("limit reservation refund failed", "error", err.Error())
		}
	}
}
