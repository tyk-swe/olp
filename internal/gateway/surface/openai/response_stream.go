package openai

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

type localStreamRefusal struct{ cause error }

func (e *localStreamRefusal) Error() string { return e.cause.Error() }
func (e *localStreamRefusal) Unwrap() error { return e.cause }

type storedStream struct {
	surface    surface
	x          *kernel.Run
	resource   *resources.Resource
	projection refs.ResponseProjection
	exchange   *kernel.PinnedExchange
	limit      int
	usage      openai.ResponseStreamUsage
}

type storedStreamStatus struct {
	incomplete, failed bool
}

func (seen storedStreamStatus) after(status string) storedStreamStatus {
	return storedStreamStatus{incomplete: seen.incomplete || status == "incomplete", failed: seen.failed || status == "failed"}
}

func (s surface) applyResponseObservation(ctx context.Context, localID string, observation openai.ResponseUsageObservation) *fault.Error {
	return s.kernel.Refs.ObserveStoredResponseUsage(ctx, localID, observation.Status, observation.Usage, observation.Complete)
}

func (s surface) storedResponseUpstreamError(ctx context.Context, localID string, failure *kernel.AttemptFailure) *fault.Error {
	if failure.Status != http.StatusNotFound {
		return kernel.UpstreamError(failure)
	}
	commitCtx, stopCommit := refs.CommitContext(ctx)
	defer stopCommit()
	if err := s.store.Tombstone(commitCtx, localID); err != nil && !errors.Is(err, resources.ErrNotFound) {
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The missing response state could not be recorded.")
	}
	return fault.NotFoundError("not_found", "No stored response with this identifier exists for this key.")
}

func (s surface) streamStoredResponse(ctx context.Context, w http.ResponseWriter, x *kernel.Run, res *resources.Resource, contract *refs.StoredResponseContract, p *kernel.Pin, query url.Values) *fault.Error {
	projection, refusal := storedStreamProjection(res, contract, p)
	if refusal != nil {
		return refusal
	}
	endpoint, err := kernel.ResourceURL(p.Provider.Connector(), p.Model, p.Provider.Connector().ResponsesPath("/"+url.PathEscape(res.UpstreamID)), query)
	if err != nil {
		return fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	x.Input.SetMode("streaming")
	resp, failure := s.kernel.Retained.PinnedDo(ctx, x, p, http.MethodGet, endpoint, nil, "")
	if failure != nil {
		return s.storedResponseUpstreamError(ctx, res.ID, failure)
	}
	defer func() { _ = resp.Body.Close() }()
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/event-stream" {
		return fault.ServerError(http.StatusBadGateway, "fidelity_protocol_violation", "The provider did not return a Responses event stream.")
	}
	stream := storedStream{surface: s, x: x, resource: res, projection: projection, exchange: resp.Exchange, limit: s.storedEventLimit()}
	var committed bool
	var seen storedStreamStatus
	_, streamErr := protocols.StreamWithEvents(wire.Responses, wire.Responses,
		p.Provider.Connector().StreamPayload(resp.Body, stream.limit), stream.limit, x.Plan.Leg.Route.Slug, true,
		func(frame []byte) error {
			var err error
			committed, err = stream.emit(ctx, w, frame, committed)
			return err
		},
		func(event oif.Event) error {
			var err error
			seen, err = stream.observe(ctx, event, seen)
			return err
		})
	return stream.end(ctx, streamErr, committed, seen)
}

func storedStreamProjection(res *resources.Resource, contract *refs.StoredResponseContract, p *kernel.Pin) (refs.ResponseProjection, *fault.Error) {
	projection := refs.ResponseProjection{UpstreamID: res.UpstreamID, LocalID: res.ID, Route: res.RouteSlug}
	if res.Kind != resources.KindStrictResponse {
		return projection, nil
	}
	if !p.Provider.Supports(p.Model, "generation", "openai", "streaming") || !p.Provider.Connector().Supports("generation", "openai", "streaming") {
		return refs.ResponseProjection{}, fault.InvalidRequest("target_capability", "The retained provider has no qualified Responses stream contract.", nil)
	}
	previousUpstream, previousLocal, err := responseParentProjection(res, contract)
	if err != nil {
		return refs.ResponseProjection{}, fault.ServerError(http.StatusConflict, "provider_resource_unavailable", "The retained parent response cannot be reconstructed.")
	}
	return refs.ResponseProjection{UpstreamID: res.UpstreamID, LocalID: res.ID, Route: res.RouteSlug, PreviousUpstream: previousUpstream, PreviousLocal: previousLocal}, nil
}

