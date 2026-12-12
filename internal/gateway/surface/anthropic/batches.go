package anthropic

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s surface) listBatches(w http.ResponseWriter, r *http.Request) {
	s.listResources(w, r, resources.KindAnthropicBatch, wire.AnthropicBatch)
}

func (s surface) createBatch(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.begin(w, r, wire.AnthropicBatch, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	body, err := s.pinned.ReadResourceBody(w, r)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	requestedRoute := strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader))
	if requestedRoute == "" {
		requestedRoute, _ = commonModel(body)
	}
	route, err := s.pinned.NativeStateRoute(x, authority, r, requestedRoute, stateRouteWording)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	if _, _, _, validationErr := validateBatchRequest(body, route.Slug, "", ""); validationErr != nil {
		s.kernel.Entry.Refuse(x, w, validationErr)
		return
	}
	p, _, e := s.selectPinWithFiles(r.Context(), x, authority, route, body)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if x.Plan.Leg.Route != nil {
		route = x.Plan.Leg.Route
	}
	translated, fileIDs, customIDs, e := validateBatchRequest(body, route.Slug, p.Model, p.Provider.Connector().Model(p.Model))
	if e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	translated, e = s.bindFiles(r.Context(), authority.ID, route.Slug, translated, fileIDs)
	if e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	ctx, cancel := s.kernel.Retained.StateDeadline(r.Context(), route)
	defer cancel()
	defer s.kernel.Settle.ResourceSettle(ctx, x, p)
	if e = s.kernel.Limits(x.AdmissionAuthority(authority), p, route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if e = x.GuardrailSurfaceGate(route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if e = s.kernel.Retained.ReserveStateAndSlot(ctx, x, authority, p, route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if len(fileIDs) > 0 {
		x.Bindings.PinnedHeaders = filesHeaders()
	}
	source, parseErr := oif.ParseJSON(body, oif.Limits{MaxBytes: len(body)})
	if parseErr != nil {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("invalid_request", "The request body is invalid.", nil))
		return
	}
	endpoint, urlErr := kernel.ResourceURL(p.Provider.Connector(), p.Model, "messages/batches", nil)
	if urlErr != nil {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved."))
		return
	}
	expected := int64(len(customIDs))
	submission, e := s.pinned.BeginBatch(ctx, s.kernel.Retained.BatchAccount(x, p), pinned.BatchIntent{
		Kind: resources.KindAnthropicBatch, Adapter: connectors.BatchAnthropic, Surface: batches.SurfaceAnthropic,
		Operation: wire.LineGeneration, Window: 24 * time.Hour, Expected: &expected,
		Submission: batches.AnthropicSubmission{}, Source: source, Body: source.Bytes(), Effective: translated,
	})
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	id := submission.Resource.UUID
	result, exchange, e := s.pinned.SendBatch(ctx, x, p, id, endpoint, translated)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	view, projectionErr := projectBatch(result, resources.LocalID(resources.KindAnthropicBatch, id), s.kernel.Entry.GatewayOrigin(r), p.Model)
	if projectionErr != nil {
		s.kernel.Entry.Refuse(x, w, s.pinned.BatchSubmissionUnknown(ctx, id, "The provider returned a malformed batch object. The batch may have been accepted."))
		return
	}
	exchange.Complete(kernel.ClassSuccess)
	if _, e = s.pinned.ActivateBatch(ctx, submission, pinned.AcceptedBatch{UpstreamID: view.upstreamID, State: view.state, Metadata: view.metadata}); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	s.kernel.Settle.WriteStateJSON(w, x, view.body, exchange)
}

func (s surface) bindFiles(ctx context.Context, keyID, routeSlug string, body []byte, fileIDs []string) ([]byte, *fault.Error) {
	if len(fileIDs) == 0 {
		return body, nil
	}
	rewrites := map[string]string{}
	for _, id := range fileIDs {
		file, err := s.store.Get(ctx, resources.KindAnthropicFile, keyID, id)
		if err != nil || file.RouteSlug != routeSlug {
			return nil, fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
		}
		rewrites[id] = file.UpstreamID
	}
	bound, err := replaceFileReferences(body, rewrites)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "A referenced file could not be bound.", nil)
	}
	return bound, nil
}

