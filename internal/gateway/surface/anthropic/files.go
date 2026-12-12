package anthropic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
)

const filesBeta = "files-api-2025-04-14"

func filesHeaders() http.Header {
	return http.Header{"Anthropic-Beta": {filesBeta}}
}

func filesQuery() url.Values {
	return url.Values{"beta": []string{"true"}}
}

func (s surface) uploadFile(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.begin(w, r, wire.AnthropicFile, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	route, err := s.pinned.NativeStateRoute(x, authority, r, "", stateRouteWording)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	form, err := s.pinned.ParseMultipartForm(w, r, authority.ID, s.kernel.Entry.Config.MaxMediaBodyBytes, 1)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	defer form.Cleanup()
	file := form.TakeSingleFile("file")
	if form.Err() != nil || file == nil {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("invalid_request", "Upload exactly one file part.", nil))
		return
	}
	if extra := form.TakeExtensions(); form.Err() != nil || len(extra) != 0 {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("invalid_request", "Anthropic file uploads accept only one file part.", nil))
		return
	}
	form.Disarm()
	defer func() { _ = s.spool.Remove(file.Handle) }()
	p, err := s.pinned.NativeStatePin(r.Context(), x, route, "anthropic")
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	ctx, cancel := s.kernel.Retained.StateDeadline(r.Context(), route)
	defer cancel()
	defer s.kernel.Settle.ResourceSettle(ctx, x, p)
	if e := s.kernel.Limits(x.AdmissionAuthority(authority), p, route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if e := s.kernel.Retained.ReserveStateAndSlot(ctx, x, authority, p, route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	x.Bindings.PinnedHeaders = filesHeaders()
	endpoint, urlErr := kernel.ResourceURL(p.Provider.Connector(), p.Model, "files", filesQuery())
	if urlErr != nil {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved."))
		return
	}
	resp, failure := s.pinned.UploadMultipart(ctx, x, p, endpoint, "", nil, file, false)
	if failure != nil {
		s.kernel.Entry.Refuse(x, w, kernel.UpstreamError(failure))
		return
	}
	defer func() { _ = resp.Body.Close() }()

	body, readErr := resp.ReadBody(s.kernel.Entry.Config.MaxResponseBytes)
	if readErr != nil {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider response could not be read."))
		return
	}
	upstreamID, valid := refs.NativeResourceID(body, s.kernel.Entry.Config.MaxResponseBytes)
	if !valid {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed file object."))
		return
	}
	metadata, state, expires := fileMetadata(body, p.Model)
	resp.Exchange.Complete(kernel.ClassSuccess)
	commitCtx, stopCommit := refs.CommitContext(ctx)
	defer stopCommit()
	res, putErr := s.store.Put(commitCtx, &resources.Resource{
		Kind: resources.KindAnthropicFile, APIKeyID: authority.ID, RouteSlug: route.Slug,
		ProviderID: p.Provider.ID, ProviderRevisionID: p.Provider.RevisionID, RouteRevisionID: route.RevisionID,
		TargetID: p.Target.ID, SlotID: p.Slot.ID, CredentialID: p.Slot.CredentialID,
		UpstreamID: upstreamID, State: state, Metadata: metadata, ExpiresAt: expires,
	})
	if putErr != nil {
		s.kernel.Entry.Refuse(x, w, fault.ServerError(http.StatusInternalServerError, "internal_error", "The file mapping could not be stored."))
		return
	}
	out, _ := refs.RewriteID(body, "id", res.ID)
	s.kernel.Settle.WriteStateJSON(w, x, out, resp.Exchange)
}

func (s surface) fileCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op func(context.Context, *kernel.Run, *resources.Resource, *kernel.Pin) *fault.Error) {
	lookup := pinned.ResourceLookup{
		Kind: resources.KindAnthropicFile, ID: r.PathValue("id"),
		Missing: "No file with this identifier exists for this key.", Unreadable: "The file mapping could not be read.",
	}
	s.pinned.ServeResource(w, r, wire.AnthropicFile, true, s.begin, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority) (resourcehttp.ResourceTarget, *fault.Error) {
		return s.pinned.ResolveStateResource(ctx, x, authority, lookup, "anthropic", use)
	}, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		return op(ctx, x, target.Resource, target.Pin)
	})
}

