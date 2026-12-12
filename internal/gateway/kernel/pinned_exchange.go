package kernel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/usage"
)

type PinnedExchange struct {
	request  *Run
	state    attemptState
	index    int
	hold     *dispatchHold
	billable bool
	bound    *boundExchange
	endedAt  time.Time
	now      func() time.Time
}

type PinnedResponse struct {
	*http.Response
	Exchange *PinnedExchange
}

func (e *PinnedExchange) Fact() *events.AttemptFact {
	return &e.request.Accounting.facts[e.index]
}

func (e *PinnedExchange) Call() *Run {
	return e.request
}

func (e *PinnedExchange) DeferGenerationUsage() {
	e.Fact().GenerationUsageDeferred = true
	e.recordEvidence()
}

func (e *PinnedExchange) ObserveUsage(observed *wire.Usage, complete bool) {
	e.Fact().ObserveUsage(observed, complete)
}

func (e *PinnedExchange) ObserveTokenlessUsage() {
	fact := e.Fact()
	fact.ObserveUsage(&wire.Usage{}, true)
	fact.TokenlessUsage = true
}

func (e *PinnedExchange) RecordEvidence() {
	e.recordEvidence()
}

func (s *Retained) PinnedPost(ctx context.Context, x *Run, p *Pin, endpoint string, body []byte, contentType, accept string, decodeError func([]byte) *wire.UpstreamError) (*PinnedResponse, *AttemptFailure) {
	exchange := s.beginPinned(ctx, x, p, http.MethodPost)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "olp/gateway")
	if err := s.services.applySlotCredential(ctx, x, req, p.Provider.Connector(), p.Slot, body, &p.Provider, p.Model); err != nil {
		if ctx.Err() != nil {
			return nil, exchange.fail(ClassCancelled, nil)
		}
		return nil, exchange.fail(ClassCredential, nil)
	}
	return s.doPinnedRequest(ctx, p, exchange, req, decodeError)
}

func (s *Retained) PinnedRequest(ctx context.Context, x *Run, p *Pin, method, endpoint string, body io.Reader, length int64, contentType, accept string, headers http.Header) (*PinnedResponse, *AttemptFailure) {
	exchange := s.beginPinned(ctx, x, p, method)
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.User != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	validationURL := *parsed
	validationURL.RawQuery, validationURL.ForceQuery = "", false
	if _, err := s.Egress.ValidateEndpoint(validationURL.String()); err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, parsed.String(), body)
	if err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	req.Header.Set("User-Agent", "olp/gateway")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if body != nil {
		req.ContentLength = length
	}
	if err := s.services.applySlotCredential(ctx, x, req, p.Provider.Connector(), p.Slot, nil, &p.Provider, p.Model); err != nil {
		if ctx.Err() != nil {
			return nil, exchange.fail(ClassCancelled, nil)
		}
		return nil, exchange.fail(ClassCredential, nil)
	}
	for name, values := range headers {
		req.Header.Del(name)
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	return s.doPinnedRequest(ctx, p, exchange, req, openai.ParseErrorBody)
}

func (s *Retained) beginPinned(ctx context.Context, x *Run, p *Pin, method string) *PinnedExchange {
	fact := s.settle.newFact(x, p.Attempt, p.Slot, len(x.Accounting.facts)+1, &p.Provider)
	fact.Mode = x.Input.mode
	if x.Bindings.retainedAdmission != nil {
		fact.PricingPinned = true
	}
	if p.Hold != nil {
		fact.Budgets = p.Hold.budgets
	}
	retainedBillable := x.Bindings.retained.Metered || x.Bindings.retainedAdmission != nil && (fact.Price != nil || fact.CardRev != nil)
	nativeBillable := (x.Identity.family == wire.GeminiInteractions || x.Identity.family == wire.Bedrock || x.Identity.family == wire.BedrockInvoke) && x.Caller.actor != "api_key_resource"
	exchange := &PinnedExchange{
		state:   attemptState{parent: ctx, classifier: upstream.Classifier{AtMostOnce: method == http.MethodPost, Declared: p.Provider.Connector().Classification()}},
		request: x, index: len(x.Accounting.facts), hold: p.Hold, billable: retainedBillable || nativeBillable, now: s.Now,
	}
	exchange.bound = s.services.bindExchange(x, &p.Provider, p.Slot, p.Model, p.Provider.Connector(), &exchange.state)
	x.Accounting.facts = append(x.Accounting.facts, fact)
	x.Bindings.pinned = append(x.Bindings.pinned, exchange)
	if exchange.hold != nil {
		exchange.hold.pinned = append(exchange.hold.pinned, exchange)
	}
	return exchange
}

func (e *PinnedExchange) fail(class string, failure *AttemptFailure) *AttemptFailure {
	if failure == nil {
		failure = &AttemptFailure{}
	}
	failure.class, failure.dispatched = class, e.state.dispatched.Load()
	failure.credentialRefused = e.state.credentialRefused
	failure.Acceptance = e.state.evidence().Acceptance()
	failure.accepted = e.state.accepted
	fact := e.Fact()
	fact.Class = class
	if failure.Status != 0 && fact.Status == 0 {
		fact.Status = failure.Status
	}
	if failure.retryAfter > 0 {
		fact.RetryAfter = &failure.retryAfter
	}
	e.end()
	return failure
}

