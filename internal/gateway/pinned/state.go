package pinned

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type StateBegin func(http.ResponseWriter, *http.Request, wire.Format, bool) (*kernel.Call, authority.Authority, bool)

type ResourceTarget struct {
	Resource *resources.Resource
	Pin      *kernel.Pin
	Route    *routing.Route
	Retained bool
}

type ResourceLookup struct {
	Kind, ID, Missing, Unreadable string
}

func (s *Service) GetResource(ctx context.Context, owner string, lookup ResourceLookup) (*resources.Resource, *fault.Error) {
	resource, err := s.store.Get(ctx, lookup.Kind, owner, lookup.ID)
	if err != nil {
		return nil, lookup.Fault(err)
	}
	return resource, nil
}

func (lookup ResourceLookup) Fault(err error) *fault.Error {
	if errors.Is(err, resources.ErrNotFound) {
		return fault.NotFoundError("not_found", lookup.Missing)
	}
	return fault.ServerError(http.StatusInternalServerError, "internal_error", lookup.Unreadable)
}

func (s *Service) ResolveStateResource(ctx context.Context, x *kernel.Call, key authority.Authority, lookup ResourceLookup, surface string, use kernel.RetainedUse) (ResourceTarget, *fault.Error) {
	resource, err := s.GetResource(ctx, key.ID, lookup)
	if err != nil {
		return ResourceTarget{}, err
	}
	pin, route, err := s.kernel.ResolveResource(ctx, x, key, resource, "batch", use)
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
	resolve func(context.Context, *kernel.Call, authority.Authority) (ResourceTarget, *fault.Error),
	op func(context.Context, *kernel.Call, authority.Authority, ResourceTarget) *fault.Error,
) {
	x, key, done := begin(w, r, family, requireProviderState)
	if done {
		return
	}
	defer s.kernel.Gate.Release(r.Context())
	target, err := resolve(r.Context(), x, key)
	if err != nil {
		s.kernel.Refuse(x, w, err)
		return
	}
	s.RunResource(r.Context(), x, key, target, func(ctx context.Context) {
		if err := op(ctx, x, key, target); err != nil {
			s.kernel.Refuse(x, w, err)
		}
	}, func(err *fault.Error) {
		s.kernel.Refuse(x, w, err)
	})
}

func (s *Service) RunResource(ctx context.Context, x *kernel.Call, key authority.Authority, target ResourceTarget, op func(context.Context), refuse func(*fault.Error)) {
	x.Route = target.Route
	ctx, cancel := s.kernel.StateDeadline(ctx, target.Route)
	defer cancel()
	if target.Retained {
		defer s.kernel.SettlePinnedAdmission(ctx, x, target.Pin)
		if err := s.kernel.AdmitRetainedRequest(ctx, x, key, target.Pin, target.Route, false); err != nil {
			refuse(err)
			return
		}
	} else {
		defer s.kernel.ResourceSettle(ctx, x, target.Pin)
		if err := s.kernel.ReserveStateAndSlot(ctx, x, key, target.Pin, target.Route); err != nil {
			refuse(err)
			return
		}
	}
	op(ctx)
}

func (s *Service) TombstoneNotFound(ctx context.Context, id string, missing, writeFailure *fault.Error) *fault.Error {
	if err := s.store.Tombstone(ctx, id); err != nil && writeFailure != nil {
		return writeFailure
	}
	return missing
}

func (s *Service) ReconcileNotFound(ctx context.Context, id string, missing, writeFailure *fault.Error) *fault.Error {
	commit, cancel := refs.CommitContext(ctx)
	defer cancel()
	return s.TombstoneNotFound(commit, id, missing, writeFailure)
}

type StateRouteWording struct {
	MissingRoute string
	StrictRoute  string
}

func (s *Service) NativeStateRoute(x *kernel.Call, authority authority.Authority, r *http.Request, requested string, wording StateRouteWording) (*routing.Route, *fault.Error) {
	slug := cmp.Or(strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader)), requested)
	if slug == "" {
		return nil, fault.InvalidRequest("missing_required_parameter", wording.MissingRoute, nil)
	}
	route, ok := x.Snapshot().FindRoute(slug)
	if !ok {
		return nil, fault.ModelNotFound(slug)
	}
	x.Route = &route
	if !authority.Allows("inference", route.Slug, route.ProjectID, s.kernel.Now()) {
		return nil, fault.PermissionError("route_forbidden", "This API key is not allowed to use the model `"+route.Slug+"`.")
	}
	if !slices.Contains(route.Operations, "batch") {
		return nil, fault.InvalidRequest("invalid_request", "The model `"+route.Slug+"` does not allow batch operations.", nil)
	}
	if x.Strict() {
		return nil, kernel.PolicyUnavailable("target_capability", wording.StrictRoute)
	}
	if e := x.GuardrailSurfaceGate(&route); e != nil {
		return nil, e
	}
	return &route, nil
}

func (s *Service) NativeStatePin(ctx context.Context, x *kernel.Call, route *routing.Route, surface string) (*kernel.Pin, *fault.Error) {
	return s.kernel.SelectPinSurface(ctx, x, route, "batch", surface, "unary", func(p *routing.Provider, model string) bool {
		return supportsBatch(p, model, surface)
	})
}

func supportsBatch(provider *routing.Provider, model, surface string) bool {
	return provider.Connector().Supports("batch", surface, "unary") && provider.Supports(model, "batch", surface, "unary")
}
