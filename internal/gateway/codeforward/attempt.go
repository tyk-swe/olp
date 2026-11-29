package codeforward

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/coder/websocket"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
	"github.com/tyk-swe/olp/internal/codemode/codecloak"
	"github.com/tyk-swe/olp/internal/codemode/codewire"
	"github.com/tyk-swe/olp/internal/codesessions"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/upstream"
)

const codeGenerationTimeout = codemode.GenerationTimeout

type attemptSpec struct {
	adapter            codemode.Adapter
	cloakProfile       codecloak.Profile
	identityOriginator string
	forwarder          *Forwarder
	permit             codesessions.Permit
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

type attemptEnd struct {
	lease           *admission.Lease
	providerLease   *admission.Lease
	dispatched      bool
	usage           codemode.Usage
	terminal        bool
	conflicting     bool
	finished        bool
	status          int
	responseHeaders http.Header
	pendingHealth   *codemode.HealthObservation
}

type codeAttempt struct {
	attemptSpec
	end      attemptEnd
	observer codewire.Observer
	paid     *paidCodeAttempt
}

func (f *Forwarder) prepareCode(req codeRequest, recovery *codesessions.Recovery) (*codeAttempt, error) {
	authority, operation, paidAttempt, err := f.resolveCodeIngress(req, recovery)
	if err != nil || paidAttempt != nil {
		return paidAttempt, err
	}
	providers := req.release.Snapshot().CodeModelProviders(req.route, req.inbound.path, operation.Model, req.transport)
	if len(providers) == 0 && len(req.route.PaidFallbackTargets) == 0 && (!req.route.ModelRewriting || len(req.release.Snapshot().CodeProviders(req.route, req.inbound.path, req.transport)) == 0) {
		return nil, codemode.Refuse(400, "code_operation_unsupported")
	}
	labels, err := codeRequestLabels(req, authority)
	if err != nil {
		return nil, err
	}
	lease, failure := f.admission.ReserveCodeRate(req.r.Context(), authority, req.observation.Estimate, codeGenerationTimeout+time.Minute, req.route.Slug)
	if failure != nil {
		return nil, codemode.Refuse(failure.Status, "code_rate_limited")
	}
	permit, fallbackAttempt, err := f.admitCodePermit(req, codePermitInput{
		operation: operation, authority: authority, labels: labels, providers: providers, lease: lease, recovery: recovery,
	})
	if err != nil || fallbackAttempt != nil {
		return fallbackAttempt, err
	}
	return f.finalizePreparedCode(req, permit, authority, labels, operation, lease, recovery)
}

func codeRequestLabels(req codeRequest, authority keyauthority.Authority) (map[string]string, error) {
	if !req.labelsParsed {
		labels, failure := ingress.ParseAttribution(req.r, authority)
		if failure != nil {
			return nil, codemode.Refuse(failure.Status, "code_"+failure.Code)
		}
		return labels, nil
	}
	if !authority.AllowsAttribution(req.labels) {
		return nil, codemode.Refuse(http.StatusBadRequest, "code_invalid_attribution")
	}
	return req.labels, nil
}

func (f *Forwarder) finalizePreparedCode(req codeRequest, permit codesessions.Permit, authority keyauthority.Authority, labels map[string]string, operation codemode.Operation, initialLease *admission.Lease, recovery *codesessions.Recovery) (*codeAttempt, error) {
	model := operation.Model
	if permit.Pin.TargetModel != "" {
		model = permit.Pin.TargetModel
	}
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
	reconciledLease, err := f.reconcileCodePermit(req.r, &permit, initialLease, authority, labels, req.observation, req.route.Slug)
	cleanup.end.lease = reconciledLease
	if err != nil {
		return nil, err
	}
	bound, providerLease, err := f.bindCodeTarget(req, permit, recovery, model)
	cleanup.end.providerLease = providerLease
	if err != nil {
		return nil, err
	}
	translated := bound.target.endpoint.Protocol != req.inbound.protocol
	spec := attemptSpec{
		adapter:            bound.target.adapter.Adapter,
		cloakProfile:       resolveCloakProfile(bound.target.adapter.Adapter, req.route, translated),
		identityOriginator: bound.target.adapter.CompatibilityOriginator(req.route),
		forwarder:          f,
		permit:             permit,
		config:             bound.target.config,
		auth:               bound.auth,
		endpoint:           bound.target.endpoint,
		model:              model,
		publicModel:        operation.PublicModel(),
		prewarm:            req.observation.Operation.Name == "prewarm",
		conversationID:     req.observation.Operation.Identity.Conversation,
		subagent:           req.observation.Operation.Identity.Parent != "",
		upstreamHost:       endpointHost(bound.target.config.Endpoint),
	}
	ready = true
	return &codeAttempt{
		attemptSpec: spec,
		end:         attemptEnd{lease: reconciledLease, providerLease: providerLease},
		observer:    codeObserver(bound.target.endpoint, req.observation.ChatChoices),
	}, nil
}

func (a *codeAttempt) dispatch(ctx context.Context) error {
	if err := a.forwarder.ledgerAdmitter().MarkDispatched(ctx, a.permit.Attempt.ID); err != nil {
		return codemode.Refuse(503, "code_dispatch_unavailable")
	}
	a.end.dispatched = true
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
	observation := a.observer.Unary(body)
	if a.end.status >= 400 && len(observation.RejectionBody) == 0 {
		a.observe(ctx, codemode.Observation{RejectionBody: codewire.RejectionBody(body)})
	}
	a.observe(ctx, observation)
	if a.end.status >= 400 {
		a.end.terminal = true
	}
}

func (a *codeAttempt) observeEncodedUnary(ctx context.Context, body []byte, encoding string) {
	decoded, err := codewire.Decode(body, encoding, codewire.MaxBody)
	if err == nil {
		a.observeUnary(ctx, decoded)
	}
}

func (a *codeAttempt) observe(ctx context.Context, o codemode.Observation) {
	if o.ResponseID != "" {
		refCtx, cancel := a.ledgerContext(ctx)
		err := a.forwarder.ledgerObserver().ObserveReference(refCtx, a.permit.Attempt.ID, o.ResponseID)
		cancel()
		a.warnLedger("code reference unavailable", err)
	}
	if a.end.status == http.StatusBadRequest && len(o.RejectionBody) > 0 && a.usesAnthropicBetas() && a.forwarder != nil && a.forwarder.cloak != nil {
		a.forwarder.cloak.BetaGuard.RecordRefusal(a.upstreamKey(), a.end.status, o.RejectionBody)
	}
	classification, classified := a.observeCooldownClass(ctx, o)
	switch {
	case classified && classification.Scope == codeadapter.ScopeModel:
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
		a.health(ctx, "healthy")
	}
	if !o.Terminal {
		return
	}
	if a.end.terminal && !reflect.DeepEqual(a.end.usage, o.Usage) {
		a.end.conflicting = true
	}
	a.end.terminal = true
	a.end.usage = o.Usage
	if a.end.conflicting {
		a.end.usage = codemode.Usage{}
	}
}

func (a *codeAttempt) finish(ctx context.Context) {
	if a.end.finished {
		return
	}
	a.end.finished = true
	a.flushPendingHealth(ctx)
	if !a.end.dispatched {
		a.outcome(ctx, codemode.Outcome{Origin: "gateway", Kind: "rejected"})
	} else if !a.end.terminal {
		outcome := codemode.Outcome{Origin: "gateway", Kind: "interrupted"}
		if errors.Is(ctx.Err(), context.Canceled) {
			outcome.Origin, outcome.Kind = "client", "canceled"
		}
		a.outcome(ctx, outcome)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var err error
	if a.end.dispatched {
		err = a.forwarder.ledgerAdmitter().Settle(ctx, a.permit.Attempt.ID, a.end.usage)
	} else {
		err = a.forwarder.ledgerAdmitter().Abort(ctx, a.permit.Attempt.ID)
		if err != nil {
			err = a.forwarder.ledgerAdmitter().Settle(ctx, a.permit.Attempt.ID, codemode.Usage{})
		}
	}
	if err != nil && a.forwarder != nil && a.forwarder.log != nil {
		a.forwarder.log.Warn("code accounting unavailable", "attempt_id", a.permit.Attempt.ID)
	}
	if a.paid != nil {
		a.finishPaid(ctx)
	}
	quota.SettleKey(ctx, a.end.lease, a.end.dispatched, a.end.usage.Total, a.forwarder.log)
	quota.SettleLease(ctx, a.end.providerLease, a.end.dispatched, settledCodeUsage(a.end.usage), a.forwarder.log)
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
	if a.permit.Attempt.ID == "" {
		return
	}
	if outcome.ObservedAt.IsZero() {
		outcome.ObservedAt = a.forwarder.clock().UTC()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := a.forwarder.ledgerObserver().ObserveOutcome(ctx, a.permit.Attempt.ID, outcome); err != nil && a.forwarder.log != nil {
		a.forwarder.log.Warn("code outcome unavailable", "attempt_id", a.permit.Attempt.ID)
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
	if a.paid != nil || a.adapter != codemode.AdapterOpenCodeGo || a.permit.Attempt.ID == "" {
		return
	}
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code allowance charge unavailable", a.forwarder.ledgerObserver().ObserveAllowanceCharge(writeCtx, a.permit.Attempt.ID, charge))
}

func (a *codeAttempt) observeAllowance(ctx context.Context, allowance codemode.Allowance) {
	if a.paid != nil {
		return
	}
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code allowance unavailable", a.forwarder.ledgerObserver().ObserveAllowance(writeCtx, a.permit.Account.ID, allowance))
}

func (a *codeAttempt) health(ctx context.Context, status string) {
	a.observeHealth(ctx, codemode.HealthObservation{Status: status, ObservedAt: a.forwarder.clock().UTC()})
}

func (a *codeAttempt) observeHealth(ctx context.Context, observation codemode.HealthObservation) {
	if a.paid != nil {
		return
	}
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	a.warnLedger("code health unavailable", a.forwarder.ledgerObserver().ObserveHealth(writeCtx, a.permit.Account.ID, observation))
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
	if a.paid != nil || len(o.RejectionBody) == 0 || a.permit.Account.ID == "" {
		return codeadapter.Classification{}, false
	}
	adapter, ok := codeadapter.ForConnection(a.config.Kind, a.config.AuthMode, a.config.ProfileID)
	if !ok {
		return codeadapter.Classification{}, false
	}
	status := o.Status
	if status == 0 {
		status = a.end.status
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
	if classification.EvictEdgePool {
		a.evictEdgeHost()
	}
	if classification.DeactivateCredential {
		a.deactivateAccount(ctx, classification, now)
	}
	if classification.SuppressFallback {
		a.end.pendingHealth = nil
		return classification, true
	}
	classification = codeadapter.WithCycleReset(classification, a.permit.Account.CycleAnchor, now)
	writeCtx, cancel := a.ledgerContext(ctx)
	defer cancel()
	err := a.forwarder.ledgerObserver().ObserveCooldownClass(writeCtx, a.permit.Account.ID, a.model, classification, now)
	a.warnLedger("code cooldown classification unavailable", err)
	return classification, err == nil
}

func (a *codeAttempt) deactivateAccount(ctx context.Context, classification codeadapter.Classification, now time.Time) {
	if a.forwarder != nil && a.forwarder.runtime != nil && a.auth.CredentialID != "" {
		a.forwarder.runtime.CredentialRefused(a.auth.CredentialID, a.auth.GrantGeneration)
	}
	var retryAt *time.Time
	if !classification.RetryAt.IsZero() {
		t := classification.RetryAt
		retryAt = &t
	}
	a.end.pendingHealth = nil
	a.observeHealth(ctx, codemode.HealthObservation{Status: "unavailable", ObservedAt: now, RetryAt: retryAt})
}

func (a *codeAttempt) response(ctx context.Context, status int, headers http.Header) {
	a.end.status = status
	if headers != nil {
		a.end.responseHeaders = headers.Clone()
	}
	if a.paid != nil {
		a.paid.status = status
	}
	outcome := codemode.Outcome{Origin: "upstream", Kind: "headers", UpstreamStatus: &status}
	if status >= 400 {
		outcome.Kind = "rejected"
	}
	a.outcome(ctx, outcome)
	if status == http.StatusUnauthorized && a.forwarder != nil && a.forwarder.runtime != nil {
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
	if allowance := codewire.CodexAllowance(headers, a.forwarder.clock()); allowance != nil {
		a.observeAllowance(ctx, *allowance)
	}
}

func bindCodeWorkload(fresh *keyauthority.Authority, verified keyauthority.Authority) error {
	if fresh.WorkloadIssuerID == nil && verified.WorkloadIssuerID == nil {
		return nil
	}
	if fresh.WorkloadIssuerID == nil || verified.WorkloadIssuerID == nil || *fresh.WorkloadIssuerID != *verified.WorkloadIssuerID || fresh.WorkloadDigest != verified.WorkloadDigest || fresh.WorkloadMapping != verified.WorkloadMapping || fresh.WorkloadRevision != verified.WorkloadRevision {
		return codemode.Refuse(409, "code_workload_changed")
	}
	fresh.EndUserDigest = verified.EndUserDigest
	fresh.ExpiresAt = verified.ExpiresAt
	return nil
}
