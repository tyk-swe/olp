package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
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
	"github.com/tyk-swe/olp/internal/usage"
)

type uploadCommand struct {
	upload   bool
	finalize bool
	query    bool
	cancel   bool
}

func parseCommand(value string) (uploadCommand, *fault.Error) {
	parts := strings.Split(value, ",")
	tokens := make([]string, 0, len(parts))
	for _, part := range parts {
		if token := strings.TrimSpace(part); token != "" {
			tokens = append(tokens, token)
		}
	}
	switch strings.Join(tokens, ", ") {
	case "query":
		return uploadCommand{query: true}, nil
	case "cancel":
		return uploadCommand{cancel: true}, nil
	case "upload":
		return uploadCommand{upload: true}, nil
	case "finalize":
		return uploadCommand{finalize: true}, nil
	case "upload, finalize", "finalize, upload":
		return uploadCommand{upload: true, finalize: true}, nil
	default:
		param := "X-Goog-Upload-Command"
		return uploadCommand{}, fault.InvalidRequest("invalid_value", "The upload command must be upload, finalize, upload, finalize, query, or cancel.", &param)
	}
}

func parseOffset(value string) (int64, *fault.Error) {
	offset, err := strconv.ParseInt(value, 10, 64)
	if err != nil || offset < 0 {
		param := "X-Goog-Upload-Offset"
		return 0, fault.InvalidRequest("invalid_value", "The upload offset must be a non-negative integer.", &param)
	}
	return offset, nil
}

func validateChunk(expected, stored, offset, length int64, finalize bool) *fault.Error {
	if offset != stored {
		param := "X-Goog-Upload-Offset"
		return fault.InvalidRequest("invalid_value", "The upload offset does not match the stored session offset.", &param)
	}
	if expected <= 0 || stored < 0 || stored > expected || length < 0 || length > expected-stored {
		param := "Content-Length"
		return fault.InvalidRequest("invalid_value", "The upload chunk exceeds the remaining declared file length.", &param)
	}
	if finalize && stored+length != expected {
		param := "Content-Length"
		return fault.InvalidRequest("invalid_value", "The final upload chunk must complete the declared file length.", &param)
	}
	return nil
}

func acknowledge(w http.ResponseWriter, x *kernel.Run, offset int64, state string) {
	x.ResponseHeaders(w.Header(), false)
	w.Header().Set("X-Goog-Upload-Status", state)
	w.Header().Set("X-Goog-Upload-Size-Received", strconv.FormatInt(offset, 10))
	w.WriteHeader(http.StatusOK)
}

func (s stateSurface) markFailed(ctx context.Context, resource *resources.Resource) {
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	if err := s.store.Update(commitCtx, resource.ID, "failed", nil, nil); err != nil {
		s.kernel.Log.Warn("Gemini upload session failure could not be recorded", "resource_id", resource.ID, "error", err)
	}
}

func (s stateSurface) finishAck(w http.ResponseWriter, x *kernel.Run, exchange *kernel.PinnedExchange) {
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	if err := controller.Flush(); err != nil {
		if exchange != nil {
			exchange.Delivery(usage.ClientUnobserved)
		}
		x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "client_delivery_failed", "The upload acknowledgement could not be delivered.")
		s.kernel.Settle.Finish(x, &kernel.Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: true}, 0)
		return
	}
	if exchange != nil {
		exchange.Delivery(usage.ClientTerminal)
	}
	s.kernel.Settle.Finish(x, &kernel.Outcome{Committed: true}, http.StatusOK)
}

type sessionState struct {
	expected, offset int64
	contentType      string
}

func readState(resource *resources.Resource) (sessionState, error) {
	var metadata struct {
		Expected int64  `json:"expected_length"`
		Offset   int64  `json:"offset"`
		Type     string `json:"content_type"`
	}
	if json.Unmarshal(resource.Metadata, &metadata) != nil || metadata.Expected <= 0 || metadata.Offset < 0 || metadata.Offset > metadata.Expected {
		return sessionState{}, resources.ErrContract
	}
	return sessionState{expected: metadata.Expected, offset: metadata.Offset, contentType: metadata.Type}, nil
}

