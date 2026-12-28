package retained

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type retainedSubmission struct {
	slug     string
	identity resources.Submission
}

type creationHooks struct {
	submission func() (retainedSubmission, *fault.Error)
	route      func(string) (*routing.Route, *fault.Error)
	binding    func(*routing.Route) (*resources.Resource, []kernel.RetainedSlotQualifier, *fault.Error)
	admit      func(*kernel.Pin, *routing.Route) (context.Context, context.CancelFunc, string, *fault.Error)
	begin      func(context.Context, *kernel.Pin, *routing.Route, retainedSubmission) (*resources.Lifecycle, *fault.Error)
	dispatch   func(context.Context, *kernel.Pin, string, *resources.Lifecycle)
}

func (s surface) runCreate(r *http.Request, x *kernel.Run, reply retainedReply, endpoint retained.Endpoint, h creationHooks) {
	if err := s.executeCreate(r, x, reply.end, endpoint, h); err != nil {
		reply.fail(err)
	}
}

func (s surface) executeCreate(r *http.Request, x *kernel.Run, end *retainedEnd, endpoint retained.Endpoint, h creationHooks) *fault.Error {
	submission, err := h.submission()
	if err != nil {
		return err
	}
	route, err := h.route(submission.slug)
	if err != nil {
		return err
	}
	bound, qualifiers, err := h.binding(route)
	if err != nil {
		return err
	}
	pin, err := s.selectCreationPin(r.Context(), x, end, route, endpoint, bound, qualifiers)
	if err != nil {
		return err
	}
	ctx, cancel, targetURL, err := h.admit(pin, route)
	if err != nil {
		return err
	}
	defer cancel()
	lifecycle, err := h.begin(ctx, pin, route, submission)
	if err != nil {
		return err
	}
	defer s.pinned.SettleFence(r.Context(), lifecycle.Close)
	h.dispatch(ctx, pin, targetURL, lifecycle)
	return nil
}

func (q retainedRequest) create() {
	if q.refCache == nil {
		q.refCache = newRequestRefCache()
	}
	var rewritten, body []byte
	var contentType string
	q.server.runCreate(q.r, q.x, q.reply, q.endpoint, creationHooks{
		submission: q.submission,
		route:      q.creationRoute,
		binding: func(route *routing.Route) (*resources.Resource, []kernel.RetainedSlotQualifier, *fault.Error) {
			bound, err := q.boundResource()
			if err != nil {
				return nil, nil, err
			}
			qualifiers, err := q.slotQualifiers(route)
			return bound, qualifiers, err
		},
		admit: func(pin *kernel.Pin, route *routing.Route) (context.Context, context.CancelFunc, string, *fault.Error) {
			var err *fault.Error
			if rewritten, contentType, err = q.rewriteCreation(pin, route); err != nil {
				return nil, nil, "", err
			}
			return q.admitAndResolveURL(pin, route, q.ancestors)
		},
		begin: func(ctx context.Context, pin *kernel.Pin, route *routing.Route, submission retainedSubmission) (*resources.Lifecycle, *fault.Error) {
			lifecycle, prepared, err := q.beginCreation(ctx, pin, route, submission, rewritten)
			body = prepared
			return lifecycle, err
		},
		dispatch: func(ctx context.Context, pin *kernel.Pin, endpoint string, lifecycle *resources.Lifecycle) {
			q.reply.end.status = q.server.dispatch(q.reply.w, q.r.WithContext(ctx), resourcehttp.RetainedDispatchRequest{
				Call: q.x, Pin: pin, Endpoint: q.endpoint, Resource: lifecycle.Resource(), Parent: q.parent, URL: endpoint, Body: body, ContentType: contentType, Lifecycle: lifecycle, Fail: q.reply.fail,
			})
		},
	})
}

func (s surface) selectCreationPin(ctx context.Context, x *kernel.Run, end *retainedEnd, route *routing.Route, e retained.Endpoint, bound *resources.Resource, qualifiers []kernel.RetainedSlotQualifier) (*kernel.Pin, *fault.Error) {
	pin, err := s.kernel.Retained.SelectBoundPinSurface(ctx, x, kernel.PinQuery{
		Route:     route,
		Operation: e.Operation,
		Surface:   e.Surface,
		Mode:      "unary",
		Demand:    kernel.ResourceDemand(x),
		Bound:     bound,
		Qualified: func(provider *routing.Provider, model string) bool {
			return provider.CredentialSource != "caller" && provider.Connector().Supports(e.Operation, e.Surface, "unary") && provider.Supports(model, e.Operation, e.Surface, "unary")
		},
		SlotQualifiers: qualifiers,
	})
	end.pin = pin
	return pin, err
}

