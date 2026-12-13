package gemini

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type declaredUpload struct {
	length      int64
	contentType string
	displayName string
	named       bool
}

func (d declaredUpload) startBody() []byte {
	if !d.named {
		return []byte{}
	}
	return kernel.MustJSON(map[string]any{"file": map[string]string{"display_name": d.displayName}})
}

func (d declaredUpload) metadata(model string) map[string]any {
	metadata := map[string]any{"upstream_model": model, "expected_length": d.length, "offset": int64(0)}
	if d.named {
		metadata["display_name"] = d.displayName
	}
	if d.contentType != "" {
		metadata["content_type"] = d.contentType
	}
	return metadata
}

func validateStart(protocol, command, rawLength string, maximum int64) (int64, *fault.Error) {
	if protocol != "resumable" || command != "start" {
		return 0, fault.InvalidRequest("invalid_request", "Gemini files require a resumable start upload.", nil)
	}
	length, err := strconv.ParseInt(rawLength, 10, 64)
	if err != nil || length <= 0 || length > maximum {
		param := "X-Goog-Upload-Header-Content-Length"
		return 0, fault.InvalidRequest("invalid_value", "The upload length must be between 1 byte and the configured media limit.", &param)
	}
	return length, nil
}

func parseStartBody(body []byte) (string, string, bool, *fault.Error) {
	if len(strings.TrimSpace(string(body))) == 0 {
		return "", "", false, nil
	}
	doc, err := oif.ParseJSON(body, oif.Limits{MaxBytes: len(body)})
	if err != nil || doc.Root().Kind() != oif.Object {
		return "", "", false, fault.InvalidRequest("invalid_request", "The start body must be empty or a JSON object.", nil)
	}
	file, present := doc.Root().Lookup("file")
	if !present || file.Kind() == oif.Null {
		return "", "", false, nil
	}
	if file.Kind() != oif.Object {
		return "", "", false, fault.InvalidRequest("invalid_request", "file must be a JSON object.", nil)
	}
	var displayName string
	var named bool
	for _, key := range []string{"displayName", "display_name"} {
		if val, ok := file.Lookup(key); ok && val.Kind() != oif.Null {
			text, valid := val.Text()
			if !valid || len(text) > 512 {
				return "", "", false, fault.InvalidRequest("invalid_value", "file.displayName must be a string of at most 512 bytes.", nil)
			}
			displayName, named = text, true
			break
		}
	}
	var mimeType string
	for _, key := range []string{"mimeType", "mime_type"} {
		if val, ok := file.Lookup(key); ok && val.Kind() != oif.Null {
			if text, valid := val.Text(); valid {
				mimeType = text
			}
			break
		}
	}
	return displayName, mimeType, named, nil
}

func (s stateSurface) startUpload(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.GeminiFile, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	route, err := s.pinned.NativeStateRoute(x, authority, r, "", stateRouteWording)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	declared, err := s.declared(w, r)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	p, err := s.pinned.NativeStatePin(r.Context(), x, route, "gemini")
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	ctx, cancel := s.kernel.Retained.StateDeadline(r.Context(), route)
	defer cancel()
	defer s.kernel.Settle.ResourceSettle(ctx, x, p)
	if err := s.gates(ctx, x, authority, p, route, true); err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	resp, sessionURL, err := s.openSession(ctx, x, p, declared)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	resource, err := s.storeSession(ctx, authority, route, p, declared, sessionURL)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	x.ResponseHeaders(w.Header(), false)
	w.Header().Set("X-Goog-Upload-Status", "active")
	w.Header().Set("X-Goog-Upload-URL", s.kernel.Entry.GatewayOrigin(r)+"/gemini/upload/"+url.PathEscape(resource.ID))
	w.WriteHeader(http.StatusOK)
	s.finishAck(w, x, resp.Exchange)
}