func (c uploadCommand) header() string {
	switch {
	case c.cancel:
		return "cancel"
	case c.upload && c.finalize:
		return "upload, finalize"
	case c.finalize:
		return "finalize"
	default:
		return "upload"
	}
}

func acceptsChunk(length int64, rawOffset string, state sessionState, command uploadCommand, maximum int64) *fault.Error {
	if command.finalize && !command.upload {
		if length != 0 {
			param := "Content-Length"
			return fault.InvalidRequest("invalid_value", "A finalize upload command cannot contain a body.", &param)
		}
		offset := state.offset
		if rawOffset != "" {
			var err *fault.Error
			offset, err = parseOffset(rawOffset)
			if err != nil {
				return err
			}
		}
		return validateChunk(state.expected, state.offset, offset, 0, true)
	}
	if length < 0 {
		param := "Content-Length"
		return fault.InvalidRequest("missing_required_parameter", "Content-Length is required for Gemini upload chunks.", &param)
	}
	offset, err := parseOffset(rawOffset)
	if err != nil {
		return err
	}
	if err := validateChunk(state.expected, state.offset, offset, length, command.finalize); err != nil {
		return err
	}
	if length > maximum {
		return fault.ServerError(http.StatusRequestEntityTooLarge, "request_too_large", "The Gemini upload chunk exceeds the configured media limit.")
	}
	return nil
}

func receivedOffset(header http.Header, state sessionState, length int64) (int64, bool) {
	offset := state.offset + length
	received := header.Get("X-Goog-Upload-Size-Received")
	if received == "" {
		return offset, true
	}
	reported, err := strconv.ParseInt(received, 10, 64)
	return offset, err == nil && reported == offset && reported <= state.expected
}

func (s stateSurface) continueUpload(w http.ResponseWriter, r *http.Request) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, wire.GeminiFile, true)
	if !admitted {
		return
	}
	defer s.kernel.Entry.Gate.Release(r.Context())
	session, command, err := s.session(r, authority)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	p, route, err := s.sessionPin(r.Context(), x, authority, session)
	if err != nil {
		s.kernel.Entry.Refuse(x, w, err)
		return
	}
	x.Plan.Leg.Route = route
	s.pinned.RunState(r.Context(), resourcehttp.StateExec{
		Run: x, Writer: w, Authority: authority, Route: route, Pin: p,
		Limits:     s.kernel.Limits,
		Guardrails: true,
	}, func(ctx context.Context) *fault.Error {
		state, stateErr := readState(session)
		if stateErr != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Gemini upload session metadata is invalid.")
		}
		u := upload{stateSurface: s, w: w, r: r, x: x, authority: authority, session: session, route: route, pin: p, state: state, command: command}
		if command.query {
			u.report()
			return nil
		}
		if command.cancel {
			u.cancel(ctx)
			return nil
		}
		if err := acceptsChunk(r.ContentLength, r.Header.Get("X-Goog-Upload-Offset"), state, command, s.kernel.Entry.Config.MaxMediaBodyBytes); err != nil {
			return err
		}
		staged, err := u.stage(ctx, r.Body)
		defer s.unstage(staged)
		if err != nil {
			return err
		}
		u.transfer(ctx, staged)
		return nil
	})
}

// claim lets one request at a time, on any replica, send the chunk at the
// session's offset. The lease outlives every step that can still end it.
func (u upload) claim(ctx context.Context) *fault.Error {
	lease := time.Duration(u.route.OverallTimeout)*time.Millisecond + refs.CommitTimeout
	err := u.gemini.ClaimGeminiUploadChunk(ctx, u.session.UUID, u.state.offset, lease)
	if errors.Is(err, resources.ErrTransition) {
		return fault.ServerError(http.StatusConflict, "resource_transition", "Another request holds or has already sent this Gemini upload chunk; query the session offset before retrying.")
	}
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini upload chunk could not be reserved.")
	}
	return nil
}

