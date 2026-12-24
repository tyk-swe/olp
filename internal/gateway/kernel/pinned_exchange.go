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
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type PinnedExchange struct {
	request  *Run
	state    attemptState
	index    int
	detached *events.AttemptFact
	route    *routing.Route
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
	if e.detached != nil {
		return e.detached
	}
	return &e.request.Accounting.facts[e.index]
}

// Attach merges a detached concurrent exchange into its parent Run in
// deterministic order after the worker pool completes.
func (e *PinnedExchange) Attach() {
	if e == nil || e.detached == nil {
		return
	}
	x := e.request
	x.mu.Lock()
	defer x.mu.Unlock()
	fact := *e.detached
	fact.Ordinal = len(x.Accounting.facts) + 1
	e.index = len(x.Accounting.facts)
	x.Accounting.facts = append(x.Accounting.facts, fact)
	x.Accounting.attemptCount, x.Accounting.attemptVendor = fact.Ordinal, fact.VendorID
	x.Bindings.pinned = append(x.Bindings.pinned, e)
	e.detached = nil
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

type PinnedRequestSpec struct {
	Method      string
	Endpoint    string
	Body        io.Reader
	Length      int64
	ContentType string
	Accept      string
	Headers     http.Header
}

type pinnedRequestSpec struct {
	method             string
	endpoint           string
	validateEndpoint   func(*PinnedExchange, string) (string, error)
	body               io.Reader
	contentLength      *int64
	signBody           []byte
	headers            http.Header
	postAuthCopy       http.Header
	postAuthReplace    http.Header
	cancelOnAuthCtxErr bool
	decodeError        func(http.Header, []byte) *wire.UpstreamError
}

func parseOpenAIErrorBody(_ http.Header, body []byte) *wire.UpstreamError {
	return openai.ParseErrorBody(body)
}

func (s *Retained) PinnedPost(ctx context.Context, x *Run, p *Pin, endpoint string, body []byte, contentType, accept string, decodeError func(http.Header, []byte) *wire.UpstreamError) (*PinnedResponse, *AttemptFailure) {
	return s.sendPinned(ctx, x, p, pinnedRequestSpec{
		method:             http.MethodPost,
		endpoint:           endpoint,
		body:               bytes.NewReader(body),
		signBody:           body,
		headers:            http.Header{"Content-Type": {contentType}, "Accept": {accept}},
		cancelOnAuthCtxErr: true,
		decodeError:        decodeError,
	})
}

func (s *Retained) PinnedRequest(ctx context.Context, x *Run, p *Pin, spec PinnedRequestSpec) (*PinnedResponse, *AttemptFailure) {
	baseHeaders := http.Header{}
	if spec.Accept != "" {
		baseHeaders.Set("Accept", spec.Accept)
	}
	if spec.ContentType != "" {
		baseHeaders.Set("Content-Type", spec.ContentType)
	}
	var contentLength *int64
	if spec.Body != nil {
		length := spec.Length
		contentLength = &length
	}
	return s.sendPinned(ctx, x, p, pinnedRequestSpec{
		method:             spec.Method,
		endpoint:           spec.Endpoint,
		validateEndpoint:   s.validatePinnedRequestEndpoint,
		body:               spec.Body,
		contentLength:      contentLength,
		headers:            baseHeaders,
		postAuthReplace:    spec.Headers,
		cancelOnAuthCtxErr: true,
		decodeError:        parseOpenAIErrorBody,
	})
}

func (s *Retained) sendPinned(ctx context.Context, x *Run, p *Pin, spec pinnedRequestSpec) (*PinnedResponse, *AttemptFailure) {
	exchange := s.beginPinned(ctx, x, p, spec.method)
	req, failure := s.preparePinnedRequest(ctx, exchange, spec)
	if failure != nil {
		return nil, failure
	}
	return s.doPinnedRequest(ctx, p, exchange, req, spec.decodeError)
}

func (s *Retained) preparePinnedRequest(ctx context.Context, exchange *PinnedExchange, spec pinnedRequestSpec) (*http.Request, *AttemptFailure) {
	target := spec.endpoint
	if spec.validateEndpoint != nil {
		validated, err := spec.validateEndpoint(exchange, target)
		if err != nil {
			return nil, exchange.fail(ClassConnect, nil)
		}
		target = validated
	}
	req, err := http.NewRequestWithContext(ctx, spec.method, target, spec.body)
	if err != nil {
		return nil, exchange.fail(ClassConnect, nil)
	}
	req.Header.Set("User-Agent", "olp/gateway")
	for name, values := range spec.headers {
		for _, value := range values {
			req.Header.Set(name, value)
		}
	}
	if spec.contentLength != nil {
		req.ContentLength = *spec.contentLength
	}
	if err := exchange.bound.authenticate(ctx, req, spec.signBody); err != nil {
		if spec.cancelOnAuthCtxErr && ctx.Err() != nil {
			return nil, exchange.fail(ClassCancelled, nil)
		}
		return nil, exchange.fail(ClassCredential, nil)
	}
	maps.Copy(req.Header, spec.postAuthCopy)
	for name, values := range spec.postAuthReplace {
		req.Header.Del(name)
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	return req, nil
}

func (s *Retained) validatePinnedRequestEndpoint(_ *PinnedExchange, endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.User != nil {
		return "", errors.New("invalid pinned endpoint")
	}
	validationURL := *parsed
	validationURL.RawQuery, validationURL.ForceQuery = "", false
	if _, err := s.Egress.ValidateEndpoint(validationURL.String()); err != nil {
		return "", err
	}
	return parsed.String(), nil
}

func validateBoundEndpoint(exchange *PinnedExchange, endpoint string) (string, error) {
	if err := exchange.bound.validateEndpoint(endpoint); err != nil {
		return "", err
	}
	return endpoint, nil
}

func pinnedAcceptHeader(x *Run) string {
	if x.Input.mode == "streaming" && (x.Identity.family == wire.GeminiInteractions || x.Identity.family == wire.Responses) {
		return "text/event-stream"
	}
	if x.Bindings.PinnedBinary {
		return "application/binary"
	}
	return "application/json"
}

func (s *Retained) beginPinned(ctx context.Context, x *Run, p *Pin, method string) *PinnedExchange {
	fact := s.core.settle.newFact(x, p.Attempt, p.Slot, len(x.Accounting.facts)+1, &p.Provider)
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
	exchange.bound = s.core.services.bindExchange(x, &p.Provider, p.Slot, p.Model, p.Provider.Connector(), &exchange.state)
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

func (s *Retained) beginPinnedDetached(ctx context.Context, x *Run, p *Pin, route *routing.Route, admission *pinned.AdmissionPlan, method string) *PinnedExchange {
	x.mu.Lock()
	fact := s.core.settle.newFactForRoute(x, p.Attempt, p.Slot, route, 0, &p.Provider)
	x.mu.Unlock()
	fact.Mode = x.Input.mode
	if admission != nil {
		fact.PricingPinned = true
	}
	if p.Hold != nil {
		fact.Budgets = p.Hold.budgets
	}
	retainedBillable := x.Bindings.retained.Metered || admission != nil && (fact.Price != nil || fact.CardRev != nil)
	nativeBillable := (x.Identity.family == wire.GeminiInteractions || x.Identity.family == wire.Bedrock || x.Identity.family == wire.BedrockInvoke) && x.Caller.actor != "api_key_resource"
	detached := new(events.AttemptFact)
	*detached = fact
	exchange := &PinnedExchange{
		state:    attemptState{parent: ctx, classifier: upstream.Classifier{AtMostOnce: method == http.MethodPost, Declared: p.Provider.Connector().Classification()}},
		request:  x,
		detached: detached,
		route:    route,
		hold:     p.Hold,
		billable: retainedBillable || nativeBillable,
		now:      s.Now,
	}
	exchange.bound = s.core.services.bindExchange(x, &p.Provider, p.Slot, p.Model, p.Provider.Connector(), &exchange.state)
	if exchange.hold != nil {
		exchange.hold.pinned = append(exchange.hold.pinned, exchange)
	}
	return exchange
}

func (s *Retained) doPinnedRequest(ctx context.Context, p *Pin, exchange *PinnedExchange, req *http.Request, decodeError func(http.Header, []byte) *wire.UpstreamError) (*PinnedResponse, *AttemptFailure) {
	client, err := exchange.bound.client(ctx)
	if err != nil {
		return nil, exchange.fail(ClassCredential, nil)
	}
	resp, err := exchange.bound.do(client, req)
	x := exchange.request
	dispatched := exchange.state.dispatched.Load() || resp != nil
	exchange.state.dispatched.Store(dispatched)
	x.mu.Lock()
	x.Accounting.dispatched = x.Accounting.dispatched || dispatched
	if dispatched && exchange.hold != nil {
		route := exchange.route
		if route == nil {
			route = x.Plan.Leg.Route
		}
		x.Accounting.holds.Spend(exchange.hold.budgets, x.attemptBoundsForRoute(p.Attempt, route))
	}
	x.mu.Unlock()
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
	var stated *wire.UpstreamError
	if decodeError != nil {
		stated = decodeError(resp.Header, raw)
	}
	x.mu.Lock()
	redacted := x.Accounting.redacted(stated)
	x.mu.Unlock()
	failure := &AttemptFailure{Status: resp.StatusCode, upstream: redacted}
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
	latest, settled, reconciled := collectPinnedSettlement(hold)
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
		s.core.health.Record(hold.provider, *latest.Fact(), true)
	}
}

func collectPinnedSettlement(hold *dispatchHold) (*PinnedExchange, admission.TokenUsage, bool) {
	var latest *PinnedExchange
	settled := admission.TokenUsage{Credit: true}
	reconciled := false
	for _, exchange := range hold.pinned {
		exchange.end()
		if !exchange.state.dispatched.Load() {
			continue
		}
		latest = exchange
		var matched bool
		settled, matched = accumulatePinnedUsage(settled, exchange.Fact(), hold.demand)
		reconciled = reconciled || matched
	}
	return latest, settled, reconciled
}

func accumulatePinnedUsage(settled admission.TokenUsage, fact *events.AttemptFact, demand quota.TokenDemand) (admission.TokenUsage, bool) {
	usage := quota.SettledAttemptUsage(fact, demand)
	if usage == nil {
		return admission.TokenUsage{
			Input:  quota.AddBounded(settled.Input, demand.Input),
			Output: quota.AddBounded(settled.Output, demand.Output),
			Total:  quota.AddBounded(settled.Total, demand.Total),
			Credit: false,
		}, false
	}
	return admission.TokenUsage{
		Input:  quota.AddBounded(settled.Input, usage.Input),
		Output: quota.AddBounded(settled.Output, usage.Output),
		Total:  quota.AddBounded(settled.Total, usage.Total),
		Credit: settled.Credit && usage.Credit,
	}, true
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
	req, failure := s.preparePinnedRequest(ctx, exchange, pinnedRequestSpec{
		method:       http.MethodPost,
		endpoint:     endpoint,
		body:         body,
		headers:      http.Header{"Content-Type": {contentType}, "Accept": {"application/json"}},
		postAuthCopy: x.Bindings.PinnedHeaders,
	})
	if failure != nil {
		return nil, failure
	}
	resp, failure := s.doPinnedRequest(ctx, p, exchange, req, parseOpenAIErrorBody)
	return finishPinnedUpload(exchange, resp, failure, finishUpload())
}

func finishPinnedUpload(exchange *PinnedExchange, resp *PinnedResponse, failure *AttemptFailure, sendErr error) (*PinnedResponse, *AttemptFailure) {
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
	return s.sendPinned(ctx, x, p, pinnedDoSpec(x, method, endpoint, body, contentType))
}

// PinnedDoDetached executes a pinned upstream request using a detached
// PinnedExchange so concurrent workers never race on x.Accounting.facts.
// Callers must invoke exchange.Attach() in deterministic order once workers finish.
func (s *Retained) PinnedDoDetached(ctx context.Context, x *Run, p *Pin, route *routing.Route, admission *pinned.AdmissionPlan, method, endpoint string, body []byte, contentType string) (*PinnedResponse, *PinnedExchange, *AttemptFailure) {
	spec := pinnedDoSpec(x, method, endpoint, body, contentType)
	exchange := s.beginPinnedDetached(ctx, x, p, route, admission, spec.method)
	req, failure := s.preparePinnedRequest(ctx, exchange, spec)
	if failure != nil {
		return nil, exchange, failure
	}
	resp, failure := s.doPinnedRequest(ctx, p, exchange, req, spec.decodeError)
	return resp, exchange, failure
}

func pinnedDoSpec(x *Run, method, endpoint string, body []byte, contentType string) pinnedRequestSpec {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	baseHeaders := http.Header{"Accept": {pinnedAcceptHeader(x)}}
	if contentType != "" {
		baseHeaders.Set("Content-Type", contentType)
	}
	// Skills use the GA contract the pinned SDK parses (id-addressed
	// versions, latest_version_id). The dated beta header would opt
	// into legacy response shapes with incompatible identities, so
	// it is deliberately not sent.
	return pinnedRequestSpec{
		method:             method,
		endpoint:           endpoint,
		validateEndpoint:   validateBoundEndpoint,
		body:               reader,
		signBody:           body,
		headers:            baseHeaders,
		postAuthCopy:       x.Bindings.PinnedHeaders,
		cancelOnAuthCtxErr: true,
		decodeError:        parseOpenAIErrorBody,
	}
}