func (s surface) checkSubmission(r *http.Request, reply retainedReply, operation, forcedSlug string, digestFn func(slug string) ([]byte, *fault.Error)) (retainedSubmission, *fault.Error) {
	slug := forcedSlug
	if slug == "" {
		slug = strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader))
	}
	if slug == "" {
		return retainedSubmission{}, fault.InvalidRequest("missing_required_parameter", "X-OLP-Route is required.", nil)
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return retainedSubmission{}, fault.InvalidRequest("missing_required_parameter", "Idempotency-Key is required for resource creation.", nil)
	}
	if len(key) > 128 {
		return retainedSubmission{}, fault.InvalidRequest("invalid_idempotency_key", "Idempotency-Key must be at most 128 bytes.", nil)
	}
	digest, err := digestFn(slug)
	if err != nil {
		return retainedSubmission{}, err
	}
	identity := resources.Submission{Operation: operation, Key: key, Digest: digest}
	return retainedSubmission{slug: slug, identity: identity}, s.unsubmitted(r.Context(), reply, identity)
}

func (s surface) admitRoute(x *kernel.Run, auth keyauthority.Authority, slug, operation string, requireStrict bool) (*routing.Route, *fault.Error) {
	candidate, suffix, ok := x.Snapshot().ResolveBoundRoute(slug)
	if !ok {
		return nil, fault.ModelNotFound(slug)
	}
	route := &candidate
	x.Plan.Leg.BindRoute(route, suffix)
	if requireStrict && !route.Fidelity.Strict() {
		return nil, fault.PolicyUnavailable("strict_route_required", "Native agent resources require a strict route.")
	}
	if !auth.Allows("inference", route.Slug, route.ProjectID, s.kernel.Entry.Now()) {
		return nil, fault.PermissionError("route_forbidden", "The API key cannot use this route.")
	}
	if !slices.Contains(route.Operations, operation) {
		return nil, fault.PolicyUnavailable("operation_unavailable", "The route does not allow this operation.")
	}
	if err := x.GuardrailSurfaceGate(route); err != nil {
		return nil, err
	}
	return route, nil
}

func singlePin(referenced []*resources.Resource) (*resources.Resource, *fault.Error) {
	if len(referenced) == 0 {
		return nil, nil
	}
	for _, candidate := range referenced[1:] {
		if !refs.SamePin(candidate, referenced[0]) {
			return nil, retainedReferenceUnavailable()
		}
	}
	return referenced[0], nil
}

func (q retainedRequest) submission() (retainedSubmission, *fault.Error) {
	forced := ""
	if q.parent != nil {
		forced = q.parent.RouteSlug
	}
	return q.server.checkSubmission(q.r, q.reply, q.endpoint.Operation, forced, func(slug string) ([]byte, *fault.Error) {
		scope := slug
		if q.parent != nil {
			scope += "\x00" + q.parent.ID
		}
		return bodyDigest(q.server.pinned, q.endpoint, scope, q.input.body, q.input.contentType)
	})
}

func (s surface) unsubmitted(ctx context.Context, reply retainedReply, submission resources.Submission) *fault.Error {
	prior, err := s.lifecycle.LookupLifecycle(ctx, reply.x.Caller.KeyID(), submission)
	if errors.Is(err, resources.ErrSubmissionConflict) {
		return retainedSubmissionConflict()
	}
	if err == nil {
		reply.x.Plan.Leg.Route = &routing.Route{Slug: prior.RouteSlug, RevisionID: prior.RouteRevisionID}
		reply.w.Header().Set("X-OLP-Resource-ID", prior.ID)
		return retainedSubmissionExists()
	}
	if !errors.Is(err, resources.ErrNotFound) {
		return fault.ServerError(503, "provider_state_unavailable", "The submission could not be read.")
	}
	return nil
}

func retainedSubmissionConflict() *fault.Error {
	return fault.ServerError(409, "idempotency_conflict", "This submission identity is already bound to another request.")
}

func retainedSubmissionExists() *fault.Error {
	return fault.ServerError(409, "submission_exists", "This submission already exists; inspect X-OLP-Resource-ID instead of recreating it.")
}

func (q retainedRequest) creationRoute(slug string) (*routing.Route, *fault.Error) {
	return q.server.admitRoute(q.x, q.authority, slug, q.endpoint.Operation, false)
}

