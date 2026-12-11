package kernel

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

// Finish emits the terminal envelope exactly once.
func (s *Server) Finish(x *Call, out *Outcome, status int) {
	s.finishContext(context.Background(), x, out, status)
}

func (s *Server) finishContext(ctx context.Context, x *Call, out *Outcome, status int) {
	x.once.Do(func() {
		completedAt := s.Now()
		if out != nil {
			s.deps.Cache.Store(x.cache, x.OperationName(), x.facts, out.Completion, out.Err, status)
		}
		x.finalizePinned()
		env := x.envelope(out, status, completedAt)
		x.traceTerminal(env)
		env.PayloadCaptured = x.captureTerminal(ctx, out, env, completedAt)
		s.finalizeGenerationHTTP(x, env)
		s.recordBusiness(env, x)
		s.deps.Sink.Terminal(env)
	})
}

func (x *Call) envelope(out *Outcome, status int, completedAt time.Time) events.Envelope {
	env := events.Envelope{
		SpanContext:          x.request.trace.SpanContext(),
		RequestID:            x.request.id,
		AccountingID:         x.request.accountingID(),
		ClientIP:             x.request.clientIP,
		Actor:                x.actor,
		KeyID:                x.keyID,
		AgentPrincipalID:     x.authority.DelegationAgentID,
		MemberPrincipalID:    x.authority.DelegationMemberID,
		DelegationPairDigest: x.authority.DelegationPairDigest,
		EndUserDigest:        x.endUserDigest,
		BudgetGroupID:        x.budgetGroupID,
		Attribution:          x.attribution,
		EvaluatorGuardrailID: x.evaluatorGuardrailID, GuardrailDecisions: x.guard.evidence(),
		UserID:      x.userID,
		Family:      string(x.family),
		Mode:        x.mode,
		Operation:   x.OperationName(),
		Surface:     x.surfaceName(),
		Outcome:     "failure",
		Status:      status,
		StartedAt:   x.request.startedAt,
		CompletedAt: completedAt,
		Duration:    completedAt.Sub(x.request.startedAt),
		FirstByte:   x.firstByte,
		Attempts:    x.facts,
	}
	x.scopeEnvelope(&env)
	x.resolveEnvelope(&env, out)
	return env
}

func (x *Call) scopeEnvelope(env *events.Envelope) {
	if x.request.release != nil {
		env.ReleaseSequence = x.request.release.Sequence
		if x.request.release.Snapshot() != nil {
			env.RuntimeGenerationID = x.request.release.Snapshot().Generation().ID
		}
	}
	if x.Route != nil {
		env.Route = x.named().Slug
		env.RouteRevisionID = x.named().RevisionID
	}
	if x.origin != "" {
		env.Origin, env.ParentRequestID = x.origin, x.parent
		if x.origin.Keyless() {
			env.KeyID = ""
			env.EndUserDigest = ""
			env.AgentPrincipalID = ""
			env.MemberPrincipalID = ""
			env.DelegationPairDigest = ""
		}
	}
	if x.cache != nil {
		cached := x.cache.Observe()
		env.CacheResult = cached.Result
		env.CacheLookupReason = cached.LookupReason
	}
}

func (x *Call) resolveEnvelope(env *events.Envelope, out *Outcome) {
	env.Usage = x.usage()
	switch {
	case out != nil && out.Err != nil:
		env.ErrorClass = out.Err.Code
		env.BudgetBoundary = quota.BudgetBoundary(out.Err)
	case out == nil && x.Failure != nil:
		env.ErrorClass = x.Failure.Code
		env.BudgetBoundary = quota.BudgetBoundary(x.Failure)
	}
	if out != nil {
		env.Committed = out.Committed
		switch {
		case out.Cancelled:
			env.Outcome = "cancelled"
			env.Status = 0
		case out.Err == nil:
			env.Outcome = "success"
		}
	}
}

