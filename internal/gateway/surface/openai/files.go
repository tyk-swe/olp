package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s surface) listFiles(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.File, false)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	limit, after, e := kernel.ListArgs(r)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	kinds := []string{resources.KindFile}
	if authority.Policy.AllowProviderState {
		kinds = append(kinds, resources.KindStrictFile)
	}
	// One extra row reports whether another page follows; it is never
	// authorized or projected.
	rows, err := s.store.ListKinds(r.Context(), kinds, authority.ID, limit+1, after)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, resourceListError(err, "The file list could not be read."))
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items := make([]json.RawMessage, 0, len(rows))
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if pinned.RetainedFileOperation(row) != "batch" {
			if !authority.Policy.AllowProviderState {
				s.kernel.Entry.Refuse(x, w, refs.ProviderStateForbidden())
				return
			}
			if _, _, e := s.kernel.Retained.ResolveResource(r.Context(), x, authority, row, pinned.RetainedFileOperation(row), pinned.RetainedHousekeeping); e != nil {
				s.kernel.Entry.Refuse(x, w, e)
				return
			}
		}
		if row.Kind == resources.KindStrictFile {
			_, contract, readErr := s.kernel.Refs.ReadDurable(r.Context(), row.Kind, authority.ID, row.ID)
			if readErr != nil || s.authorizeDurable(r.Context(), x, authority, row, contract, "batch", pinned.RetainedHousekeeping) != nil {
				s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "A file in this list is unavailable."))
				return
			}
		}
		obj, err := s.fileObject(r.Context(), row)
		if err != nil {
			s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "A file in this list could not be projected."))
			return
		}
		items = append(items, obj)
		ids = append(ids, row.ID)
	}
	s.kernel.Settle.WriteStateJSON(w, x, listBody(items, ids, hasMore))
}

func (s surface) getFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, _ *routing.Route) *fault.Error {
		return s.getPinnedFile(ctx, w, x, authority, res, p)
	})
}

func (s surface) deleteFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
		writeDeleted := func(exchanges ...*kernel.PinnedExchange) {
			s.kernel.Settle.WriteStateJSON(w, x, kernel.MustJSON(map[string]any{"id": res.ID, "object": "file", "deleted": true}), exchanges...)
		}
		adapter, e := storedAdapter(res)
		if e != nil {
			return e
		}
		if adapter == connectors.BatchGeminiManaged {
			detached, e := s.detachGeminiResultFile(ctx, res)
			if e != nil {
				return e
			}
			if detached {
				writeDeleted()
				return nil
			}
		} else if res.ParentID != nil {
			if err := s.pinned.RequireBatchEvidenceSettled(ctx, *res.ParentID); err != nil {
				return err
			}
		}
		path, e := providerFilePath(res, adapter)
		if e != nil {
			return e
		}
		endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, path, nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodDelete, endpoint, nil, "")
		if failure != nil {
			if failure.Status == http.StatusNotFound {
				return s.pinned.ReconcileNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No file with this identifier exists for this key."), fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The missing file state could not be recorded."))
			}
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()

		// A successful DELETE status is the operation's terminal contract.
		resp.Exchange.CompleteRetainedControl()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, kernel.ErrorBodyLimit))
		commitCtx, stopCommit := refs.CommitContext(ctx)
		defer stopCommit()
		if err := s.store.Tombstone(commitCtx, res.ID); err != nil {
			return fault.ServerError(http.StatusInternalServerError, "internal_error", "The file mapping could not be deleted.")
		}
		writeDeleted(resp.Exchange)
		return nil
	})
}

func (s surface) fileContent(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, res *resources.Resource, p *kernel.Pin, route *routing.Route) *fault.Error {
		adapter, e := storedAdapter(res)
		if e != nil {
			return e
		}
		if adapter == connectors.BatchGeminiManaged {
			return s.geminiManagedFileContent(ctx, w, x, res, p)
		}
		endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, "files/"+url.PathEscape(res.UpstreamID)+"/content", nil)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
		if failure != nil {
			if failure.Status == http.StatusNotFound {
				return fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
			}
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()
		return s.pinned.DeliverStagedResponse(ctx, w, x, resp, resourcehttp.StagedDownload{
			Spool:              s.spool,
			Filename:           "file-content",
			DefaultContentType: "application/octet-stream",
			Label:              "file",
			ExtraHeaders: func(h http.Header, artifact *staging.Artifact) {
				if res.Kind == resources.KindStrictFile {
					h.Set("X-OLP-Content-SHA256", artifact.Digest)
				}
			},
		})
	})
}

