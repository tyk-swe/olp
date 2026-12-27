package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type uploadFields struct {
	purpose string
	file    *staging.Part
	extra   map[string]string
}

type strictUploadSource struct {
	document  []byte
	fileFirst bool
}

type providerUpload struct {
	file     *staging.Part
	purpose  string
	extra    map[string]string
	manifest batch.Manifest
}

type strictBatchContract struct {
	serving  oif.ServingIdentity
	endpoint string
	items    int
}

type providerFile struct {
	body       []byte
	upstreamID string
	exchange   *kernel.PinnedExchange
}

type batchFileUpload struct {
	surface
	x                *kernel.Run
	authority        keyauthority.Authority
	route            *routing.Route
	pin              *kernel.Pin
	adapter          connectors.BatchAdapter
	fields           uploadFields
	source           strictUploadSource
	guardrailSummary *batch.GuardrailSummary
}

func (s surface) uploadFile(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.File, false)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	route, e := uploadRoute(r, x)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if e := s.admitUpload(x, authority, route); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	form, e := s.pinned.ParseMultipartForm(w, r, authority.ID, s.kernel.Entry.Config.MaxMediaBodyBytes, 1)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	defer form.Cleanup()
	fields, e := readUploadFields(form)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if fields.purpose != "batch" {
		if e := x.GuardrailSurfaceGate(route); e != nil {
			s.kernel.Entry.Refuse(x, w, e)
			return
		}
		s.uploadRetainedFile(w, r, x, authority, route, fields.file, fields.purpose, fields.extra)
		return
	}
	s.uploadBatchFile(w, r, x, authority, route, form, fields)
}

func uploadRoute(r *http.Request, x *kernel.Run) (*routing.Route, *fault.Error) {
	slug := strings.TrimSpace(r.Header.Get(kernel.StateRouteHeader))
	if slug == "" {
		return nil, fault.InvalidRequest("missing_required_parameter", "X-OLP-Route is required for file uploads.", nil)
	}
	route, suffix, ok := x.Snapshot().ResolveBoundRoute(slug)
	if !ok {
		return nil, fault.ModelNotFound(slug)
	}
	x.Plan.Leg.BindRoute(&route, suffix)
	return &route, nil
}

func (s surface) admitUpload(x *kernel.Run, authority keyauthority.Authority, route *routing.Route) *fault.Error {
	if x.Plan.Strict() && !authority.Policy.AllowProviderState {
		return refs.ProviderStateForbidden()
	}
	if !authority.Allows("inference", route.Slug, route.ProjectID, s.kernel.Entry.Now()) {
		return fault.PermissionError("route_forbidden", "This API key is not allowed to use the model `"+route.Slug+"`.")
	}
	return nil
}

func readUploadFields(form *staging.Form) (uploadFields, *fault.Error) {
	fields := uploadFields{purpose: form.Required("purpose"), file: form.TakeSingleFile("file"), extra: form.TakeExtensions()}
	if err := form.Err(); err != nil {
		return uploadFields{}, fault.InvalidRequest("invalid_request", err.Error(), nil)
	}
	if fields.file == nil {
		return uploadFields{}, fault.InvalidRequest("missing_required_parameter", "The file field must carry one file.", nil)
	}
	return fields, nil
}

func (s surface) uploadBatchFile(w http.ResponseWriter, r *http.Request, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, form *staging.Form, fields uploadFields) {
	if !slices.Contains(route.Operations, "batch") {
		s.kernel.Entry.Refuse(x, w, fault.InvalidRequest("invalid_request", "The model `"+route.Slug+"` does not allow batch operations.", nil))
		return
	}
	if x.Plan.Strict() && !s.contracts.Encrypted() {
		s.kernel.Entry.Refuse(x, w, refs.ProviderStateForbidden())
		return
	}
	source, e := readStrictUploadSource(x, r, form, fields)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	form.Disarm()
	originalFile := fields.file
	defer s.unstage(originalFile, "file upload cleanup failed")
	fields, source, guardrailSummary, e := s.applyBatchUploadGuardrails(r.Context(), r, x, authority, route, form, fields, source)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if fields.file != originalFile {
		defer s.unstage(fields.file, "guardrail-scanned batch spool cleanup failed")
	}
	p, e := s.batchUploadPin(r.Context(), x, route)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	adapter, _ := p.Provider.Connector().FilesBatchesAdapter()
	u := batchFileUpload{
		surface: s, x: x, authority: authority, route: route, pin: p,
		adapter: adapter, fields: fields, source: source, guardrailSummary: guardrailSummary,
	}
	sending, e := u.translated(r.Context())
	if e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	if sending.file != fields.file {
		defer s.unstage(sending.file, "translated batch spool cleanup failed")
	}
	contract, e := u.contract()
	if e != nil {
		s.kernel.Settle.ReleaseHold(r.Context(), p.Hold)
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	ctx, cancel := s.kernel.Retained.StateDeadline(r.Context(), route)
	defer cancel()
	defer s.kernel.Settle.ResourceSettle(ctx, x, p)
	if e := s.kernel.Retained.ReserveState(ctx, x, authority, time.Duration(route.OverallTimeout)*time.Millisecond); e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	sent, e := u.send(ctx, sending)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	kept, e := u.keep(ctx, sending.manifest, contract, sent)
	if e != nil {
		s.kernel.Entry.Refuse(x, w, e)
		return
	}
	out, err := u.object(r.Context(), sent.body, kept)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, malformedFileObject())
		return
	}
	s.kernel.Settle.WriteStateJSON(w, x, out, sent.exchange)
}

