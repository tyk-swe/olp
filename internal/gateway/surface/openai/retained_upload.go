package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"slices"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func retainedFilePurposeOperation(purpose string) string {
	switch purpose {
	case "fine-tune":
		return "fine_tuning"
	case "assistants":
		return "vector_store"
	case "evals":
		return "eval"
	default:
		return "generation"
	}
}

func (s surface) validateRetainedUpload(r *http.Request, a authority.Authority, route *routing.Route, file *staging.Part, purpose string) (string, string, *fault.Error) {
	operation := retainedFilePurposeOperation(purpose)
	if !a.Policy.AllowProviderState {
		return "", "", refs.ProviderStateForbidden()
	}
	if !slices.Contains(route.Operations, operation) {
		return "", "", fault.InvalidRequest("unsupported_parameter", "This file purpose requires a route which permits the corresponding native operation.", nil)
	}
	if file.Size > s.kernel.Entry.Config.MaxBodyBytes {
		return "", "", fault.InvalidRequest("unsupported_parameter", "Native retained uploads require one bounded file and a supported purpose.", nil)
	}
	idempotency := r.Header.Get("Idempotency-Key")
	if len(idempotency) > 128 {
		return "", "", fault.InvalidRequest("invalid_idempotency_key", "Idempotency-Key must be at most 128 bytes.", nil)
	}
	if idempotency == "" {
		return operation, uuid.NewString(), nil
	}
	return operation, idempotency, nil
}

