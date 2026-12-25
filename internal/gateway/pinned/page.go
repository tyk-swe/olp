package pinned

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
)

type Page struct {
	mu           sync.Mutex
	callerCostMu sync.Mutex
	admission    *quota.Admission
	key          authority.Authority
	surface      string
	requestID    string
	callerCosts  atomic.Bool
	costChecked  atomic.Bool
	routes       map[string]*routeAccount
}

type routeAccount struct {
	mu                      sync.Mutex
	lease                   *admission.Lease
	admitted, costsAdmitted bool
	reserved, actual        quota.Bounds
	lastRead                func() *events.AttemptFact
}

func NewPage(admission *quota.Admission, key authority.Authority, surface, requestID string) *Page {
	return &Page{admission: admission, key: key, surface: surface, requestID: requestID, routes: map[string]*routeAccount{}}
}

func (p *Page) Reserve(ctx context.Context, paid bool, estimate int64, ttl time.Duration) (*admission.Lease, *fault.Error) {
	p.callerCostMu.Lock()
	p.callerCosts.Store(paid)
	p.callerCostMu.Unlock()
	req := quota.KeyRequest{Surface: p.surface, Tokens: max(quota.ResourceEstimate, estimate), TTL: ttl}
	if !paid {
		req.Exclude = authority.Tokens | authority.Budgets
	}
	return p.admission.ReserveKey(ctx, p.key.LimitsFor(""), req)
}

func (p *Page) AdmitRoute(ctx context.Context, slug string, plan AdmissionPlan, exempt bool, ttl time.Duration, join func(*admission.Lease)) *fault.Error {
	if !plan.Free && !p.callerCosts.Load() {
		if err := p.admitCallerCosts(ctx, ttl, join); err != nil {
			return err
		}
	}
	account := p.route(slug)
	account.mu.Lock()
	defer account.mu.Unlock()
	if account.admitted && (plan.Free || account.costsAdmitted) {
		return nil
	}
	key := plan.Authority(p.key, exempt)
	if account.admitted {
		key = key.WithoutLimits(authority.Requests | authority.Concurrency | authority.Tokens)
	}
	costChecked := p.costChecked.Load()
	lease, err := p.admission.ReserveRouteRead(ctx, key.LimitsFor(slug), ttl, &costChecked)
	if costChecked && (err == nil || err.Code != "cost_accounting_incomplete") {
		p.costChecked.Store(true)
	}
	if err != nil {
		return err
	}
	if account.lease == nil {
		account.lease = lease
	} else {
		account.lease.Join(lease)
	}
	account.admitted = true
	account.costsAdmitted = account.costsAdmitted || !plan.Free
	return nil
}

func (p *Page) admitCallerCosts(ctx context.Context, ttl time.Duration, join func(*admission.Lease)) *fault.Error {
	p.callerCostMu.Lock()
	defer p.callerCostMu.Unlock()
	if p.callerCosts.Load() {
		return nil
	}
	lease, err := p.admission.ReserveKey(ctx, p.key.LimitsFor(""), quota.KeyRequest{
		Exclude: authority.Requests | authority.Concurrency | authority.Tokens,
		Surface: p.surface,
		Tokens:  quota.ResourceEstimate,
		TTL:     ttl,
	})
	if err != nil {
		return err
	}
	if join != nil {
		join(lease)
	}
	p.callerCosts.Store(true)
	return nil
}

func (p *Page) route(slug string) *routeAccount {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.routes == nil {
		p.routes = map[string]*routeAccount{}
	}
	if account := p.routes[slug]; account != nil {
		return account
	}
	account := &routeAccount{}
	p.routes[slug] = account
	return account
}

func (p *Page) Grow(ctx context.Context, route *routing.Route, bounds quota.Bounds) *fault.Error {
	if bounds.Cost.IsZero() && bounds.Charge.IsZero() {
		return nil
	}
	account := p.route(route.Slug)
	account.mu.Lock()
	defer account.mu.Unlock()
	if account.lease == nil {
		return nil
	}
	total := account.reserved.Add(bounds)
	if err := p.admission.GrowCost(ctx, account.lease, total.Reservation(p.requestID), time.Duration(route.OverallTimeout)*time.Millisecond); err != nil {
		return err
	}
	account.reserved = total
	return nil
}

func (p *Page) Answered(slug string, read func() *events.AttemptFact) {
	account := p.route(slug)
	account.mu.Lock()
	account.lastRead = read
	account.mu.Unlock()
}

func (p *Page) Spent(slug string, cost quota.Bounds) {
	account := p.route(slug)
	account.mu.Lock()
	account.actual = account.actual.Add(cost)
	account.mu.Unlock()
}

func (p *Page) Settle(ctx context.Context) {
	p.mu.Lock()
	routes := p.routes
	p.routes = nil
	p.mu.Unlock()
	if len(routes) == 0 {
		return
	}
	var dispatched, undispatched []*admission.Lease
	for _, account := range routes {
		account.mu.Lock()
		lease := account.lease
		read := account.lastRead
		actual := account.actual
		account.lease = nil
		account.mu.Unlock()
		if lease == nil {
			continue
		}
		if read != nil {
			if !read().BillingUncertain {
				lease.SetActualCost(actual.Cost.String(), actual.Charge.String())
			}
			dispatched = append(dispatched, lease)
		} else {
			undispatched = append(undispatched, lease)
		}
	}
	zero := int64(0)
	log := p.admission.Logger()
	if len(dispatched) > 0 {
		quota.SettleKeys(ctx, true, &zero, log, dispatched...)
	}
	if len(undispatched) > 0 {
		quota.SettleKeys(ctx, false, &zero, log, undispatched...)
	}
}
