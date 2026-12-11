package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Server) pinAccess(x *Call, key *keyauthority.Authority) pinned.Access {
	return pinned.Access{
		Current: x.request.release.Snapshot(), Snapshot: x.Snapshot(), Authority: key,
		CheckFidelity: s.CheckRouteFidelity, Content: x.GuardrailSurfaceGate, CheckBody: x.CheckBody,
		Network: func(ctx context.Context, provider *routing.Provider) bool {
			_, err := s.providerNetworkSecret(ctx, x.request.release, provider)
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

func (s *Server) ResolveResource(ctx context.Context, x *Call, authority keyauthority.Authority, res *resources.Resource, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.Resolve(ctx, s.pinAccess(x, &authority), res, operation, use))
}

func (s *Server) AdmitStoredResponse(ctx context.Context, x *Call, authority keyauthority.Authority, res *resources.Resource, contract *refs.StoredResponseContract, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.StoredResponse(ctx, s.pinAccess(x, &authority), res, contract, use))
}

func (s *Server) AdmitDurable(ctx context.Context, x *Call, authority keyauthority.Authority, r *resources.Resource, doc *refs.DurableDocument, operation string, use pinned.RetainedUse) (*Pin, *routing.Route, *fault.Error) {
	return resolvedPin(s.Pins.Durable(ctx, s.pinAccess(x, &authority), r, doc, operation, use))
}

func (s *Server) currentView() *routing.View {
	if s.deps.Runtime == nil {
		return nil
	}
	if rel := s.deps.Runtime.Release(); rel != nil {
		return rel.Snapshot()
	}
	return nil
}

func (s *Server) UnboundedPinLimits(authority keyauthority.Authority, p *Pin, route *routing.Route) *fault.Error {
	return p.UnboundedLimits(authority, route, s.currentView())
}
