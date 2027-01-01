package code

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/coder/websocket"
	codemode "github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
)

const codeGenerationTimeout = codemode.GenerationTimeout

type attemptSpec struct {
	adapter            codemode.Adapter
	cloakProfile       cloak.Profile
	nativeClient       string
	isolatedSession    string
	identityOriginator string
	forwarder          *Forwarder
	permit             sessions.Permit
	config             routing.Configuration
	auth               codemode.Authorization
	endpoint           codeadapter.Endpoint
	model              string
	publicModel        string
	prewarm            bool
	conversationID     string
	subagent           bool
	upstreamHost       string
}

type attemptResult struct {
	dispatched  bool
	usage       codemode.Usage
	terminal    bool
	conflicting bool
	finished    bool
	status      int
}

type attemptEnd struct {
	attemptResult
	lease            *admission.Lease
	providerLease    *admission.Lease
	responseHeaders  http.Header
	pendingHealth    *codemode.HealthObservation
	cooldownObserved bool
	cooldownClass    codeadapter.Classification
	cooldownMatched  bool
}

type codeAttempt struct {
	attemptSpec
	end      attemptEnd
	observer wire.Observer
}

func (f *Forwarder) prepareCode(req codeRequest, recovery *sessions.Recovery) (*codeAttempt, *paidAttempt, error) {
	authority, operation, paid, err := f.resolveCodeIngress(req, recovery)
	if err != nil || paid != nil {
		return nil, paid, err
	}
	providers := req.release.Snapshot().CodeModelProviders(req.route, req.inbound.path, operation.Model, req.transport)
	if len(providers) == 0 && len(req.route.PaidFallbackTargets) == 0 && (!req.route.ModelRewriting || len(req.release.Snapshot().CodeProviders(req.route, req.inbound.path, req.transport)) == 0) {
		return nil, nil, codemode.Refuse(400, "code_operation_unsupported")
	}
	labels, failure := ingress.ParseAttribution(req.r, authority)
	if failure != nil {
		return nil, nil, codemode.Refuse(failure.Status, "code_"+failure.Code)
	}
	authority = authority.WithRequestContext(labels, authority.EndUserDigest)
	lease, failure := f.admission.ReserveCodeRate(req.r.Context(), authority, req.initialRateEstimate(), codeGenerationTimeout+time.Minute, req.route.Slug)
	if failure != nil {
		return nil, nil, codemode.Refuse(failure.Status, "code_rate_limited")
	}
	permit, fallbackAttempt, err := f.admitCodePermit(req, codePermitInput{
		operation: operation, authority: authority, labels: labels, providers: providers, lease: lease, recovery: recovery,
	})
	if err != nil || fallbackAttempt != nil {
		return nil, fallbackAttempt, err
	}
	attempt, err := f.finalizePreparedCode(req, permit, authority, labels, operation, lease, recovery)
	return attempt, nil, err
}

func (f *Forwarder) finalizePreparedCode(req codeRequest, permit sessions.Permit, authority keyauthority.Authority, labels map[string]string, operation codemode.Operation, initialLease *admission.Lease, recovery *sessions.Recovery) (*codeAttempt, error) {
	model := permit.Pin.TargetModel
	cleanup := &codeAttempt{
		attemptSpec: attemptSpec{forwarder: f, permit: permit, model: model, publicModel: operation.PublicModel()},
		end:         attemptEnd{lease: initialLease},
	}
	ready := false
	defer func() {
		if !ready {
			cleanup.finish(req.r.Context())
		}
	}()
	target, err := resolveCodeTarget(req.release.Snapshot(), req.route, permit.Account.ProviderID, model, req.inbound, req.transport)
	if err != nil {
		return nil, err
	}
	if !target.adapter.ServesModel(target.endpoint.Protocol, model) {
		return nil, codemode.Refuse(503, "code_configuration_unsupported")
	}
	reconciledLease, demand, err := f.reconcileCodePermit(req, &permit, initialLease, authority, labels, target, model)
	cleanup.end.lease = reconciledLease
	if err != nil {
		return nil, err
	}
	auth, providerLease, err := f.bindCodeTarget(req, permit, recovery, target, demand)
	cleanup.end.providerLease = providerLease
	if err != nil {
		return nil, err
	}

	spec := attemptSpec{
		adapter:            target.adapter.Adapter,
		cloakProfile:       resolveCloakProfile(target, req.route, req.inbound, model, req.observation.NativeClient),
		nativeClient:       req.observation.NativeClient,
		identityOriginator: target.adapter.CompatibilityOriginator(req.route),
		forwarder:          f,
		permit:             permit,
		config:             target.config,
		auth:               auth,
		endpoint:           target.endpoint,
		model:              model,
		publicModel:        operation.PublicModel(),
		prewarm:            req.observation.Operation.Name == "prewarm",
		conversationID:     req.observation.Operation.Identity.Conversation,
		subagent:           req.observation.Operation.Identity.Parent != "",
		upstreamHost:       endpointHost(target.config.Endpoint),
	}
	ready = true
	return &codeAttempt{
		attemptSpec: spec,
		end:         attemptEnd{lease: reconciledLease, providerLease: providerLease},
		observer:    codeObserver(target.endpoint, req.observation.ChatChoices),
	}, nil
}

