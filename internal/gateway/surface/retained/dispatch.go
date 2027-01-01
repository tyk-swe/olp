package retained

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

type retainedExchange struct {
	surface  surface
	x        *kernel.Run
	endpoint retained.Endpoint
	resource *resources.Resource
	parent   *resources.Resource
	fence    *resources.Lifecycle
	deletion bool
}

type retainedAnswer struct {
	native       *kernel.PinnedResponse
	body         []byte
	commit       context.Context
	parsed       oif.Document
	parseErr     error
	rewrite      retained.PreparedRewrite
	referenceErr error
}

func Dispatch(k Dependencies, service *resourcehttp.Service, store *resources.Store, lifecycle *resources.LifecycleStore, retained *resources.RetainedStore) func(http.ResponseWriter, *http.Request, resourcehttp.RetainedDispatchRequest) int {
	s := surface{kernel: k, pinned: service, store: store, lifecycle: lifecycle, retained: retained}
	return s.dispatch
}

func (s surface) dispatch(w http.ResponseWriter, r *http.Request, req resourcehttp.RetainedDispatchRequest) int {
	x, p, e, resource, parent, endpoint, body, contentType, lifecycle, fail := req.Call, req.Pin, req.Endpoint, req.Resource, req.Parent, req.URL, req.Body, req.ContentType, req.Lifecycle, req.Fail
	deletion := e.Action == "delete" && resource.Kind == "context_cache"
	fence, err := s.dispatchFence(r.Context(), resource, lifecycle, deletion)
	if err != nil {
		s.pinned.SettleFence(r.Context(), fence.Reject)
		fail(fault.ServerError(503, "provider_state_unavailable", "The deletion intent could not be committed."))
		return 503
	}
	if deletion {
		defer s.pinned.SettleFence(r.Context(), fence.Close)
	}
	c := retainedExchange{surface: s, x: x, endpoint: e, resource: resource, parent: parent, fence: fence, deletion: deletion}

	native, failure := s.kernel.Retained.PinnedDo(r.Context(), x, p, e.Method, endpoint, body, contentType)
	if failure != nil {
		refusal := c.refused(r.Context(), w.Header(), failure)
		fail(refusal)
		return refusal.Status
	}
	defer func() { _ = native.Body.Close() }()
	response, readErr := native.ReadBody(s.pinned.RetainedResponseLimit())
	if readErr != nil || native.StatusCode < 200 || native.StatusCode >= 300 {
		fail(fault.ServerError(502, "provider_protocol_error", "The provider returned an unsupported resource response."))
		return 502
	}
	commit, cancel := refs.CommitContext(r.Context())
	defer cancel()
	a := c.answer(native, response, commit)
	if e.Action == "delete" {
		written, refusal := c.forget(w, a)
		if refusal != nil {
			fail(refusal)
			return refusal.Status
		}
		if written {
			return native.StatusCode
		}
	}
	if e.Action == "content" {
		return c.deliverContent(w, a)
	}
	projected, refusal := c.keep(r.Context(), a)
	if refusal != nil {
		fail(refusal)
		return refusal.Status
	}
	s.kernel.Settle.WriteStateJSONStatus(w, x, projected, native.StatusCode, native.Exchange)
	return native.StatusCode
}

func (s surface) dispatchFence(ctx context.Context, resource *resources.Resource, lifecycle *resources.Lifecycle, deletion bool) (*resources.Lifecycle, error) {
	if !deletion {
		return lifecycle, nil
	}
	return s.lifecycle.BeginDeletion(ctx, resource)
}

func (c retainedExchange) refused(ctx context.Context, headers http.Header, failure *kernel.AttemptFailure) *fault.Error {
	recorded, err := recordRejection(ctx, c.fence, failure)
	if err != nil {
		return err
	}
	e := c.endpoint
	if recorded && e.Metered && (e.Action == "update" || e.Action == "patch") &&
		failure.Status >= http.StatusBadRequest && failure.Status < http.StatusInternalServerError {
		headers.Set(kernel.HeaderMutationStatus, "not_accepted")
	}
	public := pinned.RetainedPublicError(kernel.UpstreamError(failure), failure.Status)
	if c.resource != nil && e.Action != "create" && failure.Status == http.StatusNotFound {
		return c.surface.pinned.ReconcileNotFound(ctx, c.resource.ID, retainedMissing(), public)
	}
	return public
}

func recordRejection(ctx context.Context, fence *resources.Lifecycle, failure *kernel.AttemptFailure) (bool, *fault.Error) {
	if fence == nil || !failure.RejectedWithoutWork() {
		return false, nil
	}
	commit, cancel := refs.CommitContext(ctx)
	defer cancel()
	if err := fence.Reject(commit); err != nil {
		return false, fault.ServerError(503, "provider_state_unavailable", "Provider rejection could not be committed.")
	}
	return true, nil
}

