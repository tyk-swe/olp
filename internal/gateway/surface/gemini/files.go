package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s stateSurface) gates(ctx context.Context, x *kernel.Call, authority keyauthority.Authority, p *kernel.Pin, route *routing.Route, newWork bool) *fault.Error {
	if newWork {
		if err := s.kernel.Services.UnboundedPinLimits(x.AdmissionAuthority(authority), p, route); err != nil {
			return err
		}
		if err := x.GuardrailSurfaceGate(route); err != nil {
			return err
		}
	}
	return s.kernel.Retained.ReserveStateAndSlot(ctx, x, authority, p, route)
}

func fileMetadata(body []byte, model string) (json.RawMessage, string, *time.Time, error) {
	var file map[string]json.RawMessage
	if json.Unmarshal(body, &file) != nil || file == nil {
		return nil, "", nil, errors.New("malformed Gemini file")
	}
	nameRaw := file["name"]
	var name string
	if json.Unmarshal(nameRaw, &name) != nil {
		return nil, "", nil, errors.New("Gemini file has no name")
	}
	if _, err := gemini.FileID(name); err != nil {
		return nil, "", nil, err
	}
	metadata := map[string]json.RawMessage{"upstream_model": kernel.MustJSON(model)}
	for field, value := range file {
		if field != "upstream_model" && field != "batch_manifest" {
			metadata[field] = value
		}
	}
	state := "ACTIVE"
	if raw := file["state"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &state)
	}
	var expires *time.Time
	if raw := file["expirationTime"]; len(raw) > 0 && string(raw) != "null" {
		var timestamp string
		if json.Unmarshal(raw, &timestamp) == nil {
			parsed, err := time.Parse(time.RFC3339Nano, timestamp)
			if err != nil {
				return nil, "", nil, errors.New("Gemini file expiration is malformed")
			}
			expires = &parsed
		}
	}
	encoded, err := json.Marshal(metadata)
	return encoded, state, expires, err
}

func projectFile(body []byte, localID, origin string) ([]byte, error) {
	var file map[string]json.RawMessage
	if json.Unmarshal(body, &file) != nil || file == nil {
		return nil, errors.New("malformed Gemini file projection")
	}
	delete(file, "upstream_model")
	delete(file, "batch_manifest")
	localName := "files/" + localID
	file["name"], _ = json.Marshal(localName)
	if raw, exists := file["uri"]; exists && string(raw) != "null" {
		file["uri"], _ = json.Marshal(origin + "/gemini/v1beta/files/" + url.PathEscape(localID))
	}
	if raw, exists := file["downloadUri"]; exists && string(raw) != "null" {
		file["downloadUri"], _ = json.Marshal(origin + "/gemini/download/v1beta/files/" + url.PathEscape(localID) + ":download?alt=media")
	}
	return json.Marshal(file)
}

func (s stateSurface) fileCall(w http.ResponseWriter, r *http.Request, use pinned.RetainedUse, op geminiStateResourceCall) {
	s.stateResourceCall(w, r, geminiStateResource{family: wire.GeminiFile, kind: resources.KindGeminiFile, prefix: "files/", noun: "file", plural: "files"}, use, op)
}

func (s stateSurface) getFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Call, _ keyauthority.Authority, res *resources.Resource, p *kernel.Pin) *fault.Error {
		body, exchange, e := s.pinned.ReadPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: http.MethodGet, Path: "files/" + url.PathEscape(res.UpstreamID),
			AddressMessage: "The Gemini file address could not be resolved.", ReadMessage: "The Gemini file response could not be read.",
			NotFound: func() *fault.Error {
				return s.pinned.TombstoneNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No Gemini file with this name exists for this key."), nil)
			},
		})
		if e != nil {
			return e
		}
		metadata, state, expires, err := fileMetadata(body, p.Model)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider returned an invalid Gemini file.")
		}
		var object map[string]json.RawMessage
		var upstreamName string
		if json.Unmarshal(body, &object) != nil || json.Unmarshal(object["name"], &upstreamName) != nil {
			return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider returned an invalid Gemini file name.")
		}
		upstreamID, idErr := gemini.FileID(upstreamName)
		if idErr != nil || upstreamID != res.UpstreamID {
			return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider returned a mismatched Gemini file name.")
		}
		exchange.Complete(kernel.ClassSuccess)
		var previous, fields map[string]json.RawMessage
		_ = json.Unmarshal(res.Metadata, &previous)
		_ = json.Unmarshal(metadata, &fields)
		if manifest, ok := previous["batch_manifest"]; ok {
			fields["batch_manifest"] = manifest
			metadata = kernel.MustJSON(fields)
		}
		if err := s.store.Update(ctx, res.ID, state, metadata, expires); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini file metadata could not be refreshed.")
		}
		projected, err := projectFile(body, res.ID, s.kernel.Entry.GatewayOrigin(r))
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Gemini file could not be projected.")
		}
		s.kernel.Settle.WriteStateJSON(w, x, projected, exchange)
		return nil
	})
}

