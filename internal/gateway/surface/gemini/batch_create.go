package gemini

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s stateSurface) createBatch(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.GeminiBatch, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	requested, body, input, err := s.batchRequest(w, r, x, authority)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	p, route, file, err := s.batchPin(r.Context(), x, authority, requested, input)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	x.Plan.Leg.Route = route
	bound, err := bindInputFile(input, file)
	if err != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	s.pinned.RunState(r.Context(), resourcehttp.StateExec{
		Run: x, Writer: w, Authority: authority, Route: route, Pin: p,
		Limits:     s.kernel.Limits,
		Guardrails: true,
	}, func(ctx context.Context) *fault.Error {
		reply, exchange, err := s.submit(ctx, x, authority, p, body, bound, file)
		if err != nil {
			return err
		}
		s.kernel.Settle.WriteStateJSON(w, x, reply, exchange)
		return nil
	})
}

func (s stateSurface) batchRequest(w http.ResponseWriter, r *http.Request, x *kernel.Run, authority keyauthority.Authority) (*routing.Route, []byte, batchInput, *fault.Error) {
	slug := r.PathValue("model")
	if header := strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader)); header != "" && header != slug {
		return nil, nil, batchInput{}, fault.InvalidRequest("invalid_request", "The Gemini batch model path must match X-OLP-Route.", nil)
	}
	route, err := s.pinned.NativeStateRoute(x, authority, r, slug, stateRouteWording)
	if err != nil {
		return nil, nil, batchInput{}, err
	}
	body, err := s.pinned.ReadResourceBody(w, r)
	if err != nil {
		return nil, nil, batchInput{}, err
	}
	input, err := validateBatch(body, route.Slug)
	return route, body, input, err
}

func bindInputFile(input batchInput, file *resources.Resource) (batchInput, *fault.Error) {
	if file == nil {
		return input, nil
	}
	var metadata struct {
		Manifest batch.Manifest `json:"batch_manifest"`
	}
	if json.Unmarshal(file.Metadata, &metadata) != nil || metadata.Manifest.Adapter != batch.GeminiNativeManifest || metadata.Manifest.LineCount < 1 || metadata.Manifest.ManifestDigest == "" {
		return batchInput{}, fault.PolicyUnavailable("target_capability", "File-backed Gemini batches require qualified JSONL uploaded in one complete final chunk.")
	}
	upstreamFile := "files/" + file.UpstreamID
	rewritten, err := rewriteInputFile(input.Upstream, upstreamFile)
	if err != nil {
		return batchInput{}, fault.InvalidRequest("invalid_request", "The input file name could not be bound.", nil)
	}
	return batchInput{
		Body: input.Body, Upstream: rewritten, Expected: new(int64(metadata.Manifest.LineCount)), Keys: input.Keys,
		LocalFileID: input.LocalFileID, UpstreamFile: upstreamFile, DisplayName: input.DisplayName,
	}, nil
}

func (s stateSurface) submit(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, p *kernel.Pin, body []byte, input batchInput, file *resources.Resource) ([]byte, *kernel.PinnedExchange, *fault.Error) {
	source, sourceErr := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(body)})
	if sourceErr != nil {
		return nil, nil, fault.InvalidRequest("invalid_request", "The Gemini batch request is invalid.", nil)
	}
	localInputFile, upstreamFile := inputFiles(file)
	endpoint, endpointErr := p.Provider.Connector().ResourceURL(p.Model, "models/"+url.PathEscape(p.Provider.Connector().Model(p.Model))+":batchGenerateContent", nil)
	if endpointErr != nil {
		return nil, nil, fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini batch address could not be resolved.")
	}
	submission, err := s.pinned.BeginBatch(ctx, s.kernel.Retained.BatchAccount(x, p), pinned.BatchIntent{
		Kind: resources.KindGeminiBatch, Adapter: connectors.BatchGemini, Surface: batches.SurfaceGemini,
		Operation: wire.LineGeneration, Window: 48 * time.Hour, Expected: input.Expected,
		Submission: batchSubmission(localInputFile, upstreamFile), Source: source, Body: input.Body, Effective: input.Upstream,
	})
	if err != nil {
		return nil, nil, err
	}
	id := submission.Resource.UUID
	result, exchange, err := s.pinned.SendBatch(ctx, x, p, id, endpoint, input.Upstream)
	if err != nil {
		return nil, nil, err
	}
	const unknown = "The provider returned an invalid batch object. The batch may have been accepted."
	batch, decodeErr := upstream.DecodeGeminiBatch(result)
	if decodeErr != nil {
		return nil, nil, s.pinned.BatchSubmissionUnknown(ctx, id, unknown)
	}
	object, metadata, metadataErr := settleResult(exchange, result, batch, p.Model, inputNames{Local: localInputFile, Upstream: upstreamFile})
	if metadataErr != nil {
		return nil, nil, s.pinned.BatchSubmissionUnknown(ctx, id, unknown)
	}
	resource, err := s.pinned.ActivateBatch(ctx, submission, pinned.AcceptedBatch{UpstreamID: batch.ID, State: batch.State, Metadata: metadata})
	if err != nil {
		return nil, nil, err
	}
	projected, projectErr := s.projectResource(ctx, resource, object)
	if projectErr != nil {
		return nil, nil, projectionError(projectErr)
	}
	return projected, exchange, nil
}

func inputFiles(file *resources.Resource) (string, string) {
	if file == nil {
		return "", ""
	}
	return "files/" + file.ID, "files/" + file.UpstreamID
}

func batchSubmission(localInputFile, upstreamFile string) batches.Submission {
	if upstreamFile == "" {
		return batches.GeminiInlineSubmission{}
	}
	return batches.GeminiFileSubmission{GeminiFile: upstreamFile, LocalInputFileID: localInputFile}
}

func (s stateSurface) batchPin(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, input batchInput) (*kernel.Pin, *routing.Route, *resources.Resource, *fault.Error) {
	if input.LocalFileID == "" {
		p, err := s.pinned.NativeStatePin(ctx, x, route, "gemini")
		return p, route, nil, err
	}
	file, err := s.store.Get(ctx, resources.KindGeminiFile, authority.ID, input.LocalFileID)
	if err != nil {
		return nil, nil, nil, fault.NotFoundError("not_found", "No Gemini file with this identifier exists for this key.")
	}
	if file.RouteSlug != route.Slug {
		return nil, nil, nil, fault.NotFoundError("not_found", "No Gemini file with this identifier exists for this key.")
	}
	p, pinnedRoute, pinErr := s.kernel.Retained.ResolveResource(ctx, x, authority, file, "batch", pinned.RetainedNewWork)
	if pinErr != nil || pinnedRoute == nil || pinnedRoute.Slug != route.Slug {
		if pinErr != nil && pinErr.Code != "not_found" {
			return nil, nil, nil, pinErr
		}
		return nil, nil, nil, fault.NotFoundError("not_found", "No Gemini file with this identifier exists for this key.")
	}
	return p, pinnedRoute, file, nil
}
