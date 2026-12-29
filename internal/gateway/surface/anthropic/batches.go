package anthropic

import (
	"cmp"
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
	source, parseErr := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(body)})
	requestedRoute := strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader))
	if requestedRoute == "" && parseErr == nil {
		requestedRoute, _ = commonModelFromDoc(source)
	}
	route, err := s.pinned.NativeStateRoute(x, authority, r, requestedRoute, stateRouteWording)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	if parseErr != nil {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("invalid_request", "The request body must be a JSON object containing requests.", nil))
		return
	}
	parsed, validationErr := parseBatchRequest(source, route.Slug)
	if validationErr != nil {
		s.kernel.Entry.Refuse(x, w, validationErr)
		return
	}
	var required []string
	if len(parsed.fileIDs) > 0 {
		required = []string{filesBeta}
	}
	headers, betaErr := betaHeaders(r.Header, required...)
	if betaErr != nil {
		s.kernel.Entry.Refuse(x, w, betaErr)
		return
	}
	x.Bindings.PinnedHeaders = headers
	p, files, e := s.selectPinWithFiles(r.Context(), x, authority, route, parsed.fileIDs)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if x.Plan.Leg.Route != nil {
		route = x.Plan.Leg.Route
	}
	if e = parsed.verifyModels(route.Slug, p.Model); e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	translated, e := parsed.splice(cmp.Or(p.Provider.Connector().Model(p.Model), p.Model), files)
	if e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	s.pinned.RunState(r.Context(), resourcehttp.StateExec{
		Run: x, Writer: w, Authority: authority, Route: route, Pin: p,
		Before:     func() *fault.Error { return mergeProviderBeta(x, p) },
		Limits:     s.kernel.Limits,
		Guardrails: true,
	}, func(ctx context.Context) *fault.Error {
		endpoint, urlErr := p.Provider.Connector().ResourceURL(p.Model, "messages/batches", nil)
		if urlErr != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		expected := int64(parsed.itemCount)
		submission, e := s.pinned.BeginBatch(ctx, s.kernel.Retained.BatchAccount(x, p), pinned.BatchIntent{
			Kind: resources.KindAnthropicBatch, Adapter: connectors.BatchAnthropic, Surface: batches.SurfaceAnthropic,
			Operation: wire.LineGeneration, Window: 24 * time.Hour, Expected: &expected,
			Submission: batches.AnthropicSubmission{}, Source: source, Body: body, Effective: translated,
		})
		if e != nil {
			return e
		}
		id := submission.Resource.UUID
		result, exchange, e := s.pinned.SendBatch(ctx, x, p, id, endpoint, translated)
		if e != nil {
			return e
		}
		view, projectionErr := projectBatch(result, resources.LocalID(resources.KindAnthropicBatch, id), s.kernel.Entry.GatewayOrigin(r), p.Model)
		if projectionErr != nil {
			return s.pinned.BatchSubmissionUnknown(ctx, id, "The provider returned a malformed batch object. The batch may have been accepted.")
		}
		exchange.Complete(kernel.ClassSuccess)
		if _, e = s.pinned.ActivateBatch(ctx, submission, pinned.AcceptedBatch{UpstreamID: view.upstreamID, State: view.state, Metadata: view.metadata}); e != nil {
			return e
		}
		s.kernel.Settle.WriteStateJSON(w, x, view.body, exchange)
		return nil
	})
}

type batchFileLookup func(context.Context, string, []resources.LocalLookup) ([]*resources.Resource, []error, error)

func resolveBatchFiles(ctx context.Context, getMany batchFileLookup, keyID, route string, ids []string) ([]*resources.Resource, *fault.Error) {
	if len(ids) == 0 {
		return nil, nil
	}
	lookups := make([]resources.LocalLookup, len(ids))
	for i, id := range ids {
		lookups[i] = resources.LocalLookup{Kind: resources.KindAnthropicFile, LocalID: id}
	}
	files, itemErrors, err := getMany(ctx, keyID, lookups)
	if err != nil || len(files) != len(ids) || len(itemErrors) != len(ids) {
		return nil, missingBatchFile()
	}
	for i, file := range files {
		if itemErrors[i] != nil || file == nil || file.RouteSlug != route {
			return nil, missingBatchFile()
		}
	}
	if !sameAffinity(files) {
		return nil, fault.InvalidRequest("invalid_request", "Referenced files must share the same provider affinity.", nil)
	}
	return files, nil
}

func missingBatchFile() *fault.Error {
	return fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
}

func (s surface) selectPinWithFiles(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, fileIDs []string) (*kernel.Pin, []*resources.Resource, *fault.Error) {
	files, err := resolveBatchFiles(ctx, s.store.GetMany, authority.ID, route.Slug, fileIDs)
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		p, err := s.pinned.NativeStatePin(ctx, x, route, "anthropic")
		return p, files, err
	}
	p, pinnedRoute, err := s.kernel.Retained.ResolveResource(ctx, x, authority, files[0], "batch", pinned.RetainedNewWork)
	if err != nil || pinnedRoute.Slug != route.Slug {
		return nil, nil, missingBatchFile()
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
		headers, err := betaHeaders(r.Header)
		if err != nil {
			return resourcehttp.ResourceTarget{}, err
		}
		x.Bindings.PinnedHeaders = headers
		return s.pinned.ResolveStateResource(ctx, x, authority, lookup, "anthropic", use)
	}, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		if err := mergeProviderBeta(x, target.Pin); err != nil {
			return err
		}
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
		endpoint, err := p.Provider.Connector().ResourceURL(p.Model, "messages/batches/"+url.PathEscape(res.UpstreamID)+"/results", nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		return s.pinned.FetchAndDeliverStaged(ctx, w, x, p, endpoint, resourcehttp.StagedDownload{
			Spool:              s.spool,
			Filename:           "batch-results",
			DefaultContentType: "application/jsonl",
			Label:              "results",
		})
	})
}