func (s surface) uploadRetainedFile(w http.ResponseWriter, r *http.Request, x *kernel.Run, a authority.Authority, route *routing.Route, file *staging.Part, purpose string, extra map[string]string) {
	status := http.StatusInternalServerError
	var p *kernel.Pin
	defer func() {
		s.kernel.Settle.Finish(x, nil, status)
		s.kernel.Settle.SettlePinnedAdmission(r.Context(), x, p)
	}()
	fail := func(err *fault.Error) {
		copy := *err
		copy.NoRetry = true
		x.Accounting.Failure = &copy
		status = err.Status
		fault.WriteSurfaceError(w, &copy, "openai")
	}
	operation, idempotency, valErr := s.validateRetainedUpload(r, a, route, file, purpose)
	if valErr != nil {
		fail(valErr)
		return
	}
	x.BeginRetainedUpload(operation)
	ctx, cancel := s.kernel.Retained.StateDeadline(r.Context(), route)
	defer cancel()
	body, contentType, encodeErr := s.retainedUploadBody(file, purpose, extra)
	if encodeErr != nil {
		fail(fault.InvalidRequest("invalid_request", "The bounded native upload could not be read.", nil))
		return
	}
	e := retained.Endpoint{Family: retained.Family{Operation: operation, Surface: "openai", Kind: resources.KindFile, Identity: "id", Collection: "data", Path: "/v1/files"}, Action: "create", Method: http.MethodPost, Pattern: "/v1/files"}
	digest, digestErr := s.retained.DigestBody(e, route.Slug, body, contentType)
	if digestErr != nil {
		fail(digestErr)
		return
	}
	submission := resources.Submission{Operation: operation + ":file", Key: idempotency, Digest: digest}
	prior, lookupErr := s.lifecycle.LookupLifecycle(ctx, x.Caller.KeyID(), submission)
	if errors.Is(lookupErr, resources.ErrSubmissionConflict) {
		fail(fault.ServerError(409, "idempotency_conflict", "This submission identity is already bound to another upload."))
		return
	}
	if lookupErr == nil {
		w.Header().Set("X-OLP-Resource-ID", prior.ID)
		fail(fault.ServerError(409, "submission_exists", "This upload already exists; inspect X-OLP-Resource-ID instead of recreating it."))
		return
	}
	if !errors.Is(lookupErr, resources.ErrNotFound) {
		fail(fault.ServerError(503, "provider_state_unavailable", "The file submission could not be read."))
		return
	}
	var err *fault.Error
	p, err = s.kernel.Retained.SelectPinSurface(ctx, x, route, operation, "openai", "unary", func(provider *routing.Provider, model string) bool {
		return provider.Connector().NativeOpenAI() && provider.CredentialSource != "caller" && provider.Supports(model, operation, "openai", "unary") && provider.Connector().Supports(operation, "openai", "unary")
	})
	if err != nil {
		fail(err)
		return
	}
	if err := s.kernel.Retained.AdmitRetainedRequest(ctx, x, a, p, route, false); err != nil {
		fail(err)
		return
	}
	version := retained.Revision
	meta, _ := json.Marshal(struct {
		UpstreamModel string `json:"upstream_model"`
		FileOperation string `json:"file_operation"`
		Purpose       string `json:"purpose"`
		Bytes         int64  `json:"bytes"`
		Filename      string `json:"filename"`
		UploadDigest  string `json:"upload_digest"`
	}{
		UpstreamModel: p.Model, FileOperation: operation, Purpose: purpose,
		Bytes: file.Size, Filename: file.Filename, UploadDigest: file.Digest,
	})
	candidate := &resources.Resource{Kind: resources.KindFile, APIKeyID: x.Caller.KeyID(), RouteSlug: route.Slug, RouteRevisionID: route.RevisionID, ProviderID: p.Provider.ID, ProviderRevisionID: p.Provider.RevisionID, TargetID: p.Target.ID, SlotID: p.Slot.ID, CredentialID: p.Slot.CredentialID, ContractVersion: &version, Metadata: meta}
	lifecycle, prepareErr := s.lifecycle.BeginCreate(ctx, candidate, submission)
	if errors.Is(prepareErr, resources.ErrSubmissionConflict) {
		fail(fault.ServerError(409, "idempotency_conflict", "This submission identity is already bound to another upload."))
		return
	}
	if prepareErr != nil {
		fail(fault.ServerError(503, "provider_state_unavailable", "The file submission could not be committed."))
		return
	}
	w.Header().Set("X-OLP-Resource-ID", lifecycle.Resource().ID)
	if lifecycle.Existing() {
		fail(fault.ServerError(409, "submission_exists", "This upload already exists; inspect X-OLP-Resource-ID instead of recreating it."))
		return
	}
	endpoint, endpointErr := p.Provider.Connector().ResourceURL(p.Model, "files", nil)
	if endpointErr != nil {
		fail(pinned.PinUnavailable())
		return
	}
	if err := lifecycle.Dispatch(ctx); err != nil {
		fail(fault.ServerError(503, "provider_state_unavailable", "The file submission could not be fenced."))
		return
	}
	defer s.pinned.SettleFence(r.Context(), lifecycle.Close)
	status = s.retained.Dispatch(w, r.WithContext(ctx), resourcehttp.RetainedDispatchRequest{
		Call: x, Pin: p, Endpoint: e, Resource: lifecycle.Resource(), URL: endpoint, Body: body, ContentType: contentType, Lifecycle: lifecycle, Fail: fail,
	})
}

func (s surface) retainedUploadBody(file *staging.Part, purpose string, extra map[string]string) ([]byte, string, error) {
	opened, err := s.spool.Open(file.Handle)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = opened.File.Close() }()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("purpose", purpose); err != nil {
		return nil, "", err
	}
	for name, value := range extra {
		if err := writer.WriteField(name, value); err != nil {
			return nil, "", err
		}
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": file.Filename}))
	contentType := file.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", err
	}
	n, err := io.Copy(part, io.LimitReader(opened.File, s.kernel.Entry.Config.MaxBodyBytes+1))
	if err != nil || n != file.Size || n > s.kernel.Entry.Config.MaxBodyBytes {
		return nil, "", resources.ErrContract
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), writer.FormDataContentType(), nil
}