func (c retainedExchange) answer(native *kernel.PinnedResponse, body []byte, commit context.Context) retainedAnswer {
	a := retainedAnswer{native: native, body: body, commit: commit}
	if c.endpoint.Action == "content" {
		return a
	}
	parsed, parseErr := oif.ParseJSON(c.document(native, body), oif.Limits{AllowDuplicateKeys: true, MaxBytes: pinned.RetainedBodyLimit})
	rewrite, referenceErr := c.references(parsed, parseErr)
	return retainedAnswer{native: native, body: body, commit: commit, parsed: parsed, parseErr: parseErr, rewrite: rewrite, referenceErr: referenceErr}
}

func (c retainedExchange) document(native *kernel.PinnedResponse, body []byte) []byte {
	if c.endpoint.Action == "delete" && native.StatusCode == http.StatusNoContent {
		return []byte(`{}`)
	}
	return body
}

func (c retainedExchange) references(parsed oif.Document, parseErr error) (retained.PreparedRewrite, error) {
	var rewrite retained.PreparedRewrite
	var referenceErr error
	if parseErr == nil && parsed.Root().Kind() == oif.Object {
		rewrite, referenceErr = retained.PrepareRewrite(parsed, responseRefs(c.endpoint, parsed))
	}
	if c.endpoint.Action == "delete" && !deleteIdentityMatches(c.endpoint, parsed, c.resource, c.parent) {
		return rewrite, resources.ErrContract
	}
	return rewrite, referenceErr
}

func (c retainedExchange) forget(w http.ResponseWriter, a retainedAnswer) (bool, *fault.Error) {
	s := c.surface
	if a.parseErr == nil && a.parsed.Root().Kind() == oif.Object && a.referenceErr == nil {
		_ = pinned.ObserveRetainedUsage(a.native.Exchange, a.parsed, false)
		a.native.Exchange.Complete(kernel.ClassSuccess)
	}
	if putErr := s.store.Tombstone(a.commit, c.resource.ID); putErr != nil {
		return false, fault.ServerError(503, "provider_state_unavailable", "Deletion was accepted but its local record could not be updated.")
	}
	if c.deletion {
		if err := c.fence.AcceptMutation(a.commit); err != nil {
			return false, fault.ServerError(503, "provider_state_unavailable", "The accepted deletion could not be committed.")
		}
	}
	if a.native.StatusCode != http.StatusNoContent {
		return false, nil
	}
	observation, observeErr := resources.ObserveRetained(c.resource, c.endpoint, a.parsed, s.kernel.Entry.Now())
	if observeErr != nil || s.retained.RecordRetainedObservation(a.commit, c.resource, observation, nil) != nil {
		return false, fault.ServerError(503, "provider_state_unavailable", "Deletion evidence could not be committed.")
	}
	s.kernel.Settle.WriteStateJSONStatus(w, c.x, nil, a.native.StatusCode, a.native.Exchange)
	return true, nil
}

func (c retainedExchange) deliverContent(w http.ResponseWriter, a retainedAnswer) int {
	k, x, native, response := c.surface.kernel, c.x, a.native, a.body
	_ = pinned.ObserveRetainedUsage(native.Exchange, oif.Document{}, false)
	native.Exchange.Complete(kernel.ClassSuccess)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	resourcehttp.SetFileDownloadHeaders(w.Header(), cmp.Or(strings.TrimSpace(native.Header.Get("Content-Type")), "application/octet-stream"), int64(len(response)))
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(native.StatusCode)
	n, writeErr := w.Write(response)
	if writeErr == nil && n == len(response) {
		writeErr = http.NewResponseController(w).Flush()
	}
	if writeErr != nil || n != len(response) {
		x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", "The resource result could not be delivered.")
		native.Exchange.Delivery(kernel.DeliveryState(n))
		k.Settle.Finish(x, &kernel.Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: true}, 0)
		return native.StatusCode
	}
	if n > 0 {
		x.Delivered(k.Entry.Now())
	}
	native.Exchange.Delivery(usage.ClientTerminal)
	k.Settle.Finish(x, &kernel.Outcome{Committed: true}, native.StatusCode)
	return native.StatusCode
}

func (c retainedExchange) keep(ctx context.Context, a retainedAnswer) ([]byte, *fault.Error) {
	if refusal := c.identified(a); refusal != nil {
		return nil, refusal
	}
	creation, resource, refusal := c.bind(a)
	if refusal != nil {
		return nil, refusal
	}
	return c.record(ctx, a, creation, resource)
}

func (c retainedExchange) identified(a retainedAnswer) *fault.Error {
	e := c.endpoint
	if a.parseErr != nil || a.parsed.Root().Kind() != oif.Object {
		return fault.ServerError(502, "provider_protocol_error", "The provider returned an invalid resource object.")
	}
	if e.Action != "create" && e.Action != "list" && e.Action != "delete" && !(e.Action == "cancel" && e.Surface == "native") {
		identity, _ := a.parsed.Root().Lookup(e.Identity)
		if id, ok := identity.Text(); !ok || id != c.resource.UpstreamID {
			return fault.ServerError(502, "provider_protocol_error", "The provider returned a different resource identity.")
		}
	}
	return nil
}