func (x *Call) traceTerminal(env events.Envelope) {
	if x.request.trace == nil {
		return
	}
	var firstByte, total time.Duration
	if x.firstByte != nil {
		firstByte = *x.firstByte
	}
	total = env.Duration
	x.request.trace.RecordInferenceContext(env.Surface, env.Operation, env.Family, env.Route, env.KeyID, env.RuntimeGenerationID)
	if len(x.facts) != 0 {
		serving := &x.facts[len(x.facts)-1]
		var providerKind string
		var snapshot *routing.View
		if x.historicalSnapshot != nil {
			snapshot = x.historicalSnapshot
		} else if x.request.release != nil {
			snapshot = x.request.release.Snapshot()
		}
		if snapshot != nil {
			if provider, ok := snapshot.LookupProvider(serving.ProviderID); ok {
				providerKind = string(provider.Kind())
			}
		}
		var firstChunk *time.Duration
		if serving.FirstChunk != nil {
			elapsed := serving.StartedAt.Add(*serving.FirstChunk).Sub(env.StartedAt)
			firstChunk = &elapsed
		}
		x.request.trace.RecordResponse(providerKind, serving.ResponseModel, telemetry.UsageFromWire(serving.Usage), serving.FinishReasons, firstChunk)
	}
	errorClass := env.ErrorClass
	if errorClass == "" && env.Outcome == "cancelled" {
		errorClass = "client_cancelled"
	}
	x.request.trace.RecordTerminal(env.Status, errorClass, len(x.facts), firstByte, total)
}

func (x *Call) captureTerminal(ctx context.Context, out *Outcome, env events.Envelope, completedAt time.Time) bool {
	if x.capture == nil {
		return false
	}
	x.capture.CaptureDocument(x.captureInputDocument())
	streaming := x.generation.parsed != nil && x.generation.parsed.Stream
	if !streaming {
		x.capture.CaptureResponse(x.family, completionBody(out))
	}
	var traceID, spanID string
	if spanCtx := x.request.trace.SpanContext(); spanCtx.IsValid() {
		traceID, spanID = spanCtx.TraceID().String(), spanCtx.SpanID().String()
	}
	return x.capture.Finish(ctx, capture.Identity{
		Route: env.Route, ProjectID: x.captureProject(), KeyID: env.KeyID, EndUserDigest: env.EndUserDigest,
		TraceID: traceID, SpanID: spanID, Outcome: env.Outcome, Mode: capture.ModeOf(streaming),
	}, completedAt)
}