func (s *Retained) doPinnedRequest(ctx context.Context, p *Pin, exchange *PinnedExchange, req *http.Request, decodeError func([]byte) *wire.UpstreamError) (*PinnedResponse, *AttemptFailure) {
	client, err := exchange.bound.client(ctx)
	if err != nil {
		return nil, exchange.fail(ClassCredential, nil)
	}
	resp, err := exchange.bound.do(client, req)
	x := exchange.request
	dispatched := exchange.state.dispatched.Load() || resp != nil
	exchange.state.dispatched.Store(dispatched)
	x.Accounting.dispatched = x.Accounting.dispatched || dispatched
	if dispatched && exchange.hold != nil {
		x.Accounting.holds.Spend(exchange.hold.budgets, x.attemptBounds(p.Attempt))
	}
	if err != nil {
		exchange.Fact().LocalRefusal = errors.Is(err, errPinnedUploadRead)
		return nil, exchange.fail(exchange.state.classify(err, false), nil)
	}
	fact := exchange.Fact()
	received := s.Now().Sub(fact.StartedAt)
	fact.FirstByte, fact.Status = &received, resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		exchange.state.accepted = true
		// Headers prove acceptance, never valid completion or delivery.
		fact.Class = ClassProtocol
		exchange.recordEvidence()
		return &PinnedResponse{Response: resp, Exchange: exchange}, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ErrorBodyLimit))
	_ = resp.Body.Close()
	failure := &AttemptFailure{Status: resp.StatusCode, upstream: x.Accounting.redacted(decodeError(raw))}
	class := exchange.state.rejected(resp.StatusCode, failure.upstream)
	if class == classRateLimit {
		failure.retryAfter = upstream.RetryAfter(resp.Header.Get("Retry-After"), s.Now())
	}
	return nil, exchange.fail(class, failure)
}

func (e *PinnedExchange) Complete(class string) {
	if e.state.settled && class == ClassSuccess {
		return
	}
	e.state.settled = true
	e.Fact().Class = class
	e.end()
}

func (e *PinnedExchange) Interrupt(class string, local bool) {
	if e.state.settled {
		return
	}
	fact := e.Fact()
	fact.Class = class
	fact.LocalRefusal = local
	e.end()
}

func (e *PinnedExchange) InvalidNative() {
	if e.state.settled {
		if e.Fact().Class == ClassSuccess {
			e.Fact().Class = ClassProtocol
		}
		return
	}
	e.Interrupt(ClassProtocol, false)
}

func (e *PinnedExchange) end() {
	if !e.endedAt.IsZero() {
		return
	}
	e.endedAt = e.now()
	e.recordEvidence()
}

func (e *PinnedExchange) recordEvidence() {
	fact := e.Fact()
	if !e.endedAt.IsZero() {
		fact.Duration = e.endedAt.Sub(fact.StartedAt)
	}
	acceptance := e.state.evidence().Acceptance()
	if fact.Interaction != nil {
		fact.Interaction.UpstreamState = acceptance
	}
	fact.RecordEvidence(e.billable && (acceptance.Unresolved() || e.state.accepted && fact.Usage == nil))
}

func (x *Bindings) finalizePinned() {
	for _, exchange := range x.pinned {
		exchange.end()
	}
}

func (e *PinnedExchange) Delivery(state usage.ClientState) {
	fact := e.Fact()
	fact.Committed = true
	if fact.Interaction == nil {
		return
	}
	current := fact.Interaction.ClientState
	if current == usage.ClientTerminal || current == usage.ClientActionable && state == usage.ClientPartial || state == usage.ClientUnobserved && current != "" {
		return
	}
	fact.Interaction.ClientState = state
}

func (s *Settlement) SettlePinnedAdmission(ctx context.Context, x *Run, p *Pin) {
	if p != nil {
		s.SettlePinnedHold(ctx, p.Hold)
	}
	s.SettleAdmission(ctx, x)
}

func (s *Settlement) SettlePinnedHold(ctx context.Context, hold *dispatchHold) {
	if hold == nil || hold.settled {
		return
	}
	var latest *PinnedExchange
	settled := admission.TokenUsage{Credit: true}
	var reconciled bool
	for _, exchange := range hold.pinned {
		exchange.end()
		if !exchange.state.dispatched.Load() {
			continue
		}
		latest = exchange
		fact := exchange.Fact()
		usage := quota.SettledAttemptUsage(fact, hold.demand)
		if usage == nil {
			settled.Input = quota.AddBounded(settled.Input, hold.demand.Input)
			settled.Output = quota.AddBounded(settled.Output, hold.demand.Output)
			settled.Total = quota.AddBounded(settled.Total, hold.demand.Total)
			settled.Credit = false
			continue
		}
		reconciled = true
		settled.Input = quota.AddBounded(settled.Input, usage.Input)
		settled.Output = quota.AddBounded(settled.Output, usage.Output)
		settled.Total = quota.AddBounded(settled.Total, usage.Total)
		settled.Credit = settled.Credit && usage.Credit
	}
	if latest == nil {
		s.ReleaseHold(ctx, hold)
		return
	}
	var usage *admission.TokenUsage
	if reconciled {
		usage = &settled
	}
	hold.settle(ctx, true, usage)
	if hold.probed {
		hold.probed = false
		s.health.Record(hold.provider, *latest.Fact(), true)
	}
}