func (s surface) unstage(part *staging.Part, warning string) {
	if err := s.spool.Remove(part.Handle); err != nil {
		s.kernel.Log.Warn(warning, "error", err)
	}
}

func (s surface) applyBatchUploadGuardrails(ctx context.Context, r *http.Request, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, form *staging.Form, fields uploadFields, source strictUploadSource) (uploadFields, strictUploadSource, *batch.GuardrailSummary, *fault.Error) {
	scannedFile, guardrailSummary, e := s.scanBatchUploadGuardrails(ctx, r, x, authority, route, fields.file)
	if e != nil {
		return fields, source, nil, e
	}
	if scannedFile != fields.file {
		fields.file = scannedFile
		source, e = readStrictUploadSource(x, r, form, fields)
		if e != nil {
			s.unstage(scannedFile, "guardrail-scanned batch spool cleanup failed")
			return fields, source, nil, e
		}
	}
	return fields, source, guardrailSummary, nil
}

func (s surface) scanBatchUploadGuardrails(ctx context.Context, r *http.Request, x *kernel.Run, authority keyauthority.Authority, route *routing.Route, file *staging.Part) (*staging.Part, *batch.GuardrailSummary, *fault.Error) {
	engine := x.Snapshot().GuardrailEngine(route.Slug, authority.ID)
	if engine == nil || !engine.HasPhase(guardrail.Input) {
		return file, nil, nil
	}
	action := batch.DefaultGuardrailAction(engine, guardrail.Input)
	if raw := r.Header.Get(batch.HeaderBatchGuardrailAction); raw != "" {
		parsed, ok := batch.ParseGuardrailAction(raw)
		if !ok {
			return nil, nil, fault.InvalidRequest("invalid_request", "X-OLP-Batch-Guardrail-Action must be block_batch, drop_line, redact_line, or monitor.", new(batch.HeaderBatchGuardrailAction))
		}
		action = parsed
	}
	var summary batch.GuardrailSummary
	panicFault := fault.ServerError(http.StatusInternalServerError, "internal_error", "The batch file could not be scanned by guardrails.")
	artifact, openFailed, spoolErr, scanErr := s.transformSpool(ctx, file, file.Limit, "batch input guardrail scan", panicFault, func(in io.Reader, out *io.PipeWriter) error {
		var err error
		summary, err = batch.ScanJSONLInput(ctx, in, out, engine, batch.ScanOptions{
			Route:  route.Slug,
			Action: action,
		})
		return err
	})
	if openFailed {
		return nil, nil, fault.ServerError(http.StatusInternalServerError, "media_content_unavailable", "The uploaded batch file could not be read.")
	}
	if errors.Is(scanErr, guardrails.ErrBlocked) {
		return nil, nil, fault.Guardrail(guardrails.ErrBlocked)
	}
	if spoolErr != nil || scanErr != nil {
		if failure, ok := errors.AsType[*fault.Error](scanErr); ok {
			return nil, nil, failure
		}
		return nil, nil, fault.InvalidRequest("invalid_request", "The batch file could not be scanned by guardrails.", new("file"))
	}
	if summary.DroppedLines == 0 && summary.RedactedLines == 0 {
		_ = s.spool.Remove(artifact.Handle)
		return file, &summary, nil
	}
	if summary.DroppedLines > 0 && (summary.ScannedLines <= summary.DroppedLines || artifact.ContentLength == 0) {
		_ = s.spool.Remove(artifact.Handle)
		return nil, nil, fault.Guardrail(guardrails.ErrBlocked)
	}
	return &staging.Part{
		Handle: artifact.Handle, Digest: artifact.Digest, Filename: file.Filename,
		ContentType: artifact.ContentType, Size: artifact.ContentLength, Limit: file.Limit,
	}, &summary, nil
}

