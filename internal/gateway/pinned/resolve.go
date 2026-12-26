package pinned

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type Access struct {
	Current       *routing.View
	Snapshot      *routing.View
	Authority     *keyauthority.Authority
	CheckFidelity func(context.Context, *routing.Route) *fault.Error
	Content       func(*routing.Route) *fault.Error
	CheckBody     func(*routing.Route) *fault.Error
	Network       func(context.Context, *routing.Provider) bool
}

type Resolution struct {
	Binding Binding
	Route   *routing.Route
}

// retainedUse is what a request does with a retained resource.
type RetainedUse int

const (
	// retainedHousekeeping lists, deletes or cancels a retained resource.
	RetainedHousekeeping RetainedUse = iota
	// retainedRetrieval reads a retained resource or its content.
	RetainedRetrieval
	// retainedNewWork starts provider work from a retained resource.
	RetainedNewWork
)

// RetainedContract serves a retained resource only under the contract it was
// created with. A strict resource is refused once its route is transformed,
// and a transformed one cannot start new work once its route is strict. The
// owner can always list, delete or cancel, so provider-held data can be
// removed and running upstream work stopped whatever the route promises now.
func RetainedContract(strict bool, current routing.RouteFidelity, use RetainedUse) *fault.Error {
	switch {
	case use == RetainedHousekeeping:
		return nil
	case strict && !current.Strict():
		return fault.ServerError(http.StatusConflict, "provider_resource_unavailable",
			"This strict resource is unavailable because its route is now transformed.")
	case !strict && current.Strict() && use == RetainedNewWork:
		return fault.ServerError(http.StatusConflict, "provider_resource_unavailable",
			"This resource was created under a transformed route and cannot start work now that the route is strict.")
	}
	return nil
}

// strictResourceKind reports whether a resource kind holds a strict contract.
// Gemini Interactions keep one kind under either fidelity, so their kind says
// nothing about the contract (known is false).
func strictResourceKind(kind string) (strict, known bool) {
	switch kind {
	case resources.KindStrictResponse, resources.KindStrictFile, resources.KindStrictBatch, resources.KindContinuation, "agent_resource":
		return true, true
	case resources.KindResponse, resources.KindFile, resources.KindBatch,
		resources.KindAnthropicFile, resources.KindAnthropicBatch, resources.KindGeminiUpload,
		resources.KindGeminiFile, resources.KindGeminiBatch, resources.KindCloudBatch:
		return false, true
	}
	return false, false
}

func retainedResourceContract(res *resources.Resource, original, current routing.RouteFidelity, use RetainedUse) *fault.Error {
	if res.Kind == resources.KindFile && RetainedFileOperation(res) != "batch" {
		return RetainedContract(original.Strict(), current, use)
	}
	if strict, known := strictResourceKind(res.Kind); known {
		return RetainedContract(strict, current, use)
	}
	switch res.Kind {
	case resources.KindInteraction, "conversation", "vector_store", "context_cache":
		// These kinds share a name under either fidelity. Their creation
		// route supplies the contract before a historical pin is restored.
		return RetainedContract(original.Strict(), current, use)
	}
	return nil
}

func (req Access) retainedContentGate(resource *resources.Resource, route *routing.Route, use RetainedUse) *fault.Error {
	if use == RetainedRetrieval {
		switch resource.Kind {
		case resources.KindAnthropicFile, resources.KindAnthropicBatch, resources.KindGeminiFile, resources.KindGeminiBatch:
			return req.Content(route)
		case resources.KindFile:
			if adapter, err := batch.ResourceAdapter(resource); err != nil || RetainedFileOperation(resource) != "batch" || adapter.Managed() {
				return req.Content(route)
			}
		case resources.KindBatch:
			if adapter, err := batch.ResourceAdapter(resource); err != nil || adapter.Managed() {
				return req.Content(route)
			}
		}
	}
	return nil
}

func (s *Service) ResolvePinsBatch(ctx context.Context, requests []resources.ResolveRequest) ([]resources.ResolveResult, *fault.Error) {
	if len(requests) == 0 {
		return nil, nil
	}
	if s.resolver == nil || s.store == nil {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is not configured on this installation.")
	}
	resolved, err := s.resolver.ResolveBatch(ctx, requests)
	if err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored target could not be rebuilt.")
	}
	return resolved, nil
}