func DeliveryState[T ~int | ~int64](written T) usage.ClientState {
	if written > 0 {
		return usage.ClientPartial
	}
	return usage.ClientUnobserved
}

func (r *PinnedResponse) ReadBody(limit int64) ([]byte, error) {
	body, err := ReadBounded(r.Body, limit)
	if err != nil {
		r.Exchange.readFailure()
	}
	return body, err
}

func (e *PinnedExchange) readFailure() {
	interrupted := e.state.interrupted(nil)
	switch {
	case errors.Is(interrupted, context.Canceled):
		e.Interrupt(ClassCancelled, true)
	case errors.Is(interrupted, context.DeadlineExceeded):
		e.Interrupt(ClassTimeout, false)
	}
}

func (r *PinnedResponse) StageBody(ctx context.Context, spool *staging.Spool, filename, contentType string, maximumLength int64) (*staging.Artifact, error) {
	if spool == nil {
		r.Exchange.Interrupt(ClassProtocol, true)
		return nil, staging.ErrUnavailable
	}
	artifact, err := spool.Put(ctx, staging.Upload{
		Body: r.Body, Filename: filename, ContentType: contentType, MaximumLength: maximumLength,
	})
	if err == nil {
		return artifact, nil
	}
	_, tooLarge := errors.AsType[*staging.TooLargeError](err)
	local := !tooLarge && !errors.Is(err, staging.ErrSourceRead)
	r.Exchange.Interrupt(ClassProtocol, local)
	r.Exchange.readFailure()
	return nil, err
}

var errPinnedUploadRead = errors.New("staged upload read failed")

type PinnedUploadSource struct{ io.Reader }

func (r PinnedUploadSource) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if err != nil && err != io.EOF {
		return n, PinnedUploadReadError(err)
	}
	return n, err
}

func (s *Retained) PinnedUpload(ctx context.Context, x *Run, p *Pin, endpoint, contentType string, body io.Reader, finishUpload func() error) (*PinnedResponse, *AttemptFailure) {
	exchange := s.beginPinned(ctx, x, p, http.MethodPost)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "olp/gateway")
	req.Header.Set("Accept", "application/json")
	if err := s.services.applySlotCredential(ctx, x, req, p.Provider.Connector(), p.Slot, nil, &p.Provider, p.Model); err != nil {
		return nil, exchange.fail(ClassCredential, nil)
	}
	maps.Copy(req.Header, x.Bindings.PinnedHeaders)
	resp, failure := s.doPinnedRequest(ctx, p, exchange, req, openai.ParseErrorBody)
	sendErr := finishUpload()
	if failure != nil {
		if failure.Status == 0 && errors.Is(sendErr, errPinnedUploadRead) {
			exchange.Fact().LocalRefusal = true
		}
		return nil, failure
	}
	if sendErr != nil {
		exchange.Fact().LocalRefusal = errors.Is(sendErr, errPinnedUploadRead)
		_ = resp.Body.Close()
		return nil, exchange.fail(exchange.state.classify(sendErr, false), nil)
	}
	return resp, nil
}

func PinnedUploadReadError(err error) error {
	return fmt.Errorf("%w: %w", errPinnedUploadRead, err)
}

func (s *Retained) PinnedDo(ctx context.Context, x *Run, p *Pin, method, endpoint string, body []byte, contentType string) (*PinnedResponse, *AttemptFailure) {
	exchange := s.beginPinned(ctx, x, p, method)
	if err := exchange.bound.validateEndpoint(endpoint); err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := exchange.bound.request(ctx, method, endpoint, reader, make(http.Header))
	if err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("User-Agent", "olp/gateway")
	accept := "application/json"
	if x.Bindings.PinnedBinary {
		accept = "application/binary"
	}
	req.Header.Set("Accept", accept)
	if x.Input.mode == "streaming" && (x.Identity.family == wire.GeminiInteractions || x.Identity.family == wire.Responses) {
		req.Header.Set("Accept", "text/event-stream")
	}
	if err := exchange.bound.authenticate(ctx, req, body); err != nil {
		if ctx.Err() != nil {
			return nil, exchange.fail(ClassCancelled, nil)
		}
		return nil, exchange.fail(ClassCredential, nil)
	}
	maps.Copy(req.Header, x.Bindings.PinnedHeaders)
	// Skills use the GA contract the pinned SDK parses (id-addressed
	// versions, latest_version_id). The dated beta header would opt
	// into legacy response shapes with incompatible identities, so
	// it is deliberately not sent.
	return s.doPinnedRequest(ctx, p, exchange, req, openai.ParseErrorBody)
}