func (s surface) storedEventLimit() int {
	if limit := int(s.kernel.Entry.Config.MaxEventBytes); limit > 0 {
		return limit
	}
	return 1 << 20
}

func (t storedStream) strict() bool {
	return t.resource.Kind == resources.KindStrictResponse
}

func (t *storedStream) observe(ctx context.Context, event oif.Event, seen storedStreamStatus) (storedStreamStatus, error) {
	observation, lifecycle, err := t.usage.Observe(event)
	if err != nil {
		return seen, err
	}
	if !lifecycle {
		return seen, nil
	}
	if err := t.identified(event); err != nil {
		return seen, err
	}
	now := seen.after(observation.Status)
	t.settle(now, observation.Status)
	commitCtx, stopCommit := refs.CommitContext(ctx)
	defer stopCommit()
	if t.surface.applyResponseObservation(commitCtx, t.resource.ID, observation) != nil {
		return now, &localStreamRefusal{cause: errors.New("retained response observation could not be committed")}
	}
	return now, nil
}

func (t storedStream) identified(event oif.Event) error {
	if t.strict() {
		_, err := refs.ValidateNativeResponse(event.Source(), "/response", t.resource.UpstreamID)
		return err
	}
	id, present := event.Source().Lookup("/response/id")
	upstreamID, valid := id.Text()
	if !present || !valid || upstreamID != t.resource.UpstreamID {
		return errors.New("retained response observation has a different identifier")
	}
	return nil
}

func (t storedStream) settle(seen storedStreamStatus, status string) {
	switch {
	case seen.failed:
		t.exchange.Complete(kernel.ClassUpstreamServer)
	case seen.incomplete && t.strict():
		t.exchange.Complete(kernel.ClassProtocol)
	case wire.ResponseStatusFinished(status):
		t.exchange.Complete(kernel.ClassSuccess)
	}
}

func (t storedStream) emit(ctx context.Context, w http.ResponseWriter, frame []byte, committed bool) (bool, error) {
	projected, err := t.project(ctx, frame)
	if err != nil {
		return committed, err
	}
	if !committed {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		t.x.ResponseHeaders(w.Header(), true)
		w.WriteHeader(http.StatusOK)
		t.exchange.Delivery(usage.ClientUnobserved)
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout))
	if n, err := w.Write(projected); err != nil || n != len(projected) {
		if n > 0 {
			t.exchange.Delivery(usage.ClientPartial)
		}
		if err == nil {
			err = io.ErrShortWrite
		}
		return true, fmt.Errorf("%w: %v", fault.ErrClientWrite, err)
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		return true, fmt.Errorf("%w: %v", fault.ErrClientWrite, err)
	}
	t.x.Delivered(t.surface.kernel.Entry.Now())
	t.exchange.Delivery(usage.ClientPartial)
	return true, nil
}

func (t storedStream) project(ctx context.Context, frame []byte) ([]byte, error) {
	projected, err := projectStoredResponseFrame(frame, t.projection, t.strict(), func(upstream string) string {
		lookupCtx, stopLookup := refs.CommitContext(ctx)
		defer stopLookup()
		return t.surface.kernel.Refs.PreviousResponseLocal(lookupCtx, t.resource.NativeIdentity(), nil, upstream)
	})
	if err != nil || len(projected) > t.limit {
		return nil, errors.New("retained response event could not be projected")
	}
	mapped := projected
	if refs.FrameHasReferenceCandidate(projected) {
		mapped, err = refs.ProjectFrame(projected, oif.Limits{MaxBytes: int(t.surface.kernel.Entry.Config.MaxEventBytes)}, t.surface.storedResultResolver(ctx, t.resource), true)
		if err != nil {
			return nil, &localStreamRefusal{cause: err}
		}
	}
	if len(mapped) > t.limit {
		return nil, &localStreamRefusal{cause: errors.New("projected retained response event exceeds byte limit")}
	}
	if !bytes.Contains(mapped, []byte("event: response.failed\n")) && !bytes.Contains(mapped, []byte("event: error\n")) {
		return mapped, nil
	}
	redacted, err := refs.RedactFailedResponseFrame(mapped, t.x.Accounting.Sensitive())
	if err != nil {
		return nil, err
	}
	if len(redacted) > t.limit {
		return nil, errors.New("redacted response event exceeds byte limit")
	}
	return redacted, nil
}