func (s surface) getFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, res *resources.Resource, p *kernel.Pin) *fault.Error {
		x.Bindings.PinnedHeaders = filesHeaders()
		body, exchange, e := s.pinned.ReadPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: http.MethodGet, Path: "files/" + url.PathEscape(res.UpstreamID), Query: filesQuery(),
			NotFound: func() *fault.Error {
				return s.pinned.TombstoneNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No file with this identifier exists for this key."), nil)
			},
		})
		if e != nil {
			return e
		}
		upstreamID, valid := refs.NativeResourceID(body, s.kernel.Entry.Config.MaxResponseBytes)
		if !valid || upstreamID != res.UpstreamID {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a mismatched file identity.")
		}
		metadata, state, expires := fileMetadata(body, p.Model)
		exchange.Complete(kernel.ClassSuccess)
		if err := s.store.Update(ctx, res.ID, state, metadata, expires); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The file refresh could not be committed.")
		}
		res.Metadata = metadata

		out, err := refs.RewriteID(body, "id", res.ID)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed file object.")
		}
		s.kernel.Settle.WriteStateJSON(w, x, out, exchange)
		return nil
	})
}

func (s surface) deleteFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Run, res *resources.Resource, p *kernel.Pin) *fault.Error {
		x.Bindings.PinnedHeaders = filesHeaders()
		exchange, e := s.pinned.DoPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: http.MethodDelete, Path: "files/" + url.PathEscape(res.UpstreamID), Query: filesQuery(),
			NotFound: func() *fault.Error {
				return s.pinned.TombstoneNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No file with this identifier exists for this key."), nil)
			},
		})
		if e != nil {
			return e
		}
		exchange.Complete(kernel.ClassSuccess)
		if err := s.store.Tombstone(ctx, res.ID); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_resource_unavailable", "The file mapping could not be deleted.")
		}

		s.kernel.Settle.WriteStateJSON(w, x, kernel.MustJSON(map[string]any{"id": res.ID, "type": "file_deleted"}), exchange)
		return nil
	})
}

func (s surface) fileContent(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Run, res *resources.Resource, p *kernel.Pin) *fault.Error {
		x.Bindings.PinnedHeaders = filesHeaders()
		endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, "files/"+url.PathEscape(res.UpstreamID)+"/content", filesQuery())
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
		}
		x.Bindings.PinnedBinary = true
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
		if failure != nil {
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()
		return s.pinned.DeliverStagedResponse(ctx, w, x, resp, resourcehttp.StagedDownload{
			Spool:              s.spool,
			Filename:           "file-content",
			DefaultContentType: "application/octet-stream",
			Label:              "file",
		})
	})
}

func fileMetadata(body []byte, model string) (json.RawMessage, string, *time.Time) {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)
	meta := map[string]json.RawMessage{}
	meta["upstream_model"], _ = json.Marshal(model)
	for _, name := range []string{"filename", "mime_type", "size_bytes", "created_at", "downloadable"} {
		if value, ok := fields[name]; ok {
			meta[name] = value
		}
	}
	encoded, _ := json.Marshal(meta)
	return encoded, "available", nil
}

func (s surface) listFiles(w http.ResponseWriter, r *http.Request) {
	s.listResources(w, r, resources.KindAnthropicFile, wire.AnthropicFile)
}

func validateFilesBeta(header http.Header) *fault.Error {
	param := "anthropic-beta"
	for _, line := range header.Values("Anthropic-Beta") {
		for _, beta := range strings.Split(line, ",") {
			if beta = strings.TrimSpace(beta); beta != "" && beta != "files-api-2025-04-14" {
				return fault.InvalidRequest("invalid_request", "Anthropic-Beta may contain only files-api-2025-04-14 for these endpoints.", &param)
			}
		}
	}
	return nil
}
