package resourcehttp

import (
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

// retainedPageLedger holds what a list page has reserved and spent on each
// route. It is written as reads are admitted and answered because the deferred
// settlement reads it when a later step panics. Route leases stay separate from
// the caller's page lease, so each route's cost budget grows and settles with
// only its own reads and never the whole page total.
type RetainedPageLedger struct {
	server      *kernel.Server
	x           *kernel.Call
	authority   authority.Authority
	callerCosts bool
	costChecked bool
	routes      map[string]*retainedRouteAccount
}

type retainedRouteAccount struct {
	lease                    *admission.Lease
	admitted, costsAdmitted  bool
	reserved, reservedCharge rates.Cost
	actual, actualCharge     rates.Cost
	lastRead                 *kernel.PinnedExchange
}

type RetainedReadCost struct {
	bound, charge rates.Cost
}

func (g *RetainedPageLedger) route(slug string) *retainedRouteAccount {
	if account := g.routes[slug]; account != nil {
		return account
	}
	account := &retainedRouteAccount{}
	g.routes[slug] = account
	return account
}

func (g *RetainedPageLedger) Settle(ctx context.Context) {
	zero := int64(0)
	for _, account := range g.routes {
		if account.lease == nil {
			continue
		}
		read := account.lastRead
		if read != nil && !read.Fact().BillingUncertain {
			account.lease.SetActualCost(account.actual.String(), account.actualCharge.String())
		}
		quota.SettleKey(ctx, account.lease, read != nil, &zero, g.server.Log)
	}
}

func (g *RetainedPageLedger) Admit(ctx context.Context, entry RetainedListEntry, overall time.Duration) (RetainedReadCost, *fault.Error) {
	g.x.BindRetainedRead(entry.Pin, entry.Route, entry.Admission)
	cost, refusal := g.reserve(ctx, entry, overall)
	if refusal != nil {
		return RetainedReadCost{}, refusal
	}
	if refusal := g.server.GateRetainedSlot(ctx, g.x, entry.Pin, entry.Route); refusal != nil {
		return RetainedReadCost{}, refusal
	}
	return cost, nil
}

func (g *RetainedPageLedger) reserve(ctx context.Context, entry RetainedListEntry, overall time.Duration) (RetainedReadCost, *fault.Error) {
	s, x, p, route := g.server, g.x, entry.Pin, entry.Route
	if !entry.Admission.Free() && !g.callerCosts {
		if failure := s.AdmitRetainedPageCost(ctx, x, g.authority, overall); failure != nil {
			return RetainedReadCost{}, failure
		}
		g.callerCosts = true
	}
	if refusal := g.admitRoute(ctx, entry, overall); refusal != nil {
		return RetainedReadCost{}, refusal
	}
	bound, charge, failure := s.ReserveRetainedReadCost(ctx, x, p, route)
	if failure != nil {
		return RetainedReadCost{}, failure
	}
	cost := RetainedReadCost{bound: bound, charge: charge}
	account := g.route(route.Slug)
	if account.lease == nil || cost.bound.IsZero() && cost.charge.IsZero() {
		return cost, nil
	}
	total, totalCharge := account.reserved.Add(cost.bound), account.reservedCharge.Add(cost.charge)
	if costErr := s.GrowRetainedPageRoute(ctx, x, account.lease, route, total, totalCharge); costErr != nil {
		return RetainedReadCost{}, costErr
	}
	account.reserved, account.reservedCharge = total, totalCharge
	return cost, nil
}

func (g *RetainedPageLedger) admitRoute(ctx context.Context, entry RetainedListEntry, overall time.Duration) *fault.Error {
	account := g.route(entry.Route.Slug)
	if account.admitted && (entry.Admission.Free() || account.costsAdmitted) {
		return nil
	}
	lease, gateErr := g.server.ReserveRetainedPageRoute(ctx, g.x, g.authority, entry.Route, entry.Admission, account.admitted, overall, &g.costChecked)
	if gateErr != nil {
		return gateErr
	}
	switch {
	case lease != nil && account.lease != nil:
		account.lease.Join(lease)
	case lease != nil:
		account.lease = lease
	}
	account.admitted = true
	account.costsAdmitted = account.costsAdmitted || !entry.Admission.Free()
	return nil
}

func (g *RetainedPageLedger) Answered(slug string, exchange *kernel.PinnedExchange) {
	g.route(slug).lastRead = exchange
}

func (g *RetainedPageLedger) Spent(slug string, cost RetainedReadCost) {
	account := g.route(slug)
	account.actual, account.actualCharge = account.actual.Add(cost.bound), account.actualCharge.Add(cost.charge)
}

type RetainedListEntry struct {
	Resource  *resources.Resource
	Pin       *kernel.Pin
	Route     *routing.Route
	Admission kernel.RetainedAdmissionPlan
}

// A continuation candidate has no effect on the caller's page admission until
// it is actually read. Refills can acquire cost admission before a paid read.
func retainedPageFree(entries []RetainedListEntry, limit int) bool {
	for _, entry := range entries[:min(len(entries), limit)] {
		if !entry.Admission.Free() {
			return false
		}
	}
	return true
}

func (s *Service) ReserveRetainedPage(ctx context.Context, x *kernel.Call, key authority.Authority, entries []RetainedListEntry, limit int, ttl time.Duration) (*RetainedPageLedger, *fault.Error) {
	free := retainedPageFree(entries, limit)
	ledger := &RetainedPageLedger{server: s.kernel, x: x, authority: key, callerCosts: !free, routes: map[string]*retainedRouteAccount{}}
	if len(entries) == 0 {
		return ledger, nil
	}
	return ledger, s.kernel.ReserveRetainedPageKey(ctx, x, key, free, ttl)
}
