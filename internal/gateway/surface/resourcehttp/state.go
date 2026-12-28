package resourcehttp

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type StateBegin func(http.ResponseWriter, *http.Request, wire.Format, bool) (*kernel.Run, authority.Authority, bool)

type ResourceTarget struct {
	Resource *resources.Resource
	Pin      *kernel.Pin
	Route    *routing.Route
	Retained bool
}

func (s *Service) ResolveStateResource(ctx context.Context, x *kernel.Run, key authority.Authority, lookup pinned.ResourceLookup, surface string, use pinned.RetainedUse) (ResourceTarget, *fault.Error) {
	resource, err := s.GetResource(ctx, key.ID, lookup)
	if err != nil {
		return ResourceTarget{}, err
	}
	pin, route, err := s.kernel.Retained.ResolveResource(ctx, x, key, resource, "batch", use)
	if err != nil {
		return ResourceTarget{}, err
	}
	if !supportsBatch(&pin.Provider, pin.Model, surface) {
		return ResourceTarget{}, fault.NotFoundError("not_found", lookup.Missing)
	}
	return ResourceTarget{Resource: resource, Pin: pin, Route: route}, nil
}

func (s *Service) ServeResource(
	w http.ResponseWriter, r *http.Request, family wire.Format, requireProviderState bool, begin StateBegin,
	resolve func(context.Context, *kernel.Run, authority.Authority) (ResourceTarget, *fault.Error),
	op func(context.Context, *kernel.Run, authority.Authority, ResourceTarget) *fault.Error,
) {
	x, key, admitted := begin(w, r, family, requireProviderState)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	target, err := resolve(r.Context(), x, key)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	s.RunResource(r.Context(), x, key, target, func(ctx context.Context) {
		if err := op(ctx, x, key, target); err != nil {
			s.kernel.Entry.Refuse(x, w, err)
		}
	}, func(err *fault.Error) {
		s.kernel.Entry.Refuse(x, w, err)
	})
}

func (s *Service) RunResource(ctx context.Context, x *kernel.Run, key authority.Authority, target ResourceTarget, op func(context.Context), refuse func(*fault.Error)) {
	x.Plan.Leg.Route = target.Route
	ctx, cancel := s.kernel.Retained.StateDeadline(ctx, target.Route)
	defer cancel()
	if target.Retained {
		defer s.kernel.Settle.SettlePinnedAdmission(ctx, x, target.Pin)
		if err := s.kernel.Retained.AdmitRetainedRequest(ctx, x, key, target.Pin, target.Route, false); err != nil {
			refuse(err)
			return
		}
	} else {
		defer s.kernel.Settle.ResourceSettle(ctx, x, target.Pin)
		if err := s.kernel.Retained.ReserveStateAndSlot(ctx, x, key, target.Pin, target.Route); err != nil {
			refuse(err)
			return
		}
	}
	op(ctx)
}

type StateExec struct {
	Run        *kernel.Run
	Writer     http.ResponseWriter
	Authority  authority.Authority
	Route      *routing.Route
	Pin        *kernel.Pin
	SelectPin  func(context.Context) (*kernel.Pin, *fault.Error)
	Before     func() *fault.Error
	Limits     func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
	Guardrails bool
	StateOnly  bool
	Refuse     func(*fault.Error)
}

func (s *Service) RunState(ctx context.Context, exec StateExec, op func(context.Context) *fault.Error) {
	refuse := exec.Refuse
	if refuse == nil {
		refuse = func(err *fault.Error) { s.kernel.Entry.Refuse(exec.Run, exec.Writer, err) }
	}
	ctx, cancel := s.kernel.Retained.StateDeadline(ctx, exec.Route)
	defer cancel()
	pin := exec.Pin
	if exec.SelectPin != nil {
		var err *fault.Error
		if pin, err = exec.SelectPin(ctx); err != nil {
			refuse(err)
			return
		}
	}
	defer s.kernel.Settle.ResourceSettle(ctx, exec.Run, pin)
	var err *fault.Error
	if exec.Before != nil {
		err = exec.Before()
	}
	if err == nil && exec.Limits != nil {
		err = exec.Limits(exec.Run.AdmissionAuthority(exec.Authority), pin, exec.Route)
	}
	if err == nil && exec.Guardrails {
		err = exec.Run.GuardrailSurfaceGate(exec.Route)
	}
	if err == nil && exec.StateOnly {
		err = s.kernel.Retained.ReserveState(ctx, exec.Run, exec.Authority, time.Duration(exec.Route.OverallTimeout)*time.Millisecond)
	} else if err == nil {
		err = s.kernel.Retained.ReserveStateAndSlot(ctx, exec.Run, exec.Authority, pin, exec.Route)
	}
	if err == nil {
		err = op(ctx)
	}
	if err != nil {
		refuse(err)
	}
}

type StateRouteWording struct {
	MissingRoute string
	StrictRoute  string
}

func (s *Service) NativeStateRoute(x *kernel.Run, authority authority.Authority, r *http.Request, requested string, wording StateRouteWording) (*routing.Route, *fault.Error) {
	slug := cmp.Or(strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader)), requested)
	if slug == "" {
		return nil, fault.InvalidRequest("missing_required_parameter", wording.MissingRoute, nil)
	}
	route, suffix, ok := x.Snapshot().ResolveBoundRoute(slug)
	if !ok {
		return nil, fault.ModelNotFound(slug)
	}
	x.Plan.Leg.BindRoute(&route, suffix)
	if !authority.Allows("inference", route.Slug, route.ProjectID, s.kernel.Entry.Now()) {
		return nil, fault.PermissionError("route_forbidden", "This API key is not allowed to use the model `"+route.Slug+"`.")
	}
	if !slices.Contains(route.Operations, "batch") {
		return nil, fault.InvalidRequest("invalid_request", "The model `"+route.Slug+"` does not allow batch operations.", nil)
	}
	if x.Plan.Strict() {
		return nil, fault.PolicyUnavailable("target_capability", wording.StrictRoute)
	}
	if e := x.GuardrailSurfaceGate(&route); e != nil {
		return nil, e
	}
	return &route, nil
}

func (s *Service) NativeStatePin(ctx context.Context, x *kernel.Run, route *routing.Route, surface string) (*kernel.Pin, *fault.Error) {
	return s.kernel.Retained.SelectPinSurface(ctx, x, route, "batch", surface, "unary", func(p *routing.Provider, model string) bool {
		return supportsBatch(p, model, surface)
	})
}

func supportsBatch(provider *routing.Provider, model, surface string) bool {
	return provider.Connector().Supports("batch", surface, "unary") && provider.Supports(model, "batch", surface, "unary")
}