func (t storedStream) end(ctx context.Context, streamErr error, committed bool, seen storedStreamStatus) *fault.Error {
	switch {
	case streamErr != nil && (errors.Is(streamErr, fault.ErrClientWrite) || errors.Is(ctx.Err(), context.Canceled)):
		t.x.Accounting.Failure = kernel.ClassFailure(kernel.ClassCancelled)
		t.exchange.Interrupt(kernel.ClassCancelled, true)
		t.surface.kernel.Settle.Finish(t.x, &kernel.Outcome{Err: t.x.Accounting.Failure, Committed: committed, Cancelled: true}, 0)
		return nil
	case streamErr != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		t.x.Accounting.Failure = kernel.ClassFailure(kernel.ClassTimeout)
		t.exchange.Interrupt(kernel.ClassTimeout, false)
		return t.undelivered(committed)
	case streamErr != nil:
		t.x.Accounting.Failure = t.broken(streamErr, seen)
		return t.undelivered(committed)
	case seen.incomplete && t.strict():
		t.x.Accounting.Failure = fault.ServerError(http.StatusBadGateway, "response_incomplete", "The retained provider response ended incomplete.")
		t.exchange.Delivery(usage.ClientTerminal)
		t.surface.kernel.Settle.Finish(t.x, &kernel.Outcome{Err: t.x.Accounting.Failure, Committed: true}, http.StatusOK)
		return nil
	}
	t.exchange.Complete(kernel.ClassSuccess)
	t.exchange.Delivery(usage.ClientTerminal)
	t.surface.kernel.Settle.Finish(t.x, &kernel.Outcome{Committed: true}, http.StatusOK)
	return nil
}

func (t storedStream) broken(streamErr error, seen storedStreamStatus) *fault.Error {
	if _, upstream := errors.AsType[*wire.UpstreamError](streamErr); upstream && seen.failed {
		return fault.ServerError(http.StatusBadGateway, "upstream_response_failed", "The retained provider reported a failed response.")
	}
	_, local := errors.AsType[*localStreamRefusal](streamErr)
	t.exchange.Interrupt(kernel.ClassProtocol, local)
	return fault.ServerError(http.StatusBadGateway, "response_stream_incomplete", "The retained response stream ended before its terminal contract.")
}

func (t storedStream) undelivered(committed bool) *fault.Error {
	if !committed {
		return t.x.Accounting.Failure
	}
	t.surface.kernel.Settle.Finish(t.x, &kernel.Outcome{Err: t.x.Accounting.Failure, Committed: true}, http.StatusOK)
	return nil
}

// The native stream codec has already validated the SSE event grammar and
// bound its model. A non-strict resource read overlays only the response ID
// and an echoed previous_response_id, which previous resolves to the caller's
// local id ("" withholds it); untouched extensions and numeric lexemes stay
// byte-identical.
func projectStoredResponseFrame(frame []byte, projection refs.ResponseProjection, strict bool, previous func(string) string) ([]byte, error) {
	i := bytes.Index(frame, []byte("\ndata: "))
	if i < 0 {
		return nil, errors.New("response stream frame has no data")
	}
	payload := bytes.TrimSpace(frame[i+7:])
	doc, err := oif.ParseJSON(payload, oif.Limits{AllowDuplicateKeys: true, MaxBytes: len(frame) + 2048})
	if err != nil || doc.Root().Kind() != oif.Object {
		return nil, errors.New("response stream frame is malformed")
	}
	nativeEvent, err := oif.NewEvent(wire.Descriptor(wire.Responses, true), doc, "", 0)
	if err != nil {
		return nil, err
	}
	_, lifecycle, err := openai.ObserveResponseEventUsage(nativeEvent)
	if err != nil {
		return nil, err
	}
	if !lifecycle {
		return frame, nil
	}
	response, present := doc.Root().Lookup("response")
	if !present {
		if openai.ResponseEventRequiresIdentity(doc) {
			return nil, errors.New("response lifecycle event has no resource identity")
		}
		return frame, nil
	}
	if response.Kind() != oif.Object {
		return nil, errors.New("response stream frame has no response object")
	}
	id, present := response.Lookup("id")
	identity, valid := id.Text()
	if !present || !valid || identity != projection.UpstreamID {
		return nil, errors.New("response stream changed resource identity")
	}
	mapped, err := projection.ProjectEvent(doc, response, strict, previous)
	if err != nil {
		return nil, err
	}
	return bytes.Join([][]byte{frame[:i+7], mapped.Bytes(), []byte("\n\n")}, nil), nil
}