func (s surface) selectPinWithFiles(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, body []byte) (*kernel.Pin, []*resources.Resource, *fault.Error) {
	refs, refErr := batchFileReferences(body)
	if refErr != nil {
		return nil, nil, fault.InvalidRequest("invalid_request", "The request contains an invalid file source.", nil)
	}
	ids := uniqueStrings(refs)
	files := make([]*resources.Resource, 0, len(ids))
	for _, id := range ids {
		file, err := s.store.Get(ctx, resources.KindAnthropicFile, authority.ID, id)
		if err != nil || file.RouteSlug != route.Slug {
			return nil, nil, fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		p, err := s.pinned.NativeStatePin(ctx, x, route, "anthropic")
		return p, files, err
	}
	if !sameAffinity(files) {
		return nil, nil, fault.InvalidRequest("invalid_request", "Referenced files must share the same provider affinity.", nil)
	}
	p, pinnedRoute, err := s.kernel.Retained.ResolveResource(ctx, x, authority, files[0], "batch", pinned.RetainedNewWork)
	if err != nil || pinnedRoute.Slug != route.Slug {
		return nil, nil, fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
	}
	for _, file := range files[1:] {
		if file.ProviderID != files[0].ProviderID || file.TargetID != files[0].TargetID || file.SlotID != files[0].SlotID || !equalCredentialID(file.CredentialID, files[0].CredentialID) {
			return nil, nil, fault.InvalidRequest("invalid_request", "Referenced files must share the same provider affinity.", nil)
		}
	}
	x.Plan.Leg.Route = pinnedRoute
	return p, files, nil
}

func (s surface) batchCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op func(context.Context, *kernel.Run, keyauthority.Authority, *resources.Resource, *kernel.Pin) *fault.Error) {
	lookup := pinned.ResourceLookup{
		Kind: resources.KindAnthropicBatch, ID: r.PathValue("id"),
		Missing: "No message batch with this identifier exists for this key.", Unreadable: "The batch mapping could not be read.",
	}
	s.pinned.ServeResource(w, r, wire.AnthropicBatch, true, s.begin, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority) (resourcehttp.ResourceTarget, *fault.Error) {
		return s.pinned.ResolveStateResource(ctx, x, authority, lookup, "anthropic", use)
	}, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		return op(ctx, x, authority, target.Resource, target.Pin)
	})
}

func (s surface) batchRequest(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, method string, cancel bool) {
	s.batchCall(w, r, use, func(ctx context.Context, x *kernel.Run, _ keyauthority.Authority, res *resources.Resource, p *kernel.Pin) *fault.Error {
		path := "messages/batches/" + url.PathEscape(res.UpstreamID)
		if cancel {
			path += "/cancel"
		}
		body, exchange, e := s.pinned.ReadPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: method, Path: path,
			NotFound: func() *fault.Error {
				return fault.NotFoundError("not_found", "No message batch with this identifier exists for this key.")
			},
		})
		if e != nil {
			return e
		}
		view, err := projectBatch(body, res.ID, s.kernel.Entry.GatewayOrigin(r), refs.ResourceModel(res))
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed batch object.")
		}
		if view.upstreamID != res.UpstreamID {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a mismatched batch identity.")
		}
		exchange.Complete(kernel.ClassSuccess)
		if err := s.store.Update(ctx, res.ID, view.state, view.metadata, nil); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The batch refresh could not be committed.")
		}

		s.kernel.Settle.WriteStateJSON(w, x, view.body, exchange)
		return nil
	})
}

func (s surface) getBatch(w http.ResponseWriter, r *http.Request) {
	s.batchRequest(w, r, pinned.RetainedRetrieval, http.MethodGet, false)
}

func (s surface) cancelBatch(w http.ResponseWriter, r *http.Request) {
	s.batchRequest(w, r, pinned.RetainedHousekeeping, http.MethodPost, true)
}

func (s surface) deleteBatch(w http.ResponseWriter, r *http.Request) {
	s.batchCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, _ keyauthority.Authority, res *resources.Resource, p *kernel.Pin) *fault.Error {
		if err := s.pinned.RequireBatchEvidenceSettled(ctx, res.UUID); err != nil {
			return err
		}
		response, e := s.pinned.OpenPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: http.MethodDelete, Path: "messages/batches/" + url.PathEscape(res.UpstreamID),
			NotFound: func() *fault.Error {
				return s.pinned.ReconcileNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No message batch with this identifier exists for this key."), nil)
			},
		})
		if e != nil {
			return e
		}
		defer func() { _ = response.Body.Close() }()

		body, _ := response.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
		response.Exchange.Complete(kernel.ClassSuccess)
		commitCtx, stopCommit := refs.CommitContext(ctx)
		defer stopCommit()
		if err := s.store.Tombstone(commitCtx, res.ID); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The batch mapping could not be deleted.")
		}

		view, projectErr := projectBatch(body, res.ID, s.kernel.Entry.GatewayOrigin(r), refs.ResourceModel(res))
		if projectErr != nil {
			s.kernel.Settle.WriteStateJSON(w, x, kernel.MustJSON(map[string]string{"id": res.ID, "type": "message_batch_deleted"}), response.Exchange)
			return nil
		}
		s.kernel.Settle.WriteStateJSON(w, x, view.body, response.Exchange)
		return nil
	})
}

func (s surface) batchResults(w http.ResponseWriter, r *http.Request) {
	s.batchCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, _ keyauthority.Authority, res *resources.Resource, p *kernel.Pin) *fault.Error {
		endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, "messages/batches/"+url.PathEscape(res.UpstreamID)+"/results", nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
		if failure != nil {
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()
		return s.pinned.DeliverStagedResponse(ctx, w, x, resp, resourcehttp.StagedDownload{
			Spool:              s.spool,
			Filename:           "batch-results",
			DefaultContentType: "application/jsonl",
			Label:              "results",
		})
	})
}