func (s stateSurface) deleteFile(w http.ResponseWriter, r *http.Request) {
	s.fileCall(w, r, pinned.RetainedHousekeeping, func(ctx context.Context, x *kernel.Call, _ keyauthority.Authority, res *resources.Resource, p *kernel.Pin) *fault.Error {
		if res.ParentID != nil {
			if err := s.pinned.RequireBatchEvidenceSettled(ctx, *res.ParentID); err != nil {
				return err
			}
		}
		exchange, e := s.pinned.DoPinnedResource(ctx, x, p, resourcehttp.PinnedResourceRequest{
			Method: http.MethodDelete, Path: "files/" + url.PathEscape(res.UpstreamID), AddressMessage: "The Gemini file address could not be resolved.",
			NotFound: func() *fault.Error {
				return s.pinned.TombstoneNotFound(ctx, res.ID, fault.NotFoundError("not_found", "No Gemini file with this name exists for this key."), nil)
			},
		})
		if e != nil {
			return e
		}
		exchange.Complete(kernel.ClassSuccess)
		if err := s.store.Tombstone(ctx, res.ID); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini file could not be tombstoned.")
		}
		s.kernel.Settle.WriteStateJSON(w, x, []byte(`{}`), exchange)
		return nil
	})
}

func (s stateSurface) listFiles(w http.ResponseWriter, r *http.Request) {
	s.listStateResources(w, r, geminiStateList{
		family: wire.GeminiFile, kind: resources.KindGeminiFile, noun: "file", responseKey: "files", cursor: filePageCursor,
		project: func(_ context.Context, row *resources.Resource) ([]byte, *fault.Error) {
			var metadata map[string]json.RawMessage
			if json.Unmarshal(row.Metadata, &metadata) != nil {
				return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "A Gemini file could not be projected.")
			}
			body, _ := json.Marshal(metadata)
			file, err := projectFile(body, row.ID, s.kernel.Entry.GatewayOrigin(r))
			if err != nil {
				return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "A Gemini file could not be projected.")
			}
			return file, nil
		},
	})
}

func downloadURL(cfg connectors.Config, model, fileID string) (string, error) {
	generation, err := transport.Endpoints().URL(cfg, wire.Gemini, model, false)
	if err != nil {
		return "", err
	}
	return gemini.DownloadURL(generation, fileID)
}

func (s stateSurface) downloadFile(w http.ResponseWriter, r *http.Request) {
	localID, action, ok := strings.Cut(r.PathValue("action"), ":")
	if !ok || action != "download" || localID == "" {
		x, _, admitted := s.kernel.Entry.StateBegin(w, r, wire.GeminiFile, true)
		if admitted {
			defer s.kernel.Gate.Release(r.Context())
			s.kernel.Entry.Refuse(x, w, fault.NotFoundError("not_found", "Unknown Gemini file action."))
		}
		return
	}
	r.SetPathValue("name", localID)
	s.fileCall(w, r, pinned.RetainedRetrieval, func(ctx context.Context, x *kernel.Call, _ keyauthority.Authority, res *resources.Resource, p *kernel.Pin) *fault.Error {
		endpoint, err := downloadURL(p.Provider.Connector(), p.Model, res.UpstreamID)
		if err != nil {
			return fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini download address could not be resolved.")
		}
		x.PinnedBinary = true
		resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
		if failure != nil {
			return kernel.UpstreamError(failure)
		}
		defer func() { _ = resp.Body.Close() }()
		return s.pinned.DeliverStagedResponse(ctx, w, x, resp, resourcehttp.StagedDownload{
			Spool:              s.spool,
			Filename:           "gemini-file",
			DefaultContentType: "application/octet-stream",
			Label:              "Gemini download",
		})
	})
}

func filePageCursor(query url.Values) (int, string, *fault.Error) {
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
	if token != "" && !strings.HasPrefix(token, pinned.RetainedListCursorPrefix) && !gemini.ValidFileID(token) {
		param := "pageToken"
		return 0, "", fault.InvalidRequest("invalid_value", "pageToken must be a local Gemini file identifier.", &param)
	}
	return pageSize, token, nil
}