func (s stateSurface) declared(w http.ResponseWriter, r *http.Request) (declaredUpload, *fault.Error) {
	length, err := validateStart(r.Header.Get("X-Goog-Upload-Protocol"), r.Header.Get("X-Goog-Upload-Command"),
		r.Header.Get("X-Goog-Upload-Header-Content-Length"), s.kernel.Entry.Config.MaxMediaBodyBytes)
	if err != nil {
		return declaredUpload{}, err
	}
	body, err := s.pinned.ReadResourceBody(w, r)
	if err != nil {
		return declaredUpload{}, err
	}
	displayName, bodyMIME, named, err := parseStartBody(body)
	if err != nil {
		return declaredUpload{}, err
	}
	if !s.contracts.Encrypted() {
		return declaredUpload{}, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Gemini upload sessions require encrypted resource storage.")
	}
	contentType := r.Header.Get("X-Goog-Upload-Header-Content-Type")
	if contentType == "" {
		contentType = bodyMIME
	}
	return declaredUpload{length: length, contentType: contentType, displayName: displayName, named: named}, nil
}

func (s stateSurface) openSession(ctx context.Context, x *kernel.Run, p *kernel.Pin, declared declaredUpload) (*kernel.PinnedResponse, string, *fault.Error) {
	generationURL, generationErr := transport.Endpoints().URL(p.Provider.Connector(), wire.Gemini, p.Model, false)
	if generationErr != nil {
		return nil, "", fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini upload address could not be resolved.")
	}
	endpoint, originErr := gemini.UploadURL(generationURL, p.Provider.Connector().Model(p.Model), s.kernel.Egress)
	if originErr != nil {
		return nil, "", fault.ServerError(http.StatusBadGateway, "upstream_error", "The Gemini upload address could not be resolved.")
	}
	headers := http.Header{
		"X-Goog-Upload-Protocol":              {"resumable"},
		"X-Goog-Upload-Command":               {"start"},
		"X-Goog-Upload-Header-Content-Length": {strconv.FormatInt(declared.length, 10)},
	}
	if declared.contentType != "" {
		headers.Set("X-Goog-Upload-Header-Content-Type", declared.contentType)
	}
	payload := declared.startBody()
	resp, failure := s.kernel.Retained.PinnedRequest(ctx, x, p, http.MethodPost, endpoint, bytes.NewReader(payload), int64(len(payload)), "application/json", "application/json", headers)
	if failure != nil {
		return nil, "", kernel.UpstreamError(failure)
	}
	sessionURLs := resp.Header.Values("X-Goog-Upload-URL")
	if len(sessionURLs) != 1 {
		return resp, "", fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider did not return one resumable upload URL.")
	}
	if err := gemini.ValidateUploadURL(sessionURLs[0], generationURL, s.kernel.Egress); err != nil {
		return resp, "", fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned an invalid resumable upload URL.")
	}
	resp.Exchange.Complete(kernel.ClassSuccess)
	return resp, sessionURLs[0], nil
}

func (s stateSurface) storeSession(ctx context.Context, authority keyauthority.Authority, route *routing.Route, p *kernel.Pin, declared declaredUpload, sessionURL string) (*resources.Resource, *fault.Error) {
	expires := s.kernel.Entry.Now().Add(min(time.Hour, resources.DurableLifetime))
	id := uuid.Must(uuid.NewV7())
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	resource, err := s.gemini.PutGeminiUploadSession(commitCtx, s.contracts, &resources.Resource{
		UUID: id, Kind: resources.KindGeminiUpload, APIKeyID: authority.ID, RouteSlug: route.Slug,
		ProviderID: p.Provider.ID, ProviderRevisionID: p.Provider.RevisionID, RouteRevisionID: route.RevisionID,
		TargetID: p.Target.ID, SlotID: p.Slot.ID, CredentialID: p.Slot.CredentialID,
		UpstreamID: id.String(), State: "active", Metadata: kernel.MustJSON(declared.metadata(p.Model)), ExpiresAt: &expires,
	}, sessionURL)
	if err != nil {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The upload session could not be stored.")
	}
	return resource, nil
}