func malformedFileObject() *fault.Error {
	return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider returned a malformed file object.")
}

type strictSourceField struct {
	Name  string             `json:"name"`
	Value string             `json:"value,omitempty"`
	Asset *refs.DurableAsset `json:"asset,omitempty"`
}

func isBatchUploadExtraAllowed(name string) bool {
	return name == "expires_after" || strings.HasPrefix(name, "expires_after[")
}

func readStrictUploadSource(x *kernel.Run, _ *http.Request, form *staging.Form, fields uploadFields) (strictUploadSource, *fault.Error) {
	if !x.Plan.Strict() {
		return strictUploadSource{}, nil
	}
	parts, normalized := form.SourceFields()
	file := fields.file
	for name := range fields.extra {
		if !isBatchUploadExtraAllowed(name) {
			return strictUploadSource{}, fault.InvalidRequest("target_capability", "Strict batch file upload requires one purpose=batch and one file field with supported options.", nil)
		}
	}
	if normalized || len(parts) != 2+len(fields.extra) || strings.ContainsAny(file.Filename, "\"\\\r\n") {
		return strictUploadSource{}, fault.InvalidRequest("target_capability", "Strict batch file upload requires one purpose=batch and one file field with supported options.", nil)
	}
	contentType := cmp.Or(file.ContentType, "application/octet-stream")
	ordered := make([]strictSourceField, len(parts))
	for i, part := range parts {
		if text, ok := part.Value.(staging.Text); ok {
			ordered[i] = strictSourceField{Name: part.Name, Value: string(text)}
			continue
		}
		ordered[i] = strictSourceField{Name: part.Name, Asset: &refs.DurableAsset{SHA256: file.Digest, Filename: file.Filename, ContentType: contentType, Size: file.Size}}
	}
	return strictUploadSource{document: kernel.MustJSON(ordered), fileFirst: parts[0].Name == "file"}, nil
}

func (s surface) batchUploadPin(ctx context.Context, x *kernel.Run, route *routing.Route) (*kernel.Pin, *fault.Error) {
	p, e := s.kernel.Retained.SelectPin(ctx, x, route, "batch", "unary")
	if e != nil {
		return nil, cmp.Or(vendorBatchRefusal(x, route), e)
	}
	if !x.Plan.Strict() {
		return p, nil
	}
	if refusal := strictBatchTargetRefusal(p); refusal != nil {
		s.kernel.Settle.ReleaseHold(ctx, p.Hold)
		return nil, refusal
	}
	return p, nil
}

func (u batchFileUpload) translated(ctx context.Context) (providerUpload, *fault.Error) {
	file, extra := u.fields.file, u.fields.extra
	if !u.adapter.Managed() && (u.adapter != connectors.BatchOpenAI || u.x.Plan.Strict()) {
		return providerUpload{file: file, purpose: "batch", extra: extra}, nil
	}
	if u.adapter != connectors.BatchOpenAI {
		for name := range extra {
			if !isBatchUploadExtraAllowed(name) {
				return providerUpload{}, fault.InvalidRequest("unsupported_parameter", "Managed batch uploads require purpose=batch and supported options.", new(name))
			}
		}
	}
	translated, manifest, e := u.translateManagedBatchInput(ctx, u.pin, u.route, file, u.adapter)
	if e != nil {
		return providerUpload{}, e
	}
	if u.adapter == connectors.BatchTogether {
		return providerUpload{file: translated, purpose: "batch-api", extra: map[string]string{"file_name": file.Filename, "file_type": "jsonl"}, manifest: manifest}, nil
	}
	if u.adapter != connectors.BatchOpenAI {
		return providerUpload{file: translated, purpose: "batch", manifest: manifest}, nil
	}
	return providerUpload{file: translated, purpose: "batch", extra: extra, manifest: manifest}, nil
}

func (u batchFileUpload) contract() (strictBatchContract, *fault.Error) {
	if !u.x.Plan.Strict() {
		return strictBatchContract{}, nil
	}
	template, ok := u.x.Snapshot().DurableTemplate(u.route, u.pin.Target.ID)
	if !ok {
		return strictBatchContract{}, fault.InvalidRequest("target_capability", "The selected target has no strict batch contract.", nil)
	}
	endpoint, items, err := u.validateBatchInput(u.fields.file, u.pin.Model, &u.pin.Provider, u.route)
	if err != nil {
		return strictBatchContract{}, fault.InvalidRequest("target_capability", "The batch file has an unqualified item, duplicate identity, or mixed endpoint.", new("file"))
	}
	return strictBatchContract{serving: template.Serving(), endpoint: endpoint, items: items}, nil
}

