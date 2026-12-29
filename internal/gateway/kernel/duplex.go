package kernel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"time"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/usage"
)

type DuplexPeer = duplex.Peer

type streamContextPeer struct {
	DuplexPeer
	cancel context.CancelFunc
}

func (p *streamContextPeer) Close(code websocket.StatusCode, reason string) error {
	defer p.cancel()
	return p.DuplexPeer.Close(code, reason)
}

func (p *streamContextPeer) CloseNow() error {
	defer p.cancel()
	return p.DuplexPeer.CloseNow()
}

type DuplexOpener func(ctx context.Context, auth *transport.Auth, cfg connectors.Config, secret []byte, client *http.Client) (DuplexPeer, egress.Sensitive, error)

func (s *Sessions) DialCustomDuplex(ctx context.Context, x *Run, p *Pin, endpoint string, open DuplexOpener, classifyErr func(error) (string, *fault.Error)) (DuplexPeer, *fault.Error) {
	fact := s.settle.newFact(x, p.Attempt, p.Slot, len(x.Accounting.facts)+1, &p.Provider)
	fact.Mode = "realtime"
	if p.Hold != nil {
		fact.Budgets = p.Hold.budgets
	}
	finish := func(class string, e *fault.Error) (DuplexPeer, *fault.Error) {
		fact.Class = class
		fact.Duration = s.Now().Sub(fact.StartedAt)
		fact.RecordEvidence(false)
		x.Accounting.facts = append(x.Accounting.facts, fact)
		return nil, e
	}
	if _, err := s.Egress.ValidateEndpoint(endpoint); err != nil {
		return finish(ClassConnect, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address is not permitted."))
	}
	dialCtx, cancel := context.WithCancel(ctx)
	dialTimer := time.AfterFunc(p.Attempt.Timeout, cancel)
	peer, err := s.openCustomDuplex(dialCtx, x, p, open)
	dialTimer.Stop()
	if err != nil {
		cancel()
		class, failure := classifyErr(err)
		return finish(class, failure)
	}
	fact.Class = "success"
	fact.Status = http.StatusOK
	fact.Committed = true
	if fact.Interaction != nil {
		fact.Interaction.UpstreamState = upstream.Accepted
	}
	fact.Duration = s.Now().Sub(fact.StartedAt)
	fact.RecordEvidence(true)
	x.Accounting.facts = append(x.Accounting.facts, fact)
	x.Accounting.dispatched = true
	if p.Hold != nil {
		x.Accounting.holds.Spend(p.Hold.budgets, x.attemptBounds(p.Attempt))
	}
	return &streamContextPeer{DuplexPeer: peer, cancel: cancel}, nil
}

func (s *Sessions) openCustomDuplex(ctx context.Context, x *Run, p *Pin, open DuplexOpener) (DuplexPeer, error) {
	secret, err := s.services.slotSecret(ctx, x, p.Slot, &p.Provider, p.Model)
	if err != nil {
		return nil, err
	}
	client, err := s.services.providerClient(ctx, x.Identity.release, &p.Provider, p.Slot)
	if err != nil {
		return nil, err
	}
	peer, applied, err := open(ctx, s.services.Auth(), p.Provider.Connector(), secret, client)
	x.Accounting.sensitive.Include(applied)
	return peer, err
}

type RealtimeDialOptions struct {
	Subprotocols []string
	Headers      http.Header
}

func (s *Sessions) RealtimeDial(ctx context.Context, x *Run, p *Pin, endpoint string, subprotocols ...string) (*websocket.Conn, *fault.Error) {
	return s.RealtimeDialWithOptions(ctx, x, p, endpoint, RealtimeDialOptions{Subprotocols: subprotocols})
}

func (s *Sessions) RealtimeDialWithOptions(ctx context.Context, x *Run, p *Pin, endpoint string, dialOpts RealtimeDialOptions) (*websocket.Conn, *fault.Error) {
	fact := s.settle.newFact(x, p.Attempt, p.Slot, len(x.Accounting.facts)+1, &p.Provider)
	fact.Mode = "realtime"
	state := attemptState{parent: ctx, classifier: upstream.Classifier{Declared: p.Provider.Connector().Classification()}}
	ctx = httptrace.WithClientTrace(ctx, state.trace())
	if p.Hold != nil {
		fact.Budgets = p.Hold.budgets
	}
	finish := func(class string, e *fault.Error) *fault.Error {
		fact.Class = class
		fact.Duration = s.Now().Sub(fact.StartedAt)
		x.Accounting.dispatched = x.Accounting.dispatched || state.dispatched.Load()
		fact.RecordEvidence(state.evidence().Acceptance().Unresolved())
		x.Accounting.facts = append(x.Accounting.facts, fact)
		return e
	}
	prep, setupClass, setupErr := s.prepareWebSocketDial(ctx, x, p, endpoint, dialOpts.Headers)
	if setupErr != nil {
		return nil, finish(setupClass, setupErr)
	}
	opts := &websocket.DialOptions{HTTPClient: prep.client, HTTPHeader: prep.headers}
	if len(dialOpts.Subprotocols) > 0 {
		opts.Subprotocols = dialOpts.Subprotocols
	}
	conn, resp, err := websocket.Dial(ctx, prep.url, opts)
	if resp != nil {
		state.dispatched.Store(true)
	}
	x.Accounting.dispatched = x.Accounting.dispatched || state.dispatched.Load()
	if state.dispatched.Load() && p.Hold != nil {
		x.Accounting.holds.Spend(p.Hold.budgets, x.attemptBounds(p.Attempt))
	}
	if err != nil {
		if resp != nil && resp.StatusCode != 0 && ctx.Err() == nil {
			fact.Status = resp.StatusCode
			class, failure := parseUpstreamRejection(resp, p.Provider.Connector(), x, &state, s.Now)
			if failure.retryAfter > 0 {
				fact.RetryAfter = &failure.retryAfter
			}
			if fact.Interaction != nil {
				fact.Interaction.UpstreamState = state.evidence().Acceptance()
			}
			return nil, finish(class, UpstreamError(failure))
		}
		if resp != nil {
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			fact.Status, state.status = resp.StatusCode, resp.StatusCode
		}
		evidence := state.evidence()
		evidence.Interrupted, evidence.Err = ctx.Err(), err
		outcome := state.classifier.Classify(evidence)
		if fact.Interaction != nil {
			fact.Interaction.UpstreamState = outcome.Acceptance
		}
		return nil, finish(string(outcome.Class), UpstreamError(&AttemptFailure{class: string(outcome.Class), Status: fact.Status}))
	}
	fact.Class = "success"
	fact.Status = http.StatusOK
	if fact.Interaction != nil {
		fact.Interaction.UpstreamState = upstream.Accepted
	}
	fact.Committed = true
	fact.Duration = s.Now().Sub(fact.StartedAt)
	fact.RecordEvidence(true)
	x.Accounting.facts = append(x.Accounting.facts, fact)
	return conn, nil
}

func (s *Sessions) EndRelay(x *Run) {
	fact := x.Accounting.LastAttemptFact()
	fact.Duration = s.Now().Sub(fact.StartedAt)
}

func (x *Accounting) MarkLastAttemptUncertain(class string) {
	fact := x.LastAttemptFact()
	if fact == nil {
		return
	}
	fact.Class, fact.BillingUncertain = class, true
	if fact.Interaction != nil {
		fact.Interaction.UpstreamState = upstream.Unknown
	}
}

func (s *Sessions) ReauthorizeDuplexSession(ctx context.Context, x *Run, token string, p *Pin) (string, error) {
	check := s.checkSessionAuthority(ctx, x, token, x.Caller.Authority().ID, p)
	switch check.Status {
	case sessionAuthorized:
		return "", nil
	case sessionBudgetChanged:
		return "consumption budget changed", duplex.ErrAuthority
	default:
		return "authority revoked", duplex.ErrAuthority
	}
}

type DuplexRelayFaults struct {
	Incomplete     *fault.Error
	ProviderError  *fault.Error
	Protocol       *fault.Error
	ClientProtocol *fault.Error
	Authority      *fault.Error
}

func FinishDuplexRelay(x *Run, usageRecord *wire.Usage, usageComplete bool, relayErr error, faults DuplexRelayFaults) (int, *Outcome) {
	class, cancelled := classifyDuplexRelayError(x.Plan.Strict(), relayErr)
	recordDuplexRelayFact(x.Accounting.LastAttemptFact(), usageRecord, usageComplete, relayErr, class)
	if relayErr == nil {
		if x.Plan.Strict() {
			return http.StatusSwitchingProtocols, &Outcome{Committed: true}
		}
		return http.StatusOK, &Outcome{Committed: true}
	}
	x.Accounting.Failure = faults.Incomplete
	if !x.Plan.Strict() {
		return http.StatusBadGateway, nil
	}
	switch {
	case errors.Is(relayErr, duplex.ErrProviderError):
		x.Accounting.Failure = faults.ProviderError
	case errors.Is(relayErr, duplex.ErrProtocol):
		x.Accounting.Failure = faults.Protocol
	case errors.Is(relayErr, duplex.ErrClientProtocol):
		x.Accounting.Failure = faults.ClientProtocol
	case errors.Is(relayErr, duplex.ErrAuthority):
		x.Accounting.Failure = faults.Authority
	case class == ClassCancelled:
		x.Accounting.Failure = ClassFailure(ClassCancelled)
	case class == ClassTimeout:
		x.Accounting.Failure = ClassFailure(ClassTimeout)
	}
	return http.StatusSwitchingProtocols, &Outcome{Err: x.Accounting.Failure, Committed: true, Cancelled: cancelled}
}

func classifyDuplexRelayError(strict bool, relayErr error) (string, bool) {
	if !strict || relayErr == nil {
		return ClassProtocol, false
	}
	switch {
	case errors.Is(relayErr, duplex.ErrProviderError):
		return ClassUpstreamServer, false
	case errors.Is(relayErr, duplex.ErrClientClosed), errors.Is(relayErr, context.Canceled):
		return ClassCancelled, true
	case errors.Is(relayErr, duplex.ErrClientProtocol), errors.Is(relayErr, duplex.ErrProtocol):
		return ClassProtocol, false
	case errors.Is(relayErr, duplex.ErrAuthority):
		return ClassCredential, false
	case errors.Is(relayErr, context.DeadlineExceeded):
		return ClassTimeout, false
	default:
		return ClassAmbiguous, false
	}
}

func recordDuplexRelayFact(fact *events.AttemptFact, usageRecord *wire.Usage, usageComplete bool, relayErr error, class string) {
	if fact == nil {
		return
	}
	fact.Usage = usageRecord
	if usageRecord != nil {
		fact.UsageObserved, fact.UsageComplete, fact.BillingUncertain = true, usageComplete && relayErr == nil, !usageComplete || relayErr != nil
	} else {
		fact.UsageComplete, fact.BillingUncertain = false, true
	}
	if relayErr != nil {
		fact.Class = class
		if fact.Interaction != nil {
			if errors.Is(relayErr, duplex.ErrProviderError) {
				fact.Interaction.UpstreamState = upstream.Terminal
			} else {
				fact.Interaction.UpstreamState = upstream.Unknown
			}
		}
		return
	}
	if fact.Interaction != nil {
		fact.Interaction.UpstreamState, fact.Interaction.ClientState = upstream.Terminal, usage.ClientTerminal
	}
}

type preparedWebSocket struct {
	url     string
	client  *http.Client
	headers http.Header
}

func (s *Sessions) prepareWebSocketDial(ctx context.Context, x *Run, p *Pin, endpoint string, extraHeaders http.Header) (preparedWebSocket, string, *fault.Error) {
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return preparedWebSocket{}, ClassConnect, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	if err := s.services.applySlotCredential(ctx, x, probe, p.Provider.Connector(), p.Slot, nil, &p.Provider, p.Model); err != nil {
		return preparedWebSocket{}, ClassCredential, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider credential could not be applied.")
	}
	for name, values := range extraHeaders {
		if len(probe.Header.Values(name)) > 0 {
			continue
		}
		for _, value := range values {
			probe.Header.Add(name, value)
		}
	}
	client, err := s.services.providerClient(ctx, x.Identity.release, &p.Provider, p.Slot)
	if err != nil {
		return preparedWebSocket{}, ClassCredential, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider network credential is unavailable.")
	}
	return preparedWebSocket{url: probe.URL.String(), client: client, headers: probe.Header.Clone()}, "", nil
}

func (s *Sessions) DialPinnedWebSocket(ctx context.Context, x *Run, p *Pin, endpoint string, readLimit int64) (*websocket.Conn, *fault.Error) {
	prep, _, setupErr := s.prepareWebSocketDial(ctx, x, p, endpoint, nil)
	if setupErr != nil {
		return nil, setupErr
	}
	conn, _, err := websocket.Dial(ctx, prep.url, &websocket.DialOptions{HTTPClient: prep.client, HTTPHeader: prep.headers})
	if err != nil {
		return nil, fault.ServerError(http.StatusBadGateway, "realtime_control_unavailable", "The provider session cannot be controlled by this gateway.")
	}
	if readLimit > 0 {
		conn.SetReadLimit(readLimit)
	}
	return conn, nil
}

func (s *Sessions) DoPinnedAuxPost(ctx context.Context, x *Run, p *Pin, endpoint string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "olp/gateway")
	if err := s.services.applySlotCredential(ctx, x, req, p.Provider.Connector(), p.Slot, nil, &p.Provider, p.Model); err != nil {
		return 0, err
	}
	client, err := s.services.providerClient(ctx, x.Identity.release, &p.Provider, p.Slot)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, ErrorBodyLimit))
	return resp.StatusCode, nil
}

