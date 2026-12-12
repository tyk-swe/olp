package kernel

import (
	"context"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type RetainedListEntry struct {
	Resource  *resources.Resource
	Pin       *Pin
	Route     *routing.Route
	Admission pinned.AdmissionPlan
}

type RetainedPage struct {
	*pinned.Page
	server *Retained
	call   *Run
}

func (s *Retained) ReserveRetainedPage(ctx context.Context, x *Run, key authority.Authority, entries []RetainedListEntry, limit int, ttl time.Duration) (*RetainedPage, *fault.Error) {
	page := pinned.NewPage(s.Admission, key.WithRequestContext(x.Caller.attribution, key.EndUserDigest), x.Identity.clientSurface(), x.Identity.accountingID())
	ledger := &RetainedPage{Page: page, server: s, call: x}
	if len(entries) == 0 {
		return ledger, nil
	}
	paid := slices.ContainsFunc(entries[:min(len(entries), limit)], func(entry RetainedListEntry) bool { return !entry.Admission.Free })
	lease, err := page.Reserve(ctx, paid, x.Input.estimate, ttl)
	x.Accounting.lease = lease
	return ledger, err
}

func (g *RetainedPage) Admit(ctx context.Context, entry RetainedListEntry, overall time.Duration) (quota.Bounds, *fault.Error) {
	s, x, p, route := g.server, g.call, entry.Pin, entry.Route
	x.Bindings.bindRetainedAdmission(p, entry.Admission)
	x.Plan.Leg.Route = route
	if err := g.AdmitRoute(ctx, route.Slug, entry.Admission, x.CallerCostExempt(), overall, x.Accounting.JoinLease); err != nil {
		return quota.Bounds{}, err
	}
	bounds, err := s.reserveRetainedCost(ctx, x, p, route)
	if err != nil {
		return quota.Bounds{}, err
	}
	if err := g.Grow(ctx, route, bounds); err != nil {
		return quota.Bounds{}, err
	}
	if err := s.GateRetainedSlot(ctx, x, p, route); err != nil {
		return quota.Bounds{}, err
	}
	return bounds, nil
}
