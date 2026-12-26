package retained

import (
	"context"
	"net/http"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

// retainedEnd is the only state a request writes as it proceeds. The deferred
// settlement reads it, so a step that panics still settles the pin it held.
type retainedEnd struct {
	pin    *kernel.Pin
	status int
}

type retainedReply struct {
	w       http.ResponseWriter
	x       *kernel.Run
	action  string
	surface string
	end     *retainedEnd
}

func (y retainedReply) fail(err *fault.Error) {
	refusal := err
	if y.action == "create" {
		final := *err
		final.NoRetry = true
		refusal = &final
	}
	y.x.Accounting.Failure = refusal
	y.end.status = refusal.Status
	fault.WriteSurfaceError(y.w, refusal, y.surface)
}

type retainedInput struct {
	body        []byte
	source      oif.Document
	contentType string
}

type retainedRequest struct {
	server    surface
	r         *http.Request
	x         *kernel.Run
	authority keyauthority.Authority
	reply     retainedReply
	endpoint  retained.Endpoint
	input     retainedInput
	parent    *resources.Resource
	ancestors map[string]string
	refCache  *requestRefCache
}

type retainedAdmission struct {
	family               wire.Format
	requireProviderState bool
	operation            string
	use                  pinned.Operation
	action               string
	surface              string
}

func (s surface) enterRetained(w http.ResponseWriter, r *http.Request, spec retainedAdmission, settle func(context.Context, *kernel.Run, *kernel.Pin)) (*kernel.Run, keyauthority.Authority, retainedReply, func(), bool) {
	x, authority, admitted := s.kernel.Entry.EnterRetained(w, r, spec.family, spec.requireProviderState, spec.operation, spec.use)
	if !admitted {
		return nil, keyauthority.Authority{}, retainedReply{}, nil, false
	}
	end := &retainedEnd{status: http.StatusInternalServerError}
	cleanup := func() {
		defer s.kernel.Entry.Gate.Release(r.Context())
		s.kernel.Settle.Finish(x, nil, end.status)
		settle(r.Context(), x, end.pin)
	}
	reply := retainedReply{w: w, x: x, action: spec.action, surface: spec.surface, end: end}
	if !authority.Policy.AllowProviderState {
		defer cleanup()
		reply.fail(refs.ProviderStateForbidden())
		return nil, keyauthority.Authority{}, retainedReply{}, nil, false
	}
	return x, authority, reply, cleanup, true
}

func (s surface) admitStateDeadline(parent context.Context, x *kernel.Run, authority keyauthority.Authority, pin *kernel.Pin, route *routing.Route, deferred bool) (context.Context, context.CancelFunc, *fault.Error) {
	ctx, cancel := s.kernel.Retained.StateDeadline(parent, route)
	if err := s.kernel.Retained.AdmitRetainedRequest(ctx, x, authority, pin, route, deferred); err != nil {
		cancel()
		return nil, nil, err
	}
	return ctx, cancel, nil
}

func (s surface) retainedGeneric(w http.ResponseWriter, r *http.Request, e retained.Endpoint) {
	family := retainedSurfaceFormat(e.Surface)
	x, authority, reply, cleanup, ok := s.enterRetained(w, r, retainedAdmission{
		family:               family,
		requireProviderState: family != wire.File,
		operation:            e.Operation,
		use:                  pinned.OperationForAction(e.Action),
		action:               e.Action,
		surface:              e.Surface,
	}, s.kernel.Settle.SettlePinnedAdmission)
	if !ok {
		return
	}
	defer cleanup()
	if e.Action == "list" && len(e.Ancestors) == 0 {
		reply.end.status = s.listRetainedGeneric(w, r, x, authority, e, reply.fail)
		return
	}
	q, err := s.readRetainedRequest(r, x, authority, e, reply)
	if err != nil {
		reply.fail(err)
		return
	}
	if e.Action == "create" {
		q.create()
		return
	}
	q.change()
}

func retainedMissing() *fault.Error {
	return fault.NotFoundError("not_found", "No resource with this identifier exists for this key.")
}

func retainedReferenceUnavailable() *fault.Error {
	return fault.InvalidRequest("invalid_resource_reference", "A resource reference is unavailable for this owner and target.", nil)
}

func (s surface) readRetainedRequest(r *http.Request, x *kernel.Run, authority keyauthority.Authority, declared retained.Endpoint, reply retainedReply) (retainedRequest, *fault.Error) {
	body, source, contentType, err := s.readRetainedBody(r, declared)
	if err != nil {
		return retainedRequest{}, err
	}
	displayOnly := changesOnlyDisplayFields(declared, source)
	if displayOnly {
		x.Bindings.MarkRetainedDisplayChange()
	}
	e := meteredUnless(declared, displayOnly)
	parent, ancestors, err := s.retainedAncestry(r, x, authority, e)
	if err != nil {
		return retainedRequest{}, err
	}
	return retainedRequest{
		server: s, r: r, x: x, authority: authority, reply: reply, endpoint: e,
		input: retainedInput{body: body, source: source, contentType: contentType}, parent: parent, ancestors: ancestors,
		refCache: newRequestRefCache(),
	}, nil
}

func changesOnlyDisplayFields(e retained.Endpoint, source oif.Document) bool {
	if e.Kind != "vector_store" || e.Action != "update" {
		return false
	}
	for _, field := range source.Root().Members() {
		if field.Name != "name" && field.Name != "metadata" {
			return false
		}
	}
	return true
}

func meteredUnless(e retained.Endpoint, free bool) retained.Endpoint {
	if !free {
		return e
	}
	unmetered := e
	unmetered.Metered = false
	return unmetered
}

func (s surface) retainedAncestry(r *http.Request, x *kernel.Run, authority keyauthority.Authority, e retained.Endpoint) (*resources.Resource, map[string]string, *fault.Error) {
	ctx := r.Context()
	var parent *resources.Resource
	ids := map[string]string{}
	for i, kind := range e.Ancestors {
		name := "parent" + strconv.Itoa(i)
		got, err := s.store.Get(ctx, kind, x.Caller.KeyID(), r.PathValue(name))
		if err != nil {
			return nil, nil, retainedMissing()
		}
		if parent != nil && (got.ParentID == nil || *got.ParentID != parent.UUID) {
			return nil, nil, retainedMissing()
		}
		if _, _, err := s.kernel.Retained.ResolveResource(ctx, x, authority, got, e.Operation, pinned.RetainedHousekeeping); err != nil {
			return nil, nil, err
		}
		parent = got
		ids[name] = got.UpstreamID
	}
	if !addressesBatchFile(e) {
		return parent, ids, nil
	}
	store, err := s.store.GetByUUID(ctx, *parent.ParentID, x.Caller.KeyID())
	if err != nil || store.Kind != "vector_store" {
		return nil, nil, retainedMissing()
	}
	return store, ids, nil
}

func addressesBatchFile(e retained.Endpoint) bool {
	return e.Kind == "vector_store_file" && len(e.Ancestors) == 2 && e.Ancestors[1] == "vector_store_batch"
}

func (q retainedRequest) metersWork() bool {
	e := q.endpoint
	return e.Metered && (e.Action == "create" || e.Action == "update" || e.Action == "patch")
}

func (q retainedRequest) admitAndResolveURL(pin *kernel.Pin, route *routing.Route, ids map[string]string) (context.Context, context.CancelFunc, string, *fault.Error) {
	ctx, cancel, err := q.server.admitStateDeadline(q.r.Context(), q.x, q.authority, pin, route, q.metersWork())
	if err != nil {
		return nil, nil, "", err
	}
	endpoint, err := q.upstreamURL(ctx, pin, ids)
	if err != nil {
		cancel()
		return nil, nil, "", err
	}
	return ctx, cancel, endpoint, nil
}

func (q retainedRequest) upstreamURL(ctx context.Context, pin *kernel.Pin, ids map[string]string) (string, *fault.Error) {
	query, err := q.server.retainedQuery(ctx, q.x, q.endpoint, q.parent, q.r.URL.Query())
	if err != nil {
		return "", err
	}
	endpoint, urlErr := pin.Provider.Connector().ResourceURL(pin.Model, retainedUpstreamPath(q.endpoint, ids), query)
	if urlErr != nil {
		return "", fault.ServerError(502, "provider_protocol_error", "The retained endpoint is unavailable.")
	}
	return endpoint, nil
}