func (c retainedExchange) bind(a retainedAnswer) (*resources.PreparedCreation, *resources.Resource, *fault.Error) {
	k, e := c.surface.kernel, c.endpoint
	if e.Action != "create" {
		if e.Action != "list" && e.Action != "delete" {
			if err := resources.EnrichRetained(c.resource, e, a.parsed, k.Entry.Now()); err != nil {
				return nil, nil, fault.ServerError(503, "provider_state_unavailable", "Resource billing metadata could not be committed.")
			}
		}
		return nil, c.resource, nil
	}
	ids, idErr := createIDs(e, a.body)
	if idErr != nil {
		return nil, nil, fault.ServerError(502, "provider_protocol_error", "The provider response omitted a valid resource identity.")
	}
	prepared, prepareErr := c.fence.PrepareCreated(resources.CreationResult{
		IDs: ids, Observation: &resources.CreationObservation{Endpoint: e, Document: a.parsed, At: k.Entry.Now()},
	})
	if errors.Is(prepareErr, resources.ErrRetainedMetadata) {
		return nil, nil, fault.ServerError(502, "provider_protocol_error", "The provider returned invalid resource billing metadata.")
	}
	if prepareErr != nil {
		a.native.Exchange.Interrupt(kernel.ClassProtocol, true)
		return nil, nil, fault.ServerError(503, "provider_state_unavailable", "The provider accepted creation but its resource identities could not be committed.")
	}
	return prepared, prepared.Resource(), nil
}

func (c retainedExchange) record(ctx context.Context, a retainedAnswer, creation *resources.PreparedCreation, resource *resources.Resource) ([]byte, *fault.Error) {
	s, e, native := c.surface, c.endpoint, a.native
	observation, observeErr := resources.ObserveRetained(resource, e, a.parsed, s.kernel.Entry.Now())
	if creation != nil {
		if err := creation.Commit(a.commit); err != nil {
			if a.referenceErr == nil && observeErr == nil {
				native.Exchange.Interrupt(kernel.ClassProtocol, true)
			}
			return nil, fault.ServerError(503, "provider_state_unavailable", "The provider accepted creation but its resource identities could not be committed.")
		}
	}
	if a.referenceErr != nil {
		return nil, fault.ServerError(502, "provider_protocol_error", "The provider response contained an unbound resource identity.")
	}
	if observeErr != nil {
		return nil, fault.ServerError(503, "provider_state_unavailable", "Resource usage evidence could not be committed.")
	}
	if s.persistResult(a.commit, resource, e, a.parsed) != nil {
		native.Exchange.Interrupt(kernel.ClassProtocol, true)
		return nil, fault.ServerError(503, "provider_state_unavailable", "Resource billing metadata could not be committed.")
	}
	projected, refusal := c.project(ctx, a, resource)
	if refusal != nil {
		return nil, refusal
	}
	if e.Action != "delete" {
		_ = pinned.ObserveRetainedUsage(native.Exchange, a.parsed, false)
		native.Exchange.Complete(kernel.ClassSuccess)
	}
	if s.retained.RecordRetainedObservation(a.commit, resource, observation, nil) != nil {
		return nil, fault.ServerError(503, "provider_state_unavailable", "Resource usage evidence could not be committed.")
	}
	if e.Metered && (e.Action == "update" || e.Action == "patch") {
		if err := c.fence.AcceptMutation(a.commit); err != nil {
			return nil, fault.ServerError(503, "provider_state_unavailable", "The accepted mutation could not be committed.")
		}
	}
	return projected, nil
}

func (c retainedExchange) project(ctx context.Context, a retainedAnswer, resource *resources.Resource) ([]byte, *fault.Error) {
	projected, projectErr := c.surface.projectGeneric(ctx, resource, c.endpoint, a.parsed, a.rewrite)
	if projectErr == nil {
		return projected, nil
	}
	if c.endpoint.Action == "delete" {
		return nil, fault.ServerError(502, "provider_protocol_error", "The provider response contained an unbound resource identity.")
	}
	return nil, projectionError(a.native.Exchange, projectErr)
}

func deleteIdentityMatches(e retained.Endpoint, document oif.Document, resource, parent *resources.Resource) bool {
	identity, present := document.Root().Lookup(e.Identity)
	if !present {
		return true
	}
	expected := resource
	if e.Kind == "conversation_item" {
		expected = parent
	}
	id, valid := identity.Text()
	return valid && expected != nil && id == expected.UpstreamID
}

func (s surface) persistResult(ctx context.Context, r *resources.Resource, e retained.Endpoint, source oif.Document) error {
	if r == nil || e.Action == "list" || e.Action == "delete" {
		return nil
	}
	if e.Action != "create" {
		save := s.retained.SaveRetainedResult
		if e.Metered && (e.Action == "update" || e.Action == "patch") {
			save = s.retained.SaveRetainedMutationResult
		}
		if err := save(ctx, r); err != nil {
			return err
		}
	}
	if e.Operation == "fine_tuning" {
		return s.retained.DiscoverRetainedModels(ctx, r, source)
	}
	return nil
}