type BatchResolution struct {
	Resolution *Resolution
	Err        *fault.Error
}

func (s *Service) Resolve(ctx context.Context, req Access, res *resources.Resource, operation string, use RetainedUse) (*Resolution, *fault.Error) {
	if s.resolver == nil || s.store == nil {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is not configured on this installation.")
	}
	resolved, err := s.resolver.ResolveCurrent(ctx, res, operation)
	return s.ResolveWithPin(ctx, req, res, resources.ResolveResult{Pin: resolved, Err: err}, operation, use)
}

func (s *Service) ResolveBatch(ctx context.Context, req Access, items []*resources.Resource, operation string, use RetainedUse) ([]BatchResolution, *fault.Error) {
	requests := make([]resources.ResolveRequest, len(items))
	for i, res := range items {
		requests[i] = resources.ResolveRequest{Resource: res, Operation: operation}
	}
	resolved, err := s.ResolvePinsBatch(ctx, requests)
	if err != nil {
		return nil, err
	}
	out := make([]BatchResolution, len(items))
	for i, res := range items {
		r, resolveErr := s.ResolveWithPin(ctx, req, res, resolved[i], operation, use)
		out[i] = BatchResolution{Resolution: r, Err: resolveErr}
	}
	return out, nil
}

func (s *Service) ResolveWithPin(ctx context.Context, req Access, res *resources.Resource, result resources.ResolveResult, operation string, use RetainedUse) (*Resolution, *fault.Error) {
	resolved, err := result.Pin, result.Err
	if errors.Is(err, resources.ErrUnavailable) || errors.Is(err, resources.ErrNoRows) {
		return nil, PinUnavailable()
	}
	if err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored target could not be rebuilt.")
	}
	route := &resolved.Route
	if !req.Authority.Allows("inference", route.Slug, route.ProjectID, s.now()) {
		return nil, fault.NotFoundError("not_found", "No "+res.Kind+" with this identifier exists for this key.")
	}
	if current, published := req.Current.FindRoute(res.RouteSlug); published {
		if use != RetainedHousekeeping {
			if e := req.CheckFidelity(ctx, &current); e != nil {
				return nil, e
			}
		}
		if e := retainedResourceContract(res, route.Fidelity, current.Fidelity, use); e != nil {
			return nil, e
		}
	}
	if e := req.retainedContentGate(res, route, use); e != nil {
		return nil, e
	}
	if e := req.CheckBody(route); e != nil {
		return nil, e
	}
	if resolved.Target.ProviderModel != refs.ResourceModel(res) {
		return nil, PinUnavailable()
	}
	if use != RetainedNewWork {
		return resolution(resolved), nil
	}
	restricted, refusal := restrictRetainedWork(req.Current, req.Authority.ID, resolved, operation)
	if refusal != nil {
		return nil, refusal
	}
	if failure := req.CheckBody(&restricted.Route); failure != nil {
		return nil, failure
	}
	return resolution(restricted), nil
}

func resolution(resolved resources.ResolvedPin) *Resolution {
	provider, target := resolved.Invocation.Provider, resolved.Target
	attempt := routing.Attempt{
		TargetID:           target.ID,
		ProviderID:         provider.ID,
		ProviderRevisionID: provider.RevisionID,
		ProviderKind:       string(provider.Kind),
		UpstreamModel:      target.ProviderModel,
		Timeout:            time.Duration(target.Timeout) * time.Millisecond,
		VendorID:           provider.VendorID,
	}
	return &Resolution{Binding: Binding{
		Target: target, Provider: provider, Attempt: attempt, Slot: resolved.Invocation.Slot, Model: target.ProviderModel,
		PublicModel: resolved.PublicModel,
	}, Route: &resolved.Route}
}

func (s *Service) StoredResponse(ctx context.Context, req Access, res *resources.Resource, contract *refs.StoredResponseContract, use RetainedUse) (*Resolution, *fault.Error) {
	if contract != nil && !s.permitted(req.Authority, req.Current, res.RouteSlug) {
		return nil, fault.NotFoundError("not_found", "The stored response is unavailable to this key.")
	}
	resolved, err := s.Resolve(ctx, req, res, "generation", use)
	if err != nil || contract == nil {
		return resolved, err
	}
	if err := req.CheckContract(ctx, &resolved.Binding, res.RouteSlug, contract.Binding, contract.Receipt); err != nil {
		return nil, err
	}
	return resolved, nil
}

