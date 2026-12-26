package kernel

import (
	"context"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
	"net/http"
	"slices"
	"time"
)

type Bindings struct {
	retained          pinned.Operation
	retainedAdmission *pinned.AdmissionPlan
	retainedOperation string
	PinnedHeaders     http.Header
	PinnedBinary      bool
	serving           *oif.ServingIdentity
	servingSlot       string
	servingBinding    string
	pin               *resources.Resource
	pinnedSlot        *routing.Slot
	providerState     bool
	pinned            []*PinnedExchange
}

type Retained struct {
	Admission *quota.Admission
	Egress    *egress.Policy
	Now       func() time.Time
	Pins      *pinned.Service
	Runtime   Runtime
	plan      *Planner
	settle    *Settlement
	services  *Services
	executor  *Executor
	health    *health.Coordinator
}

func (s *Retained) pinAccess(x *Run, key *authority.Authority) pinned.Access {
	return pinned.Access{
		Current: x.Identity.release.Snapshot(), Snapshot: x.Snapshot(), Authority: key,
		CheckFidelity: s.plan.CheckRouteFidelity, Content: x.GuardrailSurfaceGate, CheckBody: x.CheckBody,
		Network: func(ctx context.Context, provider *routing.Provider) bool {
			_, err := s.services.providerNetworkSecret(ctx, x.Identity.release, provider)
			return err == nil
		},
	}
}

func resolvedPin(resolved *pinned.Resolution, err *fault.Error) (*Pin, *routing.Route, *fault.Error) {
	if err != nil {
		return nil, nil, err
	}
	return &Pin{Binding: resolved.Binding}, resolved.Route, nil
}

func (s *Retained) ResolvePinsBatch(ctx context.Context, requests []resources.ResolveRequest) ([]resources.ResolveResult, *fault.Error) {
	return s.Pins.ResolvePinsBatch(ctx, requests)
}

type ResolvedResource struct {
	Pin   *Pin
	Route *routing.Route
	Err   *fault.Error
}

func (s *Retained) ResolveResource(ctx context.Context, x *Run, authority authority.Authority, res *resources.Resource, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.Resolve(ctx, s.pinAccess(x, &authority), res, operation, use))
}

func (s *Retained) ResolveResourceWithPin(ctx context.Context, x *Run, authority authority.Authority, res *resources.Resource, result resources.ResolveResult, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.ResolveWithPin(ctx, s.pinAccess(x, &authority), res, result, operation, use))
}

func (s *Retained) ResolveResources(ctx context.Context, x *Run, authority authority.Authority, items []*resources.Resource, operation string, use pinned.RetainedUse) ([]ResolvedResource, *fault.Error) {
	if len(items) == 0 {
		return nil, nil
	}
	batch, err := s.Pins.ResolveBatch(ctx, s.pinAccess(x, &authority), items, operation, use)
	if err != nil {
		return nil, err
	}
	out := make([]ResolvedResource, len(batch))
	for i, item := range batch {
		pin, route, resolveErr := resolvedPin(item.Resolution, item.Err)
		out[i] = ResolvedResource{Pin: pin, Route: route, Err: resolveErr}
	}
	return out, nil
}

func (s *Retained) AdmitStoredResponse(ctx context.Context, x *Run, authority authority.Authority, res *resources.Resource, contract *refs.StoredResponseContract, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.StoredResponse(ctx, s.pinAccess(x, &authority), res, contract, use))
}

func (s *Retained) AdmitDurable(ctx context.Context, x *Run, authority authority.Authority, r *resources.Resource, doc *refs.DurableDocument, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.Durable(ctx, s.pinAccess(x, &authority), r, doc, operation, use))
}

func (s *Retained) AdmitDurableWithPin(ctx context.Context, x *Run, authority authority.Authority, r *resources.Resource, doc *refs.DurableDocument, result resources.ResolveResult, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.DurableWithPin(ctx, s.pinAccess(x, &authority), r, doc, result, operation, use))
}

func (s *Services) currentView() *routing.View {
	if s.Runtime == nil {
		return nil
	}
	if rel := s.Runtime.Release(); rel != nil {
		return rel.Snapshot()
	}
	return nil
}

func (s *Services) UnboundedPinLimits(authority authority.Authority, p *Pin, route *routing.Route) *fault.Error {
	return p.UnboundedLimits(authority, route, s.currentView())
}

func (s *Retained) GateRetainedSlot(ctx context.Context, x *Run, p *Pin, route *routing.Route) *fault.Error {
	return s.gateRetainedSlot(ctx, x, p, route, x.Bindings.freeRetainedControl())
}

func (s *Retained) gateRetainedSlot(ctx context.Context, x *Run, p *Pin, route *routing.Route, freeControl bool) *fault.Error {
	if p.Hold != nil {
		return nil
	}
	if route == nil {
		return quota.LimitsUnavailable()
	}
	// Bound work crosses the same spend-cap boundary as a fresh attempt:
	// gateSlot alone would reserve token quota but never the route,
	// provider, or credential-slot spend caps pinned on the attempt.
	// Spend caps are evaluated against the attempt's route, which some
	// collection handlers carry only as this argument.
	provider, slot := p.Supply(freeControl)
	gate := s.executor.gateAttemptForRoute(ctx, x, p.Attempt, route, provider, slot, quota.CombinedDemand(max(quota.ResourceEstimate, x.Input.estimate)), s.Now().Add(time.Duration(route.OverallTimeout)*time.Millisecond), freeControl)
	if gate.verdict != gateAdmitted {
		return gateError(gate)
	}
	p.Hold = gate.hold
	return nil
}

func (s *Retained) RetainedControlPolicy(x *Run, p *Pin, route *routing.Route) *fault.Error {
	pricing := s.retainedPricing(x)
	return p.ControlPolicy(pricing, x.AttemptCardRevisionForRoute(p.Provider.ID, route, x.Identity.startedAt))
}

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
	p.Attempt = entry.Admission.Attempt
	joinLease := func(lease *admission.Lease) {
		x.mu.Lock()
		x.Accounting.JoinLease(lease)
		x.mu.Unlock()
	}
	if err := g.AdmitRoute(ctx, route.Slug, entry.Admission, x.CallerCostExempt(), overall, joinLease); err != nil {
		return quota.Bounds{}, err
	}
	bounds, err := s.reserveRetainedCostForEntry(ctx, x, p, route, entry.Admission)
	if err != nil {
		return quota.Bounds{}, err
	}
	if err := g.Grow(ctx, route, bounds); err != nil {
		return quota.Bounds{}, err
	}
	if err := s.gateRetainedSlot(ctx, x, p, route, entry.Admission.Free); err != nil {
		return quota.Bounds{}, err
	}
	return bounds, nil
}