func (a *codeAttempt) dispatch(ctx context.Context) error {
	return a.end.dispatch(ctx, a.forwarder.ledger, a.permit.Attempt.ID)
}

func (r *attemptResult) dispatch(ctx context.Context, ledger Ledger, id string) error {
	if err := ledger.MarkDispatched(ctx, id); err != nil {
		return codemode.Refuse(503, "code_dispatch_unavailable")
	}
	r.dispatched = true
	return nil
}

func (a *codeAttempt) ledgerContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
}

func (a *codeAttempt) warnLedger(msg string, err error) {
	if err == nil || a.forwarder == nil || a.forwarder.log == nil {
		return
	}
	a.forwarder.log.Warn(msg, "attempt_id", a.permit.Attempt.ID, "error", err.Error())
}

func (a *codeAttempt) observeUnary(ctx context.Context, body []byte) {
	a.end.observeUnary(ctx, a.observer, body, a.observe)
}

func (r *attemptResult) observeUnary(ctx context.Context, observer wire.Observer, body []byte, observe func(context.Context, codemode.Observation)) {
	observation := observer.Unary(body)
	if r.status >= 400 && len(observation.RejectionBody) == 0 {
		observation.RejectionBody = wire.RejectionBody(body)
	}
	observe(ctx, observation)
	if r.status >= 400 {
		r.terminal = true
	}
}

func (a *codeAttempt) observeEncodedUnary(ctx context.Context, body []byte, encoding string) {
	decoded, err := wire.Decode(body, encoding, wire.MaxBody)
	if err == nil {
		a.observeUnary(ctx, decoded)
	}
}

func (a *codeAttempt) observe(ctx context.Context, o codemode.Observation) {
	if o.ResponseID != "" {
		a.forwarder.recordCodeReference(ctx, a.permit.Attempt.ID, o.ResponseID)
	}
	if a.end.status == http.StatusBadRequest && len(o.RejectionBody) > 0 && a.usesAnthropicBetas() && a.forwarder != nil && a.forwarder.cloak != nil {
		a.forwarder.cloak.RecordBetaRefusal(a.upstreamKey(), a.end.status, o.RejectionBody)
	}
	classification, classified := a.observeCooldownClass(ctx, o)
	switch {
	case classified && classification.Scope == codeadapter.ScopeModel:
		a.end.pendingHealth = nil
	case classified && classification.Scope == codeadapter.ScopeCredential && len(o.RejectionBody) == 0:
		a.end.pendingHealth = nil
	case len(o.RejectionBody) > 0:
		a.flushPendingHealth(ctx)
	}
	if o.Status != 0 && !classified {
		a.response(ctx, o.Status, http.Header{"Retry-After": o.RetryAfter})
		a.flushPendingHealth(ctx)
	}
	if o.Allowance != nil {
		a.observeAllowance(ctx, *o.Allowance)
	}
	if o.AllowanceCharge != nil {
		a.observeAllowanceCharge(ctx, o.AllowanceCharge)
	}
	if o.Outcome != nil {
		a.outcome(ctx, *o.Outcome)
	}
	if o.Successful && !a.prewarm {
		a.forwarder.recordCodexSuccess(a)
		a.health(ctx, "healthy")
	}
	a.end.recordTerminal(o)
}

func (r *attemptResult) recordTerminal(o codemode.Observation) {
	if !o.Terminal {
		return
	}
	if r.terminal && !reflect.DeepEqual(r.usage, o.Usage) {
		r.conflicting = true
	}
	r.terminal = true
	r.usage = o.Usage
	if r.conflicting {
		r.usage = codemode.Usage{}
	}
}

func (a *codeAttempt) finish(ctx context.Context) {
	if a.end.finished {
		return
	}
	a.end.finished = true
	a.flushPendingHealth(ctx)
	id := a.permit.Attempt.ID
	a.forwarder.recordCodeEnd(ctx, id, a.end.attemptResult)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	a.forwarder.settleCodeAttempt(ctx, id, a.end.attemptResult)
	quota.SettleKey(ctx, a.end.lease, a.end.dispatched, a.end.usage.Total, a.forwarder.log)
	quota.SettleLease(ctx, a.end.providerLease, a.end.dispatched, settledCodeUsage(a.end.usage), a.forwarder.log)
}