func (q retainedRequest) boundResource() (*resources.Resource, *fault.Error) {
	if q.parent != nil || q.input.source.Root().Kind() != oif.Object {
		return q.parent, nil
	}
	referenced, err := q.server.referencedResources(q.r.Context(), q.x, q.input.source, q.endpoint, q.refCache)
	if err != nil {
		return nil, retainedReferenceUnavailable()
	}
	return singlePin(referenced)
}

func (q retainedRequest) slotQualifiers(route *routing.Route) ([]kernel.RetainedSlotQualifier, *fault.Error) {
	if q.endpoint.Operation != "eval" {
		return nil, nil
	}
	qualify, err := retainedEvalSlots(route, q.x.Caller.KeyID(), q.input.source, q.parent)
	if err != nil {
		return nil, fault.InvalidRequest("unsupported_parameter", err.Error(), nil)
	}
	return []kernel.RetainedSlotQualifier{qualify}, nil
}

func (q retainedRequest) rewriteCreation(pin *kernel.Pin, route *routing.Route) ([]byte, string, *fault.Error) {
	if q.input.source.Root().Kind() != oif.Object {
		return q.input.body, q.input.contentType, nil
	}
	rewritten, err := q.server.rewriteRetainedRequest(q.r.Context(), q.x, q.authority, pin, route, q.input.source, q.endpoint, q.refCache)
	if err != nil {
		return nil, "", retainedReferenceUnavailable()
	}
	body, contentType, err := encodeRetainedRequestBody(q.endpoint, rewritten, q.input.contentType)
	if err != nil {
		return nil, "", fault.InvalidRequest("invalid_request", "The resource upload could not be encoded.", nil)
	}
	return body, contentType, nil
}

func (q retainedRequest) beginCreation(ctx context.Context, p *kernel.Pin, route *routing.Route, submission retainedSubmission, rewritten []byte) (*resources.Lifecycle, []byte, *fault.Error) {
	s, e := q.server, q.endpoint
	fields, err := retainedInputMetadata(p, route, q.x.Caller.KeyID(), e, q.input.source, q.parent)
	if err != nil {
		return nil, nil, fault.InvalidRequest("unsupported_parameter", err.Error(), nil)
	}
	meta, _ := json.Marshal(fields)
	candidate := creationResource(e.Kind, q.x.Caller.KeyID(), p, route, meta)
	if q.parent != nil {
		candidate.ParentID = &q.parent.UUID
		candidate.RouteRevisionID = q.parent.RouteRevisionID
	}
	if err := s.prepareAccounting(q.x, p, route, candidate, e); err != nil {
		return nil, nil, err
	}
	lifecycle, beginErr := s.beginCreate(ctx, q.reply, candidate, submission.identity)
	if beginErr != nil {
		return nil, nil, beginErr
	}
	body, err := retainedCorrelationBody(e, lifecycle.Resource(), rewritten)
	if err != nil {
		return nil, nil, fault.InvalidRequest("invalid_request", "The resource correlation metadata could not be bound.", nil)
	}
	if err := lifecycle.Dispatch(ctx); err != nil {
		return nil, nil, fault.ServerError(503, "provider_state_unavailable", "The submission could not be fenced.")
	}
	return lifecycle, body, nil
}

func creationResource(kind, owner string, pin *kernel.Pin, route *routing.Route, metadata json.RawMessage) *resources.Resource {
	return &resources.Resource{
		Kind:               kind,
		APIKeyID:           owner,
		RouteSlug:          route.Slug,
		RouteRevisionID:    route.RevisionID,
		ProviderID:         pin.Provider.ID,
		ProviderRevisionID: pin.Provider.RevisionID,
		TargetID:           pin.Target.ID,
		SlotID:             pin.Slot.ID,
		CredentialID:       pin.Slot.CredentialID,
		Metadata:           metadata,
		ContractVersion:    new(retained.Revision),
	}
}

func (s surface) beginCreate(ctx context.Context, reply retainedReply, candidate *resources.Resource, submission resources.Submission) (*resources.Lifecycle, *fault.Error) {
	lifecycle, err := s.lifecycle.BeginCreate(ctx, candidate, submission)
	if errors.Is(err, resources.ErrSubmissionConflict) {
		return nil, retainedSubmissionConflict()
	}
	if err != nil {
		return nil, fault.ServerError(503, "provider_state_unavailable", "The submission could not be persisted.")
	}
	reply.w.Header().Set("X-OLP-Resource-ID", lifecycle.Resource().ID)
	if lifecycle.Existing() {
		return nil, retainedSubmissionExists()
	}
	return lifecycle, nil
}