type SessionAttempt struct {
	server *Sessions
	x      *Run
	fact   events.AttemptFact
}

func (a *SessionAttempt) Fail(class string) {
	a.fact.Class = class
	a.fact.RecordEvidence(true)
	a.fact.Duration = a.server.Now().Sub(a.fact.StartedAt)
	a.x.Accounting.facts = append(a.x.Accounting.facts, a.fact)
}

func (a *SessionAttempt) Accept() {
	a.fact.Class = "success"
	a.fact.Committed = true
	if a.fact.Interaction != nil {
		a.fact.Interaction.UpstreamState = upstream.Accepted
	}
	a.fact.Duration = a.server.Now().Sub(a.fact.StartedAt)
	a.fact.RecordEvidence(true)
	a.x.Accounting.facts = append(a.x.Accounting.facts, a.fact)
}

type SessionCreateResult struct {
	Response *http.Response
	Attempt  *SessionAttempt
	Rejected bool
	Exposure bool
}

func (s *Sessions) BeginSessionCreate(ctx, createCtx context.Context, x *Run, p *Pin, mode, endpoint, contentType, accept string, body []byte) (SessionCreateResult, *fault.Error) {
	fact := s.settle.newFact(x, p.Attempt, p.Slot, len(x.Accounting.facts)+1, &p.Provider)
	fact.Mode = mode
	if p.Hold != nil {
		fact.Budgets = p.Hold.budgets
	}
	state := &attemptState{parent: createCtx, classifier: upstream.Classifier{Declared: p.Provider.Connector().Classification()}}
	reqCtx := httptrace.WithClientTrace(createCtx, state.trace())
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return SessionCreateResult{}, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider address could not be resolved.")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "olp/gateway")
	if err := s.services.applySlotCredential(reqCtx, x, req, p.Provider.Connector(), p.Slot, body, &p.Provider, p.Model); err != nil {
		s.recordSessionFailure(x, fact, ClassCredential)
		return SessionCreateResult{}, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider credential could not be applied.")
	}
	client, err := s.services.providerClient(ctx, x.Identity.release, &p.Provider, p.Slot)
	if err != nil {
		s.recordSessionFailure(x, fact, ClassCredential)
		return SessionCreateResult{}, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider network credential is unavailable.")
	}
	if e := s.MarkSessionDispatched(reqCtx, x); e != nil {
		s.recordSessionFailure(x, fact, ClassConnect)
		return SessionCreateResult{}, e
	}
	resp, err := client.Do(req)
	x.Accounting.dispatched = x.Accounting.dispatched || state.dispatched.Load() || resp != nil
	if x.Accounting.dispatched && p.Hold != nil {
		x.Accounting.holds.Spend(p.Hold.budgets, x.attemptBounds(p.Attempt))
	}
	if err != nil {
		return s.classifySessionSendError(x, fact, state)
	}
	fact.Status = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		class, failure := parseUpstreamRejection(resp, p.Provider.Connector(), x, state, s.Now)
		if failure.retryAfter > 0 {
			fact.RetryAfter = &failure.retryAfter
		}
		s.recordSessionFailure(x, fact, class)
		return SessionCreateResult{Rejected: state.evidence().Acceptance() == upstream.Terminal}, UpstreamError(failure)
	}
	state.status = resp.StatusCode
	return SessionCreateResult{Response: resp, Attempt: &SessionAttempt{server: s, x: x, fact: fact}}, nil
}

func (s *Sessions) recordSessionFailure(x *Run, fact events.AttemptFact, class string) {
	fact.Class = class
	fact.Duration = s.Now().Sub(fact.StartedAt)
	fact.RecordEvidence(false)
	x.Accounting.facts = append(x.Accounting.facts, fact)
}

func (s *Sessions) classifySessionSendError(x *Run, fact events.AttemptFact, state *attemptState) (SessionCreateResult, *fault.Error) {
	dispatched := state.dispatched.Load()
	rejected := state.classifier.Classify(state.evidence()).Acceptance == upstream.NotSent
	fact.Class = ClassConnect
	fact.RecordEvidence(dispatched)
	fact.Duration = s.Now().Sub(fact.StartedAt)
	x.Accounting.facts = append(x.Accounting.facts, fact)
	return SessionCreateResult{Rejected: rejected, Exposure: dispatched}, fault.ServerError(http.StatusBadGateway, "upstream_error", "The provider could not complete the request.")
}