func (f *Forwarder) recordCodeEnd(ctx context.Context, id string, result attemptResult) {
	if !result.dispatched {
		f.recordCodeOutcome(ctx, id, codemode.Outcome{Origin: "gateway", Kind: "rejected"})
	} else if !result.terminal {
		outcome := codemode.Outcome{Origin: "gateway", Kind: "interrupted"}
		if errors.Is(ctx.Err(), context.Canceled) {
			outcome.Origin, outcome.Kind = "client", "canceled"
		}
		f.recordCodeOutcome(ctx, id, outcome)
	}
}

func (f *Forwarder) settleCodeAttempt(ctx context.Context, id string, result attemptResult) {
	if result.dispatched {
		if err := f.ledger.Settle(ctx, id, result.usage); err != nil && f.log != nil {
			f.log.Warn("code accounting unavailable", "attempt_id", id)
		}
		return
	}
	if err := f.ledger.Abort(ctx, id); err == nil {
		return
	}
	if err := f.ledger.Settle(ctx, id, codemode.Usage{}); err != nil && f.log != nil {
		f.log.Warn("code accounting unavailable", "attempt_id", id)
	}
}

func codeProviderDemand(request codemode.Request) quota.TokenDemand {
	return quota.GenerationDemand(request.Estimate-request.OutputCap, request.OutputCap, request.ChatChoices)
}

func settledCodeUsage(usage codemode.Usage) *admission.TokenUsage {
	if usage.Total == nil {
		return nil
	}
	if usage.Input == nil || usage.Output == nil {
		return &admission.TokenUsage{Total: *usage.Total}
	}
	cached := int64(0)
	if usage.Cached != nil && *usage.Cached <= *usage.Input {
		cached = *usage.Cached
	}
	return &admission.TokenUsage{Input: *usage.Input - cached, Output: *usage.Output, Total: *usage.Total, Credit: true}
}

func (a *codeAttempt) outcome(ctx context.Context, outcome codemode.Outcome) {
	a.forwarder.recordCodeOutcome(ctx, a.permit.Attempt.ID, outcome)
}

func (f *Forwarder) recordCodeReference(ctx context.Context, id, responseID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := f.ledger.ObserveReference(ctx, id, responseID); err != nil && f.log != nil {
		f.log.Warn("code reference unavailable", "attempt_id", id, "error", err.Error())
	}
}

func (f *Forwarder) recordCodeOutcome(ctx context.Context, id string, outcome codemode.Outcome) {
	if id == "" {
		return
	}
	if outcome.ObservedAt.IsZero() {
		outcome.ObservedAt = f.clock().UTC()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := f.ledger.ObserveOutcome(ctx, id, outcome); err != nil && f.log != nil {
		f.log.Warn("code outcome unavailable", "attempt_id", id)
	}
}

func (a *codeAttempt) transportFailed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	a.outcome(ctx, codemode.Outcome{Origin: "gateway", Kind: "transport_error"})
	if codeUnavailableClose(err) {
		a.health(ctx, "unavailable")
	}
}

func codeUnavailableClose(err error) bool {
	code := websocket.CloseStatus(err)
	return code >= websocket.StatusInternalError && code <= websocket.StatusBadGateway
}

func (a *codeAttempt) observeAllowanceCharge(ctx context.Context, charge json.RawMessage) {
	if a.adapter != codemode.AdapterOpenCodeGo || a.permit.Attempt.ID == "" {
		return
	}
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code allowance charge unavailable", a.forwarder.ledger.ObserveAllowanceCharge(writeCtx, a.permit.Attempt.ID, charge))
}

func (a *codeAttempt) observeAllowance(ctx context.Context, allowance codemode.Allowance) {
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code allowance unavailable", a.forwarder.ledger.ObserveAllowance(writeCtx, a.permit.Account.ID, allowance))
}

func (a *codeAttempt) health(ctx context.Context, status string) {
	a.observeHealth(ctx, codemode.HealthObservation{Status: status, ObservedAt: a.forwarder.clock().UTC()})
}

func (a *codeAttempt) observeHealth(ctx context.Context, observation codemode.HealthObservation) {
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code health unavailable", a.forwarder.ledger.ObserveHealth(writeCtx, a.permit.Account.ID, observation))
}

func (a *codeAttempt) flushPendingHealth(ctx context.Context) {
	if a.end.pendingHealth == nil {
		return
	}
	pending := *a.end.pendingHealth
	a.end.pendingHealth = nil
	a.observeHealth(ctx, pending)
}

