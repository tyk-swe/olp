package kernel

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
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
	health    *health.Coordinator
	settle    *Settlement
	executor  *Executor
	plan      *Planner
	services  *Services
}

func (s *Retained) pinAccess(x *Run, key *keyauthority.Authority) pinned.Access {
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

func (s *Retained) ResolveResource(ctx context.Context, x *Run, authority keyauthority.Authority, res *resources.Resource, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.Resolve(ctx, s.pinAccess(x, &authority), res, operation, use))
}

func (s *Retained) AdmitStoredResponse(ctx context.Context, x *Run, authority keyauthority.Authority, res *resources.Resource, contract *refs.StoredResponseContract, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.StoredResponse(ctx, s.pinAccess(x, &authority), res, contract, use))
}

func (s *Retained) AdmitDurable(ctx context.Context, x *Run, authority keyauthority.Authority, r *resources.Resource, doc *refs.DurableDocument, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.Durable(ctx, s.pinAccess(x, &authority), r, doc, operation, use))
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

func (s *Services) UnboundedPinLimits(authority keyauthority.Authority, p *Pin, route *routing.Route) *fault.Error {
	return p.UnboundedLimits(authority, route, s.currentView())
}