func (s surface) fileCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op func(context.Context, *kernel.Run, keyauthority.Authority, *resources.Resource, *kernel.Pin, *routing.Route) *fault.Error) {
	lookup := pinned.ResourceLookup{
		Kind: refs.DurableKind(resources.KindFile, r.PathValue("id")), ID: r.PathValue("id"),
		Missing: "No file with this identifier exists for this key.", Unreadable: "The file mapping could not be read.",
	}
	s.pinned.ServeResource(w, r, wire.File, false, s.kernel.Entry.StateBegin, func(ctx context.Context, x *kernel.Run, key keyauthority.Authority) (resourcehttp.ResourceTarget, *fault.Error) {
		if lookup.Kind == resources.KindStrictFile && !key.Policy.AllowProviderState {
			return resourcehttp.ResourceTarget{}, refs.ProviderStateForbidden()
		}
		resource, contract, err := s.kernel.Refs.ReadDurable(ctx, lookup.Kind, key.ID, lookup.ID)
		if err != nil {
			return resourcehttp.ResourceTarget{}, lookup.Fault(err)
		}
		if operation := pinned.RetainedFileOperation(resource); operation != "batch" {
			if !key.Policy.AllowProviderState {
				return resourcehttp.ResourceTarget{}, refs.ProviderStateForbidden()
			}
			if refs.RetainedUnsettled(resource.State) {
				return resourcehttp.ResourceTarget{}, fault.ServerError(http.StatusConflict, "submission_unknown", "The file upload has no reconciled native identity yet.")
			}
			x.Bindings.HousekeepingOperation(operation)
			pin, route, err := s.kernel.Retained.ResolveResource(ctx, x, key, resource, operation, use)
			return resourcehttp.ResourceTarget{Resource: resource, Pin: pin, Route: route, Retained: true}, err
		}
		pin, route, failure := s.kernel.Retained.AdmitDurable(ctx, x, key, resource, contract, "batch", use)
		return resourcehttp.ResourceTarget{Resource: resource, Pin: pin, Route: route}, failure
	}, func(ctx context.Context, x *kernel.Run, key keyauthority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		return op(ctx, x, key, target.Resource, target.Pin, target.Route)
	})
}

func (s surface) detachGeminiResultFile(ctx context.Context, res *resources.Resource) (bool, *fault.Error) {
	record, err := batch.DecodeFileRecord(res.Metadata)
	if err != nil {
		return false, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The Gemini file mapping is malformed.")
	}
	if record.Role != "output" && record.Role != "error" {
		return false, nil
	}
	name := cmp.Or(record.ResponsesFile, res.UpstreamID)
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	detached, err := s.gemini.DetachGeminiResultView(commitCtx, res, name)
	if errors.Is(err, resources.ErrNotFound) {
		return false, fault.NotFoundError("not_found", "No file with this identifier exists for this key.")
	}
	if err != nil {
		return false, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The result file dependencies could not be read.")
	}
	if detached {
		return true, nil
	}
	pending, err := s.batches.GeminiResultPending(ctx, res, name)
	if err != nil {
		return false, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The result file dependencies could not be read.")
	}
	if pending {
		return false, fault.ServerError(http.StatusConflict, "batch_settlement_pending", "The result file is still needed for settlement; retry after settlement closes.")
	}
	return false, nil
}

func uploadedFileMetadata(metadata json.RawMessage, body []byte, adapter connectors.BatchAdapter, manifest batch.Manifest) (json.RawMessage, error) {
	switch {
	case adapter.Managed():
		return batch.FileMetadata(metadata, body, adapter, manifest, "input")
	case manifest.Adapter == connectors.BatchOpenAI:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(metadata, &fields); err != nil {
			return nil, err
		}
		fields["batch_manifest"] = kernel.MustJSON(manifest)
		return json.Marshal(fields)
	default:
		return metadata, nil
	}
}