func (u batchFileUpload) send(ctx context.Context, sending providerUpload) (providerFile, *fault.Error) {
	s, p := u.kernel, u.pin
	if u.adapter == connectors.BatchGeminiManaged {
		return u.uploadGeminiManagedFile(ctx, u.x, p, sending.file)
	}
	filePath := "files"
	if u.adapter == connectors.BatchTogether {
		filePath = "files/upload"
	}
	endpoint, err := p.Provider.Connector().ResourceURL(p.Model, filePath, nil)
	if err != nil {
		return providerFile{}, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	resp, failure := u.pinned.UploadMultipart(ctx, u.x, p, endpoint, sending.purpose, sending.extra, sending.file, u.source.fileFirst)
	if failure != nil {
		return providerFile{}, kernel.UpstreamError(failure)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := resp.ReadBody(s.Entry.Config.MaxResponseBytes)
	if err != nil {
		return providerFile{}, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider response could not be read.")
	}
	if u.x.Plan.Strict() {
		_, upstreamID, err := strictResult(body, "")
		if err != nil {
			return providerFile{}, fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider returned an invalid native file result.")
		}
		return providerFile{body: body, upstreamID: upstreamID, exchange: resp.Exchange}, nil
	}
	upstreamID, valid := refs.NativeResourceID(body, s.Entry.Config.MaxResponseBytes)
	if !valid {
		return providerFile{}, malformedFileObject()
	}
	return providerFile{body: body, upstreamID: upstreamID, exchange: resp.Exchange}, nil
}

func (u batchFileUpload) keep(ctx context.Context, manifest batch.Manifest, contract strictBatchContract, sent providerFile) (*resources.Resource, *fault.Error) {
	p := u.pin
	provided, state, expires := retainedFileMetadata(sent.body, p.Model)
	metadata, err := uploadedFileMetadata(provided, sent.body, u.adapter, manifest, u.guardrailSummary)
	if err != nil {
		return nil, malformedFileObject()
	}
	sent.exchange.Complete(kernel.ClassSuccess)
	commitCtx, stopCommit := refs.CommitContext(ctx)
	defer stopCommit()
	if !u.x.Plan.Strict() {
		kept, err := u.store.Put(commitCtx, u.resource(resources.KindFile, sent.upstreamID, state, metadata, expires, nil))
		if err != nil {
			return nil, unstoredFileMapping()
		}
		return kept, nil
	}
	version := resources.DurableContractVersion
	payload, err := json.Marshal(u.durableDocument(version, contract, sent.body))
	if err != nil {
		return nil, pinned.DurableError(err)
	}
	strict := u.resource(resources.KindStrictFile, sent.upstreamID, state, pinned.DurableMetadata(p.Model), u.pinned.DurableExpiry(expires), &version)
	kept, err := u.contracts.PutDurableContract(commitCtx, strict, payload)
	if err != nil {
		return nil, unstoredFileMapping()
	}
	return kept, nil
}

func (u batchFileUpload) durableDocument(version string, contract strictBatchContract, result []byte) refs.DurableDocument {
	file := u.fields.file
	return refs.DurableDocument{
		Version: version,
		Source:  u.source.document,
		Result:  result,
		Binding: u.pin.Model,
		Serving: contract.serving,
		Asset: &refs.DurableAsset{
			SHA256:      file.Digest,
			Filename:    file.Filename,
			ContentType: file.ContentType,
			Size:        file.Size,
			Endpoint:    contract.endpoint,
			ItemCount:   contract.items,
		},
	}
}

func (u batchFileUpload) resource(kind, upstreamID, state string, metadata json.RawMessage, expires *time.Time, version *string) *resources.Resource {
	p := u.pin
	return &resources.Resource{
		Kind:               kind,
		APIKeyID:           u.authority.ID,
		RouteSlug:          u.route.Slug,
		ProviderID:         p.Provider.ID,
		ProviderRevisionID: p.Provider.RevisionID,
		RouteRevisionID:    u.route.RevisionID,
		TargetID:           p.Target.ID,
		SlotID:             p.Slot.ID,
		CredentialID:       p.Slot.CredentialID,
		UpstreamID:         upstreamID,
		State:              state,
		Metadata:           metadata,
		ExpiresAt:          expires,
		ContractVersion:    version,
	}
}

func unstoredFileMapping() *fault.Error {
	return fault.ServerError(http.StatusInternalServerError, "internal_error", "The file mapping could not be stored.")
}

func (u batchFileUpload) object(ctx context.Context, body []byte, kept *resources.Resource) ([]byte, error) {
	if u.x.Plan.Strict() {
		return durableProjection(body, kept.ID, nil)
	}
	if u.adapter.Managed() {
		return u.fileObject(ctx, kept)
	}
	return refs.RewriteID(body, "id", kept.ID)
}