func (x *Call) captureInputDocument() map[string]json.RawMessage {
	var body []byte
	if len(x.facts) != 0 {
		fact := &x.facts[len(x.facts)-1]
		if document := x.preparation().factEvidence(fact).document; document.Valid() {
			body = document.Bytes()
		}
	}
	if len(body) == 0 && x.generation.parsed != nil {
		if document := x.generation.parsed.OIF().Document(); document.Valid() {
			body = document.Bytes()
		}
	}
	if len(body) == 0 {
		return nil
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(body, &document) != nil {
		return nil
	}
	return document
}

func (x *Call) captureProject() string {
	if x.authority.ProjectID != nil {
		return *x.authority.ProjectID
	}
	if x.Route != nil && x.Route.ProjectID != nil {
		return *x.Route.ProjectID
	}
	return ""
}

func (s *Server) recordBusiness(env events.Envelope, x *Call) {
	if s.deps.Business == nil {
		return
	}
	project := x.captureProject()
	requestLabels := telemetry.BusinessLabels{Route: env.Route, Project: project, Key: env.KeyID, EndUser: env.EndUserDigest}
	caller := env.Origin == "" || env.Origin == usage.OriginCaller
	if caller {
		status, kind := requestMetricOutcome(env)
		s.deps.Business.Request(requestLabels, env.Operation, status, kind, env.Duration, x.request.trace.SpanContext())
	}
	if x.cache != nil {
		cached := x.cache.Observe()
		s.deps.Business.Cache(env.Route, cached.Result, cached.StoredBytes, cached.BackendIssue)
	}
	for _, decision := range env.GuardrailDecisions {
		s.deps.Business.Guardrail(telemetry.BusinessLabels{Route: env.Route, Project: project, Key: env.KeyID}, string(decision.Phase), string(decision.Action), string(decision.Outcome), decision.LatencyMS)
	}
	snapshot := x.Snapshot()
	var attemptsDuration time.Duration
	hasAttempt := false
	for index := range env.Attempts {
		fact := &env.Attempts[index]
		route := env.Route
		if fact.Leg != nil && fact.Leg.Route != "" {
			route = fact.Leg.Route
		}
		labels := telemetry.BusinessLabels{Route: route, Project: project, Key: env.KeyID, EndUser: env.EndUserDigest}
		if snapshot != nil {
			if provider, ok := snapshot.LookupProvider(fact.ProviderID); ok {
				labels.ProviderKind = string(provider.Kind())
			}
		}
		if fact.Cache == nil && !fact.AdmissionRefused {
			s.deps.Business.Attempt(labels, fact.Class, fact.Status, fact.Duration, x.request.trace.SpanContext())
			attemptsDuration += fact.Duration
			hasAttempt = true
		}
		if u := fact.Usage; u != nil && fact.UsageObserved {
			s.deps.Business.Tokens(labels, &u.InputTokens, &u.OutputTokens)
			s.deps.Business.TokenBreakdown(labels, u.CachedInputTokens, u.CacheWriteInputTokens, u.ReasoningTokens)
			if fact.Price != nil {
				if cost, ok := fact.Price.Cost(events.AttemptUsage(fact, env.Operation), fact.StartedAt, events.AttemptSuccessful(fact), fact.Discount); ok {
					// A committed attempt prices but owes nothing: record its
					// zero marginal cost rather than skipping the metric.
					if amount, err := strconv.ParseFloat(cost.String(), 64); err == nil {
						if x.factCommitted(fact) {
							amount = 0
						}
						s.deps.Business.Cost(labels, fact.Price.Currency, amount)
					}
				}
			}
		}
		if fact.FirstOutput != nil {
			elapsed := fact.StartedAt.Add(*fact.FirstOutput).Sub(env.StartedAt).Seconds()
			s.deps.Business.FirstToken(labels, elapsed, x.request.trace.SpanContext())
			if u := fact.Usage; u != nil && fact.UsageObserved && u.OutputTokens > 0 {
				if seconds := fact.Duration.Seconds() - fact.FirstOutput.Seconds(); seconds > 0 {
					s.deps.Business.OutputRate(labels, u.OutputTokens, seconds)
				}
			}
		}
	}
	if caller && hasAttempt && x.dispatched {
		s.deps.Business.Overhead(requestLabels, env.Duration-attemptsDuration-x.request.permit.QueueWait())
	}
}

func requestMetricOutcome(env events.Envelope) (int, problem.ErrorKind) {
	if env.Outcome == "cancelled" || env.Status == 0 && problem.Kind(env.ErrorClass) == problem.Cancelled {
		return 499, problem.Cancelled
	}
	status := env.Status
	if status == http.StatusSwitchingProtocols {
		status = http.StatusOK
	}
	if status < 200 || status >= 600 {
		status = http.StatusInternalServerError
	}
	if env.ErrorClass != "" || status >= 400 {
		return status, problem.Kind(env.ErrorClass)
	}
	return status, ""
}

func credentialHealthKey(slot *routing.Slot, generation int64) string {
	if slot.CredentialID != nil {
		key := "credential:" + *slot.CredentialID
		if generation != 0 {
			key += ":" + strconv.FormatInt(generation, 10)
		}
		return key
	}
	return "credential:ambient"
}

func completionBody(out *Outcome) []byte {
	if out == nil || out.Completion == nil || len(out.Completion.Body) == 0 {
		return nil
	}
	return out.Completion.Body
}

// inBandStatus is the status an in-band stream failure presents to the
// client, as if the upstream had answered with it.
func inBandStatus(class string) int {
	switch class {
	case classContextWindow, ClassUpstreamClient, classContentFilter:
		return http.StatusBadRequest
	case ClassCredential:
		return http.StatusUnauthorized
	case classRateLimit:
		return http.StatusTooManyRequests
	case ClassTimeout:
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}
