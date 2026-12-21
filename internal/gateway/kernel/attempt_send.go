package kernel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/usage"
)

func (run attemptRun) prepare() (attemptPlan, *attemptEnd) {
	s, x, a, state := run.server, run.x, run.target, run.state
	if err := s.core.services.bindExchange(x, run.provider, run.slot, a.UpstreamModel, run.connector, state).validateBaseEndpoint(run.provider.Endpoint); err != nil {
		return attemptPlan{}, ended(ClassConnect, nil)
	}
	prepared, err := x.preparation().generationRequest(run.provider, a.TargetID, a.UpstreamModel)
	if err != nil {
		return attemptPlan{}, ended(ClassProtocol, nil)
	}
	document, session, err := run.reasoning(prepared)
	if err != nil {
		return attemptPlan{}, ended(ClassProtocol, nil)
	}
	x.Accounting.reasoning = session
	x.Accounting.guard.Input = prepared.guardrailSegments
	reader := invoke.NewResponseReader(prepared.config, prepared.wire, x.model.generation.parsed.Stream, int(s.Config.MaxEventBytes), s.Config.MaxResponseBytes)
	responseRequest, err := wire.NewRequest(prepared.wire, x.model.generation.parsed.Route, reader.Streaming(), document)
	if err != nil {
		return attemptPlan{}, ended(ClassProtocol, nil)
	}
	codec := protocols.PrepareResponse(responseRequest, x.model.generation.parsed, x.Plan.named().Slug, protocols.EmbeddingEncoding(x.model.generation.parsed, nil)).WithReplay(session.Replay())
	deadline, _ := run.ctx.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return attemptPlan{}, ended(ClassTimeout, &AttemptFailure{overall: true})
	}
	sending, cancel := context.WithCancel(run.traced)
	firstByte := time.AfterFunc(min(a.Timeout, remaining), func() { state.reason.CompareAndSwap(0, 1); cancel() })
	return attemptPlan{
		config: prepared.config, format: prepared.wire, contract: prepared.plan, reader: reader, codec: codec,
		body:    prepared.config.WrapRequest(document.Bytes(), a.UpstreamModel),
		sending: sending, cancel: cancel, firstByte: firstByte,
	}, nil
}

func (run attemptRun) send(plan attemptPlan, fact events.AttemptFact) (attemptSent, *attemptEnd) {
	s, x, a := run.server, run.x, run.target
	unsent := attemptSent{plan: plan, config: plan.config, fact: fact}
	endpoint, err := transport.Endpoints().URL(plan.config, plan.format, a.UpstreamModel, plan.reader.Streaming())
	if err != nil {
		return unsent, ended(ClassProtocol, nil)
	}
	exchange := s.core.services.bindExchange(x, run.provider, run.slot, a.UpstreamModel, plan.config, run.state)
	req, err := exchange.request(plan.sending, http.MethodPost, endpoint, bytes.NewReader(plan.body), make(http.Header))
	if err != nil {
		return unsent, ended(ClassConnect, nil)
	}
	run.trace.InjectUpstream(req.Header)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "olp/gateway")
	req.Header.Set("Accept", plan.reader.Accept())
	config := run.sendingConfig(plan)
	exchange.config = config
	if end := run.authenticate(plan, exchange, req); end != nil {
		return unsent, end
	}
	client, err := exchange.dispatchClient(plan.sending)
	if err != nil {
		return unsent, ended(ClassCredential, nil)
	}
	parallel, end := run.announce(plan)
	announced := attemptSent{plan: plan, config: config, fact: fact, parallel: parallel}
	if end != nil {
		return announced, end
	}
	resp, err := exchange.do(client, req) //nolint:bodyclose // attemptSent.release closes the body
	if err != nil {
		return announced, ended(run.state.classify(err, false), nil)
	}
	return run.accept(attemptSent{plan: plan, config: config, fact: fact, parallel: parallel, response: resp}, req.URL)
}

func (run attemptRun) sendingConfig(plan attemptPlan) connectors.Config {
	if plan.contract != nil {
		return plan.config
	}
	return plan.config.WithTransformedCallerHeaders(run.x.model.generation.parsed.Family, plan.format, run.x.Input.semantics.semanticHeaders)
}

func (run attemptRun) authenticate(plan attemptPlan, exchange *boundExchange, req *http.Request) *attemptEnd {
	err := exchange.authenticate(plan.sending, req, plan.body)
	switch {
	case err == nil:
		return nil
	case plan.sending.Err() != nil:
		return ended(run.state.classify(err, false), nil)
	case errors.Is(err, transport.ErrSigningUnavailable):
		// The plugin couldn't sign the request, which says nothing
		// about the credential: the upstream is out of reach from
		// here, like one the gateway can't connect to.
		return ended(ClassConnect, nil)
	}
	return ended(ClassCredential, nil)
}

func (run attemptRun) announce(plan attemptPlan) (*guardeval.Parallel, *attemptEnd) {
	s, x := run.server, run.x
	if plan.contract != nil && plan.contract.ToolContinuation() {
		if err := x.model.generation.continuation.Claim(plan.sending, x.Plan.Leg.Route, plan.contract, run.target, run.slot); err != nil {
			return nil, ended(ClassProtocol, &AttemptFailure{contractCode: "continuation_unavailable", noRetry: true})
		}
	}
	parallel := x.inspection().StartParallel(plan.sending, s.Log, plan.cancel)
	if x.model.workflow == nil {
		return parallel, nil
	}
	if e := s.core.sessions.MarkSessionDispatched(plan.sending, x); e != nil {
		return parallel, ended(ClassConnect, &AttemptFailure{contractCode: e.Code, noRetry: true})
	}
	return parallel, nil
}

func (run attemptRun) accept(sent attemptSent, endpoint *url.URL) (attemptSent, *attemptEnd) {
	s, resp := run.server, sent.response
	received := s.Now().Sub(sent.fact.StartedAt)
	fact := sent.fact
	fact.FirstByte = &received
	fact.Status = resp.StatusCode
	fact.ProviderRequestID = run.providerRequestID(sent, endpoint)
	answered := attemptSent{plan: sent.plan, config: sent.config, fact: fact, parallel: sent.parallel, response: resp}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		run.state.accepted = true
		return answered, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ErrorBodyLimit))
	status, rejection := sent.config.Rejection(resp.StatusCode, raw)
	f := &AttemptFailure{Status: status, upstream: run.x.Accounting.redacted(openai.ParseErrorBody(rejection))}
	class := run.state.rejected(status, f.upstream)
	if class == classRateLimit || (class == ClassUpstreamServer && resp.StatusCode == http.StatusServiceUnavailable) {
		f.retryAfter = upstream.RetryAfter(resp.Header.Get("Retry-After"), s.Now())
	}
	return answered, ended(class, f)
}

func (run attemptRun) providerRequestID(sent attemptSent, endpoint *url.URL) string {
	header := sent.config.RequestIDHeader(endpoint)
	if header == "" || sent.plan.format != wire.Anthropic {
		return ""
	}
	ids := sent.response.Header.Values(header)
	if len(ids) != 1 || !usage.ValidProviderRequestID(ids[0]) || run.x.Accounting.sensitive.Contains(ids[0]) {
		return ""
	}
	return ids[0]
}