func (a *codeAttempt) evictEdgeHost() {
	if a.forwarder == nil || a.forwarder.pool == nil {
		return
	}
	host := a.upstreamHost
	if host == "" {
		host = endpointHost(a.config.Endpoint)
	}
	if host != "" {
		a.forwarder.pool.EvictHost(a.scopeKey(), host)
	}
}

func (a *codeAttempt) observeCooldownClass(ctx context.Context, o codemode.Observation) (codeadapter.Classification, bool) {
	if a.end.cooldownObserved {
		return a.end.cooldownClass, a.end.cooldownMatched
	}
	if a.permit.Account.ID == "" {
		return codeadapter.Classification{}, false
	}
	status := o.Status
	if status == 0 {
		status = a.end.status
	}
	if len(o.RejectionBody) == 0 && !(status == http.StatusTooManyRequests && a.endpoint.Observation == codeadapter.ObserveCodex) {
		return codeadapter.Classification{}, false
	}
	adapter, ok := codeadapter.ForConnection(a.config.Kind, a.config.AuthMode, a.config.ProfileID)
	if !ok {
		return codeadapter.Classification{}, false
	}
	headers := http.Header{"Retry-After": o.RetryAfter}
	if len(o.RetryAfter) == 0 && a.end.responseHeaders != nil {
		headers = a.end.responseHeaders
	}
	now := a.forwarder.clock().UTC()
	classification, ok := adapter.Classify(a.endpoint, status, o.RejectionBody, headers, now)
	if !ok {
		return codeadapter.Classification{}, false
	}
	classification = a.forwarder.escalateCodexCooldown(a, classification, now)
	if classification.EvictEdgePool {
		a.evictEdgeHost()
	}
	if classification.DeactivateCredential {
		a.deactivateAccount(ctx, classification, now)
	}
	if classification.SuppressFallback {
		a.end.pendingHealth = nil
		a.end.cooldownObserved = true
		a.end.cooldownClass = classification
		a.end.cooldownMatched = true
		return classification, true
	}
	classification = codeadapter.WithCycleReset(classification, a.permit.Account.CycleAnchor, now)
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	err := a.forwarder.ledger.ObserveCooldownClass(writeCtx, a.permit.Account.ID, a.model, classification, now)
	a.warnLedger("code cooldown classification unavailable", err)
	matched := err == nil
	a.end.cooldownObserved = true
	a.end.cooldownClass = classification
	a.end.cooldownMatched = matched
	return classification, matched
}

func (a *codeAttempt) deactivateAccount(ctx context.Context, classification codeadapter.Classification, now time.Time) {
	if a.forwarder != nil && a.forwarder.runtime != nil && a.auth.CredentialID != "" {
		a.forwarder.runtime.CredentialRefused(a.auth.CredentialID, a.auth.GrantGeneration)
	}
	a.end.pendingHealth = nil
	reason := classification.Envelope
	if reason == "" {
		reason = "account_deactivated"
	}
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code account deactivation unavailable", a.forwarder.ledger.DeactivateAccount(writeCtx, a.permit.Account.ID, reason, now))
}

func (a *codeAttempt) response(ctx context.Context, status int, headers http.Header) {
	a.end.status = status
	if headers != nil {
		a.end.responseHeaders = headers.Clone()
	}
	a.outcome(ctx, codeResponseOutcome(status))
	if status == http.StatusUnauthorized && a.auth.CredentialID != "" && a.forwarder != nil && a.forwarder.runtime != nil {
		a.forwarder.runtime.CredentialRefused(a.auth.CredentialID, a.auth.GrantGeneration)
	}
	if status == 429 || status == 401 || status == 403 || status >= 500 {
		health := "unavailable"
		if status == 429 {
			health = "quota_limited"
		}
		now := a.forwarder.clock().UTC()
		var retryAt *time.Time
		if values := headers.Values("Retry-After"); len(values) == 1 {
			if delay, valid := upstream.ParseRetryAfter(values[0], now); valid {
				at := now.Add(delay)
				retryAt = &at
			}
		}
		a.flushPendingHealth(ctx)
		a.end.pendingHealth = &codemode.HealthObservation{Status: health, ObservedAt: now, RetryAt: retryAt}
	}
	if a.endpoint.Observation != codeadapter.ObserveCodex {
		return
	}
	if allowance := wire.CodexAllowance(headers, a.forwarder.clock()); allowance != nil {
		a.observeAllowance(ctx, *allowance)
	}
}

func codeResponseOutcome(status int) codemode.Outcome {
	if status >= 400 {
		return codemode.Outcome{Origin: "upstream", Kind: "rejected", UpstreamStatus: &status}
	}
	return codemode.Outcome{Origin: "upstream", Kind: "headers", UpstreamStatus: &status}
}
