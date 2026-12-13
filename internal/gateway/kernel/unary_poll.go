package kernel

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/upstream"
)

const (
	maxUnaryPolls   = 240
	pollInterval    = time.Second
	minPollInterval = 100 * time.Millisecond
	maxPollInterval = 30 * time.Second
	pollCancelBound = 5 * time.Second
)

type unaryFailure struct {
	class   string
	failure *AttemptFailure
}

type unaryExchange struct {
	now        func() time.Time
	dispatched func(context.Context, *Run) *fault.Error
	ctx        context.Context
	x          *Run
	state      *attemptState
	plan       *unary.Plan
	client     *http.Client
	bound      *boundExchange
	fact       *events.AttemptFact
	bodyCap    int
	inject     func(http.Header)
}

func (e *unaryExchange) do(method, target string, body []byte) (*http.Response, *unaryFailure) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := e.bound.request(e.ctx, method, target, reader, make(http.Header))
	if err != nil {
		return nil, &unaryFailure{class: ClassConnect}
	}
	e.inject(req.Header)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "olp/gateway")
	if err := e.bound.authenticate(e.ctx, req, body); err != nil {
		if e.ctx.Err() != nil {
			return nil, &unaryFailure{class: e.state.classify(err, false)}
		}
		return nil, &unaryFailure{class: ClassCredential}
	}
	if e.x.model.workflow != nil && e.x.Accounting.sessionDebit != nil && !e.x.Accounting.sessionDebit.Dispatched() {
		if failure := e.dispatched(e.ctx, e.x); failure != nil {
			return nil, &unaryFailure{class: ClassConnect, failure: &AttemptFailure{contractCode: failure.Code, noRetry: true}}
		}
	}
	response, err := e.bound.do(e.client, req)
	if err != nil {
		return nil, &unaryFailure{class: e.state.classify(err, false)}
	}
	if e.fact.FirstByte == nil {
		received := e.now().Sub(e.fact.StartedAt)
		e.fact.FirstByte = &received
	}
	return response, nil
}

func (e *unaryExchange) rejected(response *http.Response) *unaryFailure {
	raw, _ := io.ReadAll(io.LimitReader(response.Body, ErrorBodyLimit))
	_ = response.Body.Close()
	e.fact.Status = response.StatusCode
	failure := &AttemptFailure{Status: response.StatusCode, upstream: e.x.Accounting.redacted(openai.ParseErrorBody(raw))}
	class := e.state.rejected(response.StatusCode, failure.upstream)
	if class == classRateLimit {
		failure.retryAfter = upstream.RetryAfter(response.Header.Get("Retry-After"), e.now())
	}
	return &unaryFailure{class: class, failure: failure}
}

func isJSONResponseMediaType(mediaType string) bool {
	return mediaType == "application/json" || mediaType == "text/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json"))
}

func (e *unaryExchange) readJSON(response *http.Response) ([]byte, *unaryFailure) {
	defer func() { _ = response.Body.Close() }()
	ct := strings.TrimSpace(response.Header.Get("Content-Type"))
	if ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || !isJSONResponseMediaType(mediaType) {
			return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
		}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, int64(e.bodyCap)+1))
	if err != nil {
		return nil, &unaryFailure{class: e.state.classify(err, false)}
	}
	if len(raw) > e.bodyCap {
		return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
	}
	return raw, nil
}

func (e *unaryExchange) run(method, submit string, body []byte) ([]byte, *unaryFailure) {
	response, failure := e.do(method, submit, body)
	if failure != nil {
		return nil, failure
	}
	e.fact.Status = response.StatusCode
	if e.plan.Transport() != operations.TransportPoll202 {
		if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
			return nil, e.rejected(response)
		}
		e.state.accepted = true
		return e.readJSON(response)
	}
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated {
		e.state.accepted = true
		raw, readFailure := e.readJSON(response)
		if readFailure != nil {
			return nil, readFailure
		}
		return e.terminal(raw)
	}
	if response.StatusCode != http.StatusAccepted {
		return nil, e.rejected(response)
	}
	e.state.accepted = true
	location, err := e.plan.PollLocation(submit, response.Header)
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, ErrorBodyLimit))
	_ = response.Body.Close()
	if err != nil {
		return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
	}
	if err := e.bound.validateEndpoint(location); err != nil {
		return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
	}
	return e.poll(location)
}

func (e *unaryExchange) terminal(raw []byte) ([]byte, *unaryFailure) {
	state, err := e.plan.PollState(raw)
	if err != nil {
		return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
	}
	switch state {
	case operations.PollSucceeded:
		return raw, nil
	case operations.PollFailed:
		return nil, e.failedPollResult()
	}
	return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
}

func (e *unaryExchange) failedPollResult() *unaryFailure {
	e.state.settled = true
	return &unaryFailure{class: ClassUpstreamServer, failure: &AttemptFailure{Status: http.StatusOK, overall: true}}
}

func (e *unaryExchange) poll(location string) ([]byte, *unaryFailure) {
	var waitHeader http.Header
	for polls := 0; polls < maxUnaryPolls; polls++ {
		if polls > 0 {
			if failure := e.wait(location, waitHeader); failure != nil {
				return nil, failure
			}
		}
		response, failure := e.do(http.MethodGet, location, nil)
		if failure != nil {
			if e.ctx.Err() != nil {
				e.cancelPoll(location)
				return nil, failure
			}
			waitHeader = nil
			continue
		}
		waitHeader = response.Header
		switch {
		case response.StatusCode == http.StatusOK:
			e.fact.Status = response.StatusCode
			raw, readFailure := e.readJSON(response)
			if readFailure != nil {
				if e.ctx.Err() != nil {
					e.cancelPoll(location)
				}
				return nil, readFailure
			}
			state, err := e.plan.PollState(raw)
			if err != nil {
				return nil, &unaryFailure{class: ClassProtocol, failure: &AttemptFailure{contractCode: "fidelity_protocol_violation"}}
			}
			if state == operations.PollSucceeded {
				return raw, nil
			}
			if state == operations.PollFailed {
				return nil, e.failedPollResult()
			}
		case response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, ErrorBodyLimit))
			_ = response.Body.Close()
		default:
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, ErrorBodyLimit))
			_ = response.Body.Close()
			return nil, &unaryFailure{class: ClassAmbiguous}
		}
	}
	e.cancelPoll(location)
	return nil, &unaryFailure{class: ClassTimeout, failure: &AttemptFailure{overall: true}}
}

func (e *unaryExchange) wait(location string, header http.Header) *unaryFailure {
	wait := pollInterval
	if header != nil && header.Get("Retry-After") != "" {
		wait = min(max(upstream.RetryAfter(header.Get("Retry-After"), e.now()), minPollInterval), maxPollInterval)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-e.ctx.Done():
		e.cancelPoll(location)
		return &unaryFailure{class: e.state.classify(e.ctx.Err(), false)}
	}
}

func (e *unaryExchange) cancelPoll(location string) {
	method, target, ok := e.plan.CancelPoll(location)
	if !ok || method == "" || target == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(e.ctx), pollCancelBound)
	defer cancel()
	req, err := e.bound.request(ctx, method, target, nil, make(http.Header))
	if err != nil {
		return
	}
	e.inject(req.Header)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "olp/gateway")
	if err := e.bound.authenticate(ctx, req, nil); err != nil {
		return
	}
	response, err := e.bound.do(e.client, req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, ErrorBodyLimit))
	_ = response.Body.Close()
}
