package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	managedbatch "github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
)

func (s stateSurface) mapUpstreamFile(ctx context.Context, owner *resources.Resource, upstreamName string) (*resources.Resource, error) {
	upstreamID, err := gemini.FileID(upstreamName)
	if err != nil {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	identity := owner.NativeIdentity()
	identity.Kind, identity.UpstreamID = resources.KindGeminiFile, upstreamID
	if existing, err := s.store.GetByUpstreamIncludingDeleted(ctx, identity); err == nil {
		return existing, nil
	} else if !errors.Is(err, resources.ErrNotFound) {
		return nil, err
	}
	metadata := map[string]json.RawMessage{}
	metadata["upstream_model"] = kernel.MustJSON(refs.ResourceModel(owner))
	metadata["name"] = kernel.MustJSON(upstreamName)
	resource := &resources.Resource{
		Kind: resources.KindGeminiFile, APIKeyID: owner.APIKeyID, RouteSlug: owner.RouteSlug,
		ProviderID: owner.ProviderID, ProviderRevisionID: owner.ProviderRevisionID,
		RouteRevisionID: owner.RouteRevisionID, TargetID: owner.TargetID, SlotID: owner.SlotID,
		CredentialID: owner.CredentialID, UpstreamID: upstreamID, State: "processed",
		Metadata: kernel.MustJSON(metadata), ParentID: new(owner.UUID),
	}
	if owner.ExpiresAt != nil {
		expires := *owner.ExpiresAt
		resource.ExpiresAt = &expires
	}
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	created, err := s.store.Put(commitCtx, resource)
	if err == nil {
		return created, nil
	}
	if existing, readErr := s.store.GetByUpstreamIncludingDeleted(commitCtx, identity); readErr == nil {
		return existing, nil
	}
	return nil, err
}

func (s stateSurface) batchCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op geminiStateResourceCall) {
	s.stateResourceCall(w, r, geminiStateResource{family: wire.GeminiBatch, kind: resources.KindGeminiBatch, prefix: "batches/", noun: "batch", plural: "batches"}, use, op)
}

func (s stateSurface) resourceObject(ctx context.Context, resource *resources.Resource, body []byte) ([]byte, error) {
	names, err := readInputNames(resource)
	if err != nil {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	batch, err := upstream.DecodeGeminiBatch(body)
	if err != nil {
		return nil, managedbatch.ErrGeminiBatchFidelity
	}
	object, err := prepareBatch(body, batch, names)
	if err != nil {
		return nil, err
	}
	return s.projectResource(ctx, resource, object)
}

func (s stateSurface) projectResource(ctx context.Context, resource *resources.Resource, object batchObject) ([]byte, error) {
	return s.projectResourceWithPrefetch(ctx, resource, object, nil)
}

type geminiFileKey struct {
	batchID    string
	upstreamID string
}

func (s stateSurface) projectResourceWithPrefetch(ctx context.Context, resource *resources.Resource, object batchObject, prefetched map[geminiFileKey]*resources.Resource) ([]byte, error) {
	outputs := make(map[string]string, len(object.outputs))
	for _, file := range object.outputs {
		upstreamID, err := gemini.FileID(file)
		if err != nil {
			return nil, managedbatch.ErrGeminiBatchFidelity
		}
		if mapped := prefetched[geminiFileKey{batchID: resource.ID, upstreamID: upstreamID}]; mapped != nil {
			outputs[file] = "files/" + mapped.ID
			continue
		}
		mapped, err := s.mapUpstreamFile(ctx, resource, file)
		if err != nil {
			return nil, err
		}
		outputs[file] = "files/" + mapped.ID
	}
	return object.project(resource.ID, resource.RouteSlug, outputs)
}

func (s stateSurface) projectBatchPage(ctx context.Context, rows []*resources.Resource) ([]json.RawMessage, *fault.Error) {
	prepared := make([]batchObject, len(rows))
	var lookups []resources.UpstreamLookup
	var keys []geminiFileKey
	for i, row := range rows {
		names, err := readInputNames(row)
		if err != nil {
			return nil, projectionError(managedbatch.ErrGeminiBatchFidelity)
		}
		batch, err := upstream.DecodeGeminiBatch(row.Metadata)
		if err != nil {
			return nil, projectionError(managedbatch.ErrGeminiBatchFidelity)
		}
		object, err := prepareBatch(row.Metadata, batch, names)
		if err != nil {
			return nil, projectionError(err)
		}
		prepared[i] = object
		for _, file := range object.outputs {
			upstreamID, err := gemini.FileID(file)
			if err != nil {
				return nil, projectionError(managedbatch.ErrGeminiBatchFidelity)
			}
			identity := row.NativeIdentity()
			identity.Kind, identity.UpstreamID = resources.KindGeminiFile, upstreamID
			lookups = append(lookups, resources.UpstreamLookup{Identity: identity})
			keys = append(keys, geminiFileKey{batchID: row.ID, upstreamID: upstreamID})
		}
	}
	var prefetched map[geminiFileKey]*resources.Resource
	if len(lookups) > 0 {
		found, err := s.store.GetUpstreamBatch(ctx, lookups)
		if err != nil {
			return nil, projectionError(err)
		}
		prefetched = make(map[geminiFileKey]*resources.Resource, len(keys))
		for i, res := range found {
			if res != nil {
				prefetched[keys[i]] = res
			}
		}
	}
	items := make([]json.RawMessage, 0, len(rows))
	for i, row := range rows {
		operation, err := s.projectResourceWithPrefetch(ctx, row, prepared[i], prefetched)
		if err != nil {
			return nil, projectionError(err)
		}
		items = append(items, operation)
	}
	return items, nil
}

func (s stateSurface) listBatches(w http.ResponseWriter, r *http.Request) {
	s.listStateResources(w, r, geminiStateList{
		family: wire.GeminiBatch, kind: resources.KindGeminiBatch, noun: "batch", responseKey: "operations", cursor: batchPageCursor,
		projectPage: s.projectBatchPage,
	})
}

func (s stateSurface) relayBatch(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, method string, cancel bool) {
	s.batchCall(w, r, use, func(ctx context.Context, x *kernel.Run, _ authority.Authority, resource *resources.Resource, p *kernel.Pin) *fault.Error {
		path := "batches/" + url.PathEscape(resource.UpstreamID)
		if cancel {
			path += ":cancel"
		}
		body, exchange, e := s.pinned.ReadPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: method, Path: path,
			AddressMessage: "The Gemini batch address could not be resolved.", ReadMessage: "The Gemini batch response could not be read.",
			NotFound: func() *fault.Error {
				return s.pinned.TombstoneNotFound(ctx, resource.ID, fault.NotFoundError("not_found", "No Gemini batch with this name exists for this key."), nil)
			},
		})
		if e != nil {
			return e
		}
		if cancel && cancelAcknowledged(body) {
			exchange.Complete(kernel.ClassSuccess)

			projected, projectErr := s.resourceObject(ctx, resource, resource.Metadata)
			if projectErr != nil {
				return projectionError(projectErr)
			}
			s.kernel.Settle.WriteStateJSON(w, x, projected, exchange)
			return nil
		}
		batch, decodeErr := upstream.DecodeGeminiBatch(body)
		if decodeErr != nil || batch.ID != resource.UpstreamID {
			return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned a mismatched Gemini batch identity.")
		}
		names, namesErr := readInputNames(resource)
		if namesErr != nil {
			exchange.Interrupt(kernel.ClassProtocol, true)
			return projectionError(managedbatch.ErrGeminiBatchFidelity)
		}
		object, metadata, metadataErr := settleResult(exchange, body, batch, refs.ResourceModel(resource), names)
		if metadataErr != nil {
			return projectionError(managedbatch.ErrGeminiBatchFidelity)
		}
		if err := s.store.Update(ctx, resource.ID, batch.State, metadata, nil); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini batch refresh could not be committed.")
		}

		projected, projectErr := s.projectResource(ctx, resource, object)
		if projectErr != nil {
			return projectionError(projectErr)
		}
		s.kernel.Settle.WriteStateJSON(w, x, projected, exchange)
		return nil
	})
}

