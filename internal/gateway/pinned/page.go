package pinned

import (
	"context"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
)

type Page struct {
	mu                       sync.Mutex
	admission                *quota.Admission
	key                      authority.Authority
	surface, requestID       string
	callerCosts, costChecked bool
	routes                   map[string]*routeAccount
}

type routeAccount struct {
	lease                   *admission.Lease
	admitted, costsAdmitted bool
	reserved, actual        quota.Bounds
	lastRead                func() *events.AttemptFact
}

func NewPage(admission *quota.Admission, key authority.Authority, surface, requestID string) *Page {
	return &Page{admission: admission, key: key, surface: surface, requestID: requestID, routes: map[string]*routeAccount{}}
}

func (p *Page) Reserve(ctx context.Context, paid bool, estimate int64, ttl time.Duration) (*admission.Lease, *fault.Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.callerCosts = paid
	req := quota.KeyRequest{Surface: p.surface, Tokens: max(quota.ResourceEstimate, estimate), TTL: ttl}
	if !paid {
		req.Exclude = authority.Tokens | authority.Budgets
	}
	return p.admission.ReserveKey(ctx, p.key.LimitsFor(""), req)
}

func (p *Page) AdmitRoute(ctx context.Context, slug string, plan AdmissionPlan, exempt bool, ttl time.Duration, join func(*admission.Lease)) *fault.Error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !plan.Free && !p.callerCosts {
		lease, err := p.admission.ReserveKey(ctx, p.key.LimitsFor(""), quota.KeyRequest{Exclude: authority.Requests | authority.Concurrency | authority.Tokens, Surface: p.surface, Tokens: quota.ResourceEstimate, TTL: ttl})
		if err != nil {
			return err
		}
		join(lease)
		p.callerCosts = true
	}
	account := p.route(slug)
	if account.admitted && (plan.Free || account.costsAdmitted) {
		return nil
	}
	key := plan.Authority(p.key, exempt)
	if account.admitted {
		key = key.WithoutLimits(authority.Requests | authority.Concurrency | authority.Tokens)
	}
	lease, err := p.admission.ReserveRouteRead(ctx, key.LimitsFor(slug), ttl, &p.costChecked)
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

func (p *Page) route(slug string) *routeAccount {
	if account := p.routes[slug]; account != nil {
		return account
	}
	account := &routeAccount{}
	p.routes[slug] = account
	return account
}

func (p *Page) Grow(ctx context.Context, route *routing.Route, bounds quota.Bounds) *fault.Error {
	p.mu.Lock()
	defer p.mu.Unlock()
	account := p.route(route.Slug)
	if account.lease == nil || bounds.Cost.IsZero() && bounds.Charge.IsZero() {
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
	p.mu.Lock()
	defer p.mu.Unlock()
	p.route(slug).lastRead = read
}

func (p *Page) Spent(slug string, cost quota.Bounds) {
	p.mu.Lock()
	defer p.mu.Unlock()
	account := p.route(slug)
	account.actual = account.actual.Add(cost)
}

func (p *Page) Settle(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	zero := int64(0)
	for _, account := range p.routes {
		if account.lease == nil {
			continue
		}
		read := account.lastRead
		if read != nil && !read().BillingUncertain {
			account.lease.SetActualCost(account.actual.Cost.String(), account.actual.Charge.String())
		}
		quota.SettleKey(ctx, account.lease, read != nil, &zero, p.admission.Logger())
	}
	p.routes = nil
}