func (u upload) endChunk(ctx context.Context, offset int64) error {
	commitCtx, stop := refs.CommitContext(ctx)
	defer stop()
	return u.gemini.EndGeminiUploadChunk(commitCtx, u.session.UUID, offset)
}

// release leaves the offset unchanged so the client can send the chunk again.
func (u upload) release(ctx context.Context) {
	if err := u.endChunk(ctx, u.state.offset); err != nil && !errors.Is(err, resources.ErrNotFound) {
		u.kernel.Log.Warn("Gemini upload chunk claim could not be released", "resource_id", u.session.ID, "error", err)
	}
}

func (u upload) transfer(ctx context.Context, staged chunk) {
	if err := u.claim(ctx); err != nil {
		u.kernel.Entry.Refuse(u.x, u.w, err)
		return
	}
	resp, err := u.send(ctx, staged)
	if err != nil {
		u.kernel.Entry.Refuse(u.x, u.w, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	offset, consistent := receivedOffset(resp.Header, u.state, staged.length)
	if !consistent {
		u.fail()
		u.kernel.Entry.Refuse(u.x, u.w, fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Gemini upload offset response is invalid."))
		return
	}
	if u.command.finalize {
		u.finalize(ctx, resp, offset, staged.manifest)
		return
	}
	u.advance(ctx, resp, offset)
}

func (s stateSurface) session(r *http.Request, authority keyauthority.Authority) (*resources.Resource, uploadCommand, *fault.Error) {
	session, err := s.store.Get(r.Context(), resources.KindGeminiUpload, authority.ID, r.PathValue("session"))
	if errors.Is(err, resources.ErrNotFound) {
		return nil, uploadCommand{}, fault.NotFoundError("not_found", "No upload session with this identifier exists for this key.")
	}
	if err != nil {
		return nil, uploadCommand{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The Gemini upload session could not be read.")
	}
	switch session.State {
	case "failed":
		return nil, uploadCommand{}, fault.ServerError(http.StatusConflict, "resource_transition", "The Gemini upload session has failed.")
	case "cancelled":
		return nil, uploadCommand{}, fault.ServerError(http.StatusConflict, "resource_transition", "The Gemini upload session has been cancelled.")
	}
	command, commandErr := parseCommand(r.Header.Get("X-Goog-Upload-Command"))
	return session, command, commandErr
}

func (s stateSurface) sessionPin(ctx context.Context, x *kernel.Run, authority keyauthority.Authority, session *resources.Resource) (*kernel.Pin, *routing.Route, *fault.Error) {
	p, route, err := s.kernel.Retained.ResolveResource(ctx, x, authority, session, "batch", pinned.RetainedNewWork)
	if err != nil {
		return nil, nil, err
	}
	if x.Plan.Strict() {
		return nil, nil, fault.PolicyUnavailable("target_capability", "Strict routes do not serve Gemini files.")
	}
	if !p.Provider.Connector().Supports("batch", "gemini", "unary") || !p.Provider.Supports(p.Model, "batch", "gemini", "unary") {
		return nil, nil, fault.NotFoundError("not_found", "No upload session with this identifier exists for this key.")
	}
	return p, route, nil
}

type upload struct {
	stateSurface
	w         http.ResponseWriter
	r         *http.Request
	x         *kernel.Run
	authority keyauthority.Authority
	session   *resources.Resource
	route     *routing.Route
	pin       *kernel.Pin
	state     sessionState
	command   uploadCommand
}

func (u upload) fail() {
	u.markFailed(u.r.Context(), u.session)
}

func (u upload) report() {
	if u.r.ContentLength != 0 {
		u.kernel.Entry.Refuse(u.x, u.w, fault.InvalidRequest("invalid_request", "A query upload command cannot contain a body.", nil))
		return
	}
	acknowledge(u.w, u.x, u.state.offset, "active")
	u.kernel.Settle.Finish(u.x, &kernel.Outcome{Committed: true}, http.StatusOK)
}

func (u upload) cancel(ctx context.Context) {
	if u.r.ContentLength != 0 {
		u.kernel.Entry.Refuse(u.x, u.w, fault.InvalidRequest("invalid_request", "A cancel upload command cannot contain a body.", nil))
		return
	}
	uploadURL, err := u.uploadURL(ctx)
	if err != nil {
		u.kernel.Entry.Refuse(u.x, u.w, err)
		return
	}
	headers := http.Header{
		"X-Goog-Upload-Command": {u.command.header()},
	}
	resp, failure := u.kernel.Retained.PinnedRequest(ctx, u.x, u.pin, kernel.PinnedRequestSpec{
		Method:   http.MethodPost,
		Endpoint: uploadURL,
		Body:     bytes.NewReader(nil),
		Length:   0,
		Accept:   "application/json",
		Headers:  headers,
	})
	var exchange *kernel.PinnedExchange
	if failure == nil {
		defer func() { _ = resp.Body.Close() }()
		resp.Exchange.Complete(kernel.ClassSuccess)
		exchange = resp.Exchange
	} else if failure.Status != 499 {
		if failure.Acceptance.Unresolved() || failure.Status == http.StatusNotFound || failure.Status == http.StatusGone {
			u.fail()
		}
		u.kernel.Entry.Refuse(u.x, u.w, kernel.UpstreamError(failure))
		return
	}
	commitCtx, stop := refs.CommitContext(ctx)
	storeErr := u.gemini.CancelGeminiUpload(commitCtx, u.contracts, u.authority.ID, u.session.UUID)
	stop()
	if storeErr != nil {
		if errors.Is(storeErr, resources.ErrTransition) || errors.Is(storeErr, resources.ErrNotFound) {
			u.kernel.Entry.Refuse(u.x, u.w, fault.ServerError(http.StatusConflict, "resource_transition", "The Gemini upload session is no longer active."))
			return
		}
		u.fail()
		u.kernel.Entry.Refuse(u.x, u.w, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini upload cancellation could not be stored."))
		return
	}
	acknowledge(u.w, u.x, u.state.offset, "cancelled")
	u.finishAck(u.w, u.x, exchange)
}

type chunk struct {
	body     io.Reader
	length   int64
	manifest *batch.Manifest
	handle   staging.Handle
	file     *os.File
}

func chunkDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(kernel.RequestBodyTimeout)
	if bound, ok := ctx.Deadline(); ok && bound.Before(deadline) {
		return bound
	}
	return deadline
}

func (u upload) stage(ctx context.Context, body io.Reader) (chunk, *fault.Error) {
	if u.r.ContentLength == 0 {
		return chunk{body: bytes.NewReader(nil)}, nil
	}
	controller := http.NewResponseController(u.w)
	if err := controller.SetReadDeadline(chunkDeadline(ctx)); err != nil {
		return chunk{}, fault.ServerError(http.StatusInternalServerError, "internal_error", "The Gemini chunk read could not be bounded.")
	}
	maximum := u.kernel.Entry.Config.MaxMediaBodyBytes
	if u.state.expected > 0 {
		maximum = min(maximum, u.state.expected-u.state.offset)
	}
	artifact, err := u.spool.Put(ctx, staging.Upload{
		Filename: "gemini-upload-chunk", ContentType: u.state.contentType, Body: body,
		MaximumLength: maximum,
	})
	if err != nil {
		return chunk{}, fault.ServerError(http.StatusBadRequest, "invalid_request", "The Gemini upload chunk could not be staged.")
	}
	// Keep failed reads bounded while HTTP/1 drains their remaining body.
	_ = controller.SetReadDeadline(time.Time{})
	opened, err := u.spool.Open(artifact.Handle)
	if err != nil {
		return chunk{handle: artifact.Handle}, fault.ServerError(http.StatusBadGateway, "media_content_unavailable", "The staged Gemini chunk could not be read.")
	}
	staged := chunk{body: kernel.PinnedUploadSource{Reader: opened.File}, length: artifact.ContentLength, handle: artifact.Handle, file: opened.File}
	if u.state.offset != 0 || !u.command.finalize || u.state.expected != 0 && artifact.ContentLength != u.state.expected {
		return staged, nil
	}
	manifest, qualifyErr := qualifyJSONL(opened.File, u.route.Slug, u.lineDigest)
	if _, err := opened.File.Seek(0, io.SeekStart); err != nil {
		return staged, fault.ServerError(http.StatusBadGateway, "media_content_unavailable", "The staged Gemini file could not be read.")
	}
	if qualifyErr != nil {
		return staged, nil
	}
	return chunk{body: staged.body, length: staged.length, manifest: &manifest, handle: staged.handle, file: staged.file}, nil
}

func (s stateSurface) unstage(staged chunk) {
	if staged.file != nil {
		_ = staged.file.Close()
	}
	if staged.handle != "" {
		_ = s.spool.Remove(staged.handle)
	}
}

func (u upload) uploadURL(ctx context.Context) (string, *fault.Error) {
	uploadURL, err := u.gemini.ReadGeminiUploadURL(ctx, u.contracts, u.session.UUID)
	generationURL, generationErr := transport.Endpoints().URL(u.pin.Provider.Connector(), wire.Gemini, u.pin.Model, false)
	if err != nil || generationErr != nil || gemini.ValidateUploadURL(uploadURL, generationURL, u.kernel.Egress) != nil {
		return "", fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini upload session URL is unavailable.")
	}
	return uploadURL, nil
}

func (u upload) send(ctx context.Context, staged chunk) (*kernel.PinnedResponse, *fault.Error) {
	uploadURL, err := u.uploadURL(ctx)
	if err != nil {
		u.release(ctx)
		return nil, err
	}
	headers := http.Header{
		"X-Goog-Upload-Command": {u.command.header()},
		"X-Goog-Upload-Offset":  {strconv.FormatInt(u.state.offset, 10)},
	}
	resp, failure := u.kernel.Retained.PinnedRequest(ctx, u.x, u.pin, kernel.PinnedRequestSpec{
		Method:      http.MethodPost,
		Endpoint:    uploadURL,
		Body:        staged.body,
		Length:      staged.length,
		ContentType: u.state.contentType,
		Accept:      "application/json",
		Headers:     headers,
	})
	if failure == nil {
		return resp, nil
	}
	if failure.Acceptance.Unresolved() || failure.Status == http.StatusNotFound || failure.Status == http.StatusGone {
		u.fail()
	} else {
		u.release(ctx)
	}
	return nil, kernel.UpstreamError(failure)
}

func (u upload) advance(ctx context.Context, resp *kernel.PinnedResponse, offset int64) {
	resp.Exchange.Complete(kernel.ClassSuccess)
	err := u.endChunk(ctx, offset)
	if errors.Is(err, resources.ErrNotFound) {
		u.kernel.Entry.Refuse(u.x, u.w, fault.ServerError(http.StatusConflict, "resource_transition", "The Gemini upload session is no longer active."))
		return
	}
	if err != nil {
		u.fail()
		u.kernel.Entry.Refuse(u.x, u.w, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The Gemini upload offset could not be stored."))
		return
	}
	acknowledge(u.w, u.x, offset, "active")
	u.finishAck(u.w, u.x, resp.Exchange)
}

func (u upload) finalize(ctx context.Context, resp *kernel.PinnedResponse, offset int64, manifest *batch.Manifest) {
	reply, err := u.bind(ctx, resp, offset, manifest)
	if err != nil {
		u.kernel.Entry.Refuse(u.x, u.w, err)
		return
	}
	u.w.Header().Set("X-Goog-Upload-Status", "final")
	u.w.Header().Set("X-Goog-Upload-Size-Received", strconv.FormatInt(offset, 10))
	u.kernel.Settle.WriteStateJSON(u.w, u.x, reply, resp.Exchange)
}

func (u upload) bind(ctx context.Context, resp *kernel.PinnedResponse, offset int64, manifest *batch.Manifest) ([]byte, *fault.Error) {
	body, readErr := resp.ReadBody(u.kernel.Entry.Config.MaxResponseBytes)
	if readErr != nil {
		u.fail()
		return nil, fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The finalized Gemini file response could not be read.")
	}
	file, err := readFinalFile(body, u.pin.Model)
	if err != nil {
		u.fail()
		return nil, err
	}
	resp.Exchange.Complete(kernel.ClassSuccess)
	commitCtx, stop := refs.CommitContext(ctx)
	created, storeErr := u.gemini.FinalizeGeminiUpload(commitCtx, u.contracts, u.authority.ID, u.session.UUID, offset, &resources.Resource{
		Kind: resources.KindGeminiFile, APIKeyID: u.authority.ID, RouteSlug: u.route.Slug,
		ProviderID: u.pin.Provider.ID, ProviderRevisionID: u.pin.Provider.RevisionID, RouteRevisionID: u.route.RevisionID,
		TargetID: u.pin.Target.ID, SlotID: u.pin.Slot.ID, CredentialID: u.pin.Slot.CredentialID,
		UpstreamID: file.upstreamID, State: file.state, Metadata: withManifest(file.metadata, manifest), ExpiresAt: file.expires,
	})
	stop()
	if errors.Is(storeErr, resources.ErrTransition) || errors.Is(storeErr, resources.ErrNotFound) {
		return nil, fault.ServerError(http.StatusConflict, "resource_transition", "The Gemini upload session is no longer active.")
	}
	if storeErr != nil {
		u.fail()
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The finalized Gemini file could not be stored.")
	}
	projected, projectionErr := projectFile(file.object, created.ID, u.kernel.Entry.GatewayOrigin(u.r))
	if projectionErr != nil {
		return nil, fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Gemini file could not be projected.")
	}
	return kernel.MustJSON(map[string]json.RawMessage{"file": projected}), nil
}

type finalFile struct {
	object     json.RawMessage
	upstreamID string
	state      string
	expires    *time.Time
	metadata   json.RawMessage
}

func readFinalFile(body []byte, model string) (finalFile, *fault.Error) {
	invalid := fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The provider returned an invalid Gemini file object.")
	var envelope struct {
		File json.RawMessage `json:"file"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.File) == 0 {
		return finalFile{}, invalid
	}
	metadata, state, expires, err := fileMetadata(envelope.File, model)
	var object map[string]json.RawMessage
	if err != nil || json.Unmarshal(envelope.File, &object) != nil {
		return finalFile{}, invalid
	}
	unnamed := fault.ServerError(http.StatusBadGateway, "provider_protocol_error", "The Gemini file name is invalid.")
	var name string
	if json.Unmarshal(object["name"], &name) != nil {
		return finalFile{}, unnamed
	}
	upstreamID, err := gemini.FileID(name)
	if err != nil {
		return finalFile{}, unnamed
	}
	return finalFile{object: envelope.File, upstreamID: upstreamID, state: state, expires: expires, metadata: metadata}, nil
}

func withManifest(metadata json.RawMessage, manifest *batch.Manifest) json.RawMessage {
	if manifest == nil {
		return metadata
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(metadata, &fields)
	fields["batch_manifest"] = kernel.MustJSON(manifest)
	return kernel.MustJSON(fields)
}