func (s stateSurface) getBatch(w http.ResponseWriter, r *http.Request) {
	s.relayBatch(w, r, pinned.RetainedRetrieval, http.MethodGet, false)
}

func (s stateSurface) geminiAction(w http.ResponseWriter, r *http.Request, family wire.Format, expected, unknownMsg string) (string, bool) {
	localID, action, ok := strings.Cut(r.PathValue("action"), ":")
	if !ok || action != expected || localID == "" {
		x, _, admitted := s.kernel.Entry.StateBegin(w, r, family, true)
		if admitted {
			defer s.kernel.Entry.Gate.Release(r.Context())
			s.kernel.Entry.Refuse(x, w, fault.NotFoundError("not_found", unknownMsg))
		}
		return "", false
	}
	return localID, true
}

func (s stateSurface) cancelBatch(w http.ResponseWriter, r *http.Request) {
	localID, ok := s.geminiAction(w, r, wire.GeminiBatch, "cancel", "Unknown Gemini batch action.")
	if !ok {
		return
	}
	r.SetPathValue("name", localID)
	s.relayBatch(w, r, pinned.RetainedHousekeeping, http.MethodPost, true)
}

func (s stateSurface) deleteBatch(w http.ResponseWriter, r *http.Request) {
	s.batchCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, _ authority.Authority, resource *resources.Resource, p *kernel.Pin) *fault.Error {
		if err := s.pinned.RequireBatchEvidenceSettled(ctx, resource.UUID); err != nil {
			return err
		}
		endpoint, err := p.Provider.Connector().ResourceURL(p.Model, "batches/"+url.PathEscape(resource.UpstreamID), nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini batch address could not be resolved.")
		}
		response, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodDelete, endpoint, nil, "")
		if failure != nil && failure.Status != http.StatusNotFound {
			return kernel.UpstreamError(failure)
		}
		if response != nil {
			_ = response.Body.Close()
			response.Exchange.Complete(kernel.ClassSuccess)
		}
		if err := s.store.Tombstone(ctx, resource.ID); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini batch mapping could not be deleted.")
		}

		if response == nil {
			s.kernel.Settle.WriteStateJSON(w, x, []byte(`{}`))
			return nil
		}
		s.kernel.Settle.WriteStateJSON(w, x, []byte(`{}`), response.Exchange)
		return nil
	})
}

func geminiPageCursor(query url.Values, noun string, validToken func(string) bool) (int, string, *fault.Error) {
	pageSize := 10
	if raw := query.Get("pageSize"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			param := "pageSize"
			return 0, "", fault.InvalidRequest("invalid_value", "pageSize must be an integer between 1 and 100.", &param)
		}
		pageSize = parsed
	}
	token := query.Get("pageToken")
	if token != "" && !strings.HasPrefix(token, pinned.RetainedListCursorPrefix) && !validToken(token) {
		param := "pageToken"
		return 0, "", fault.InvalidRequest("invalid_value", "pageToken must be a local Gemini "+noun+" identifier.", &param)
	}
	return pageSize, token, nil
}

func batchPageCursor(query url.Values) (int, string, *fault.Error) {
	return geminiPageCursor(query, "batch", func(token string) bool {
		return resources.ValidLocalID(resources.KindGeminiBatch, token)
	})
}