func (s *Service) Durable(ctx context.Context, req Access, res *resources.Resource, doc *refs.DurableDocument, operation string, use RetainedUse) (*Resolution, *fault.Error) {
	if doc != nil && !s.permitted(req.Authority, req.Snapshot, res.RouteSlug) {
		return nil, fault.NotFoundError("not_found", "The stored provider resource is unavailable to this key.")
	}
	resolved, err := s.Resolve(ctx, req, res, operation, use)
	return finishDurable(ctx, req, res, doc, resolved, err)
}

func (s *Service) DurableWithPin(ctx context.Context, req Access, res *resources.Resource, doc *refs.DurableDocument, result resources.ResolveResult, operation string, use RetainedUse) (*Resolution, *fault.Error) {
	if doc != nil && !s.permitted(req.Authority, req.Snapshot, res.RouteSlug) {
		return nil, fault.NotFoundError("not_found", "The stored provider resource is unavailable to this key.")
	}
	resolved, err := s.ResolveWithPin(ctx, req, res, result, operation, use)
	return finishDurable(ctx, req, res, doc, resolved, err)
}

func finishDurable(ctx context.Context, req Access, res *resources.Resource, doc *refs.DurableDocument, resolved *Resolution, err *fault.Error) (*Resolution, *fault.Error) {
	if err != nil || doc == nil {
		return resolved, err
	}
	p := &resolved.Binding
	profile, profileErr := p.Provider.Connector().Profile()
	if profileErr != nil || profile.ID != doc.Serving.ProfileID || profile.Revision != doc.Serving.ProfileRevision {
		return nil, PinUnavailable()
	}
	if err := req.checkServing(ctx, p, res.RouteSlug, doc.Binding, doc.Serving.RevisionID); err != nil {
		return nil, err
	}
	return resolved, nil
}

func (s *Service) permitted(key *keyauthority.Authority, current *routing.View, slug string) bool {
	route, ok := current.FindRoute(slug)
	return ok && key.Policy.AllowProviderState && key.Allows("inference", route.Slug, route.ProjectID, s.now())
}

func (req Access) CheckContract(ctx context.Context, p *Binding, slug, model string, receipt oif.Receipt) *fault.Error {
	if p.Provider.ProfileID != receipt.ProfileID || p.Provider.ProfileRevision != receipt.ProfileRevision {
		return PinUnavailable()
	}
	return req.checkServing(ctx, p, slug, model, receipt.Serving.RevisionID)
}

func (req Access) checkServing(ctx context.Context, p *Binding, slug, model, revision string) *fault.Error {
	if !p.Provider.Enabled || !p.Slot.Allows(p.Model, slug, req.Authority.ID) || p.Model != model || p.Provider.RevisionID != revision {
		return PinUnavailable()
	}
	if p.Provider.Network != nil && p.Provider.Network.CredentialID != "" && !req.Network(ctx, &p.Provider) {
		return PinUnavailable()
	}
	return nil
}

func (p *Binding) View(current *routing.View, historical *routing.Route, keyID, operation, surface, mode string) (*routing.View, routing.Slot, *fault.Error) {
	if p.PublicModel != "" {
		live, ok := current.LookupProvider(p.Provider.ID)
		if !ok || !live.Supports(p.Model, operation, surface, mode) {
			return nil, routing.Slot{}, PinUnavailable()
		}
	}
	if !p.Provider.Supports(p.Model, operation, surface, mode) {
		return nil, routing.Slot{}, fault.ServerError(http.StatusConflict, "provider_resource_credential_unavailable", "The provider that owns this object can no longer serve this operation.")
	}
	if retained, slot, same := current.PinnedCurrent(*historical, p.Provider, p.Target, p.Slot, keyID, surface, mode); same {
		return retained, slot, nil
	}
	route, provider := *historical, p.Provider
	route.Targets = []routing.Target{p.Target}
	provider.Slots = []routing.Slot{p.Slot}
	retained, err := current.Historical(provider, route)
	if err != nil {
		return nil, routing.Slot{}, PinUnavailable()
	}
	return retained, p.Slot, nil
}
