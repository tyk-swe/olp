package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type CompletionStore interface {
	CompleteGenerationHTTP(context.Context, string, usage.HTTPCompletion) error
}

type Recorder struct {
	sink     Sink
	business *telemetry.BusinessMetrics
	store    CompletionStore
	log      *slog.Logger
}

func NewRecorder(sink Sink, business *telemetry.BusinessMetrics, store CompletionStore, log *slog.Logger) *Recorder {
	return &Recorder{sink: sink, business: business, store: store, log: log}
}

type CacheObservation struct {
	Result       string
	LookupReason usage.CacheLookupReason
	StoredBytes  int
	BackendIssue bool
}

type Terminal struct {
	Snapshot   *routing.View
	Project    string
	Trace      *telemetry.RequestTrace
	QueueWait  time.Duration
	Dispatched bool
	Streaming  bool
	Cache      *CacheObservation
	Capture    *capture.Collector
	Input      oif.Document
	Response   []byte
	Deferred   *Deferred
}

func (r *Recorder) Record(ctx context.Context, source Envelope, t Terminal) {
	env := source
	if env.Origin.Keyless() {
		env.KeyID = ""
		env.EndUserDigest = ""
		env.AgentPrincipalID = ""
		env.MemberPrincipalID = ""
		env.DelegationPairDigest = ""
	}
	if t.Cache != nil {
		env.CacheResult = t.Cache.Result
		env.CacheLookupReason = t.Cache.LookupReason
	}
	t.traceTerminal(env)
	// A caller that hangs up once it has its response must not lose the capture,
	// which a policy may make mandatory. Redaction carries its own time budget.
	env.PayloadCaptured = t.captureTerminal(context.WithoutCancel(ctx), env)
	r.completeHTTP(t.Deferred, env)
	r.recordBusiness(env, &t)
	r.sink.Terminal(env)
}

func (t *Terminal) traceTerminal(env Envelope) {
	if t.Trace == nil {
		return
	}
	var firstByte, total time.Duration
	if env.FirstByte != nil {
		firstByte = *env.FirstByte
	}
	total = env.Duration
	t.Trace.RecordInferenceContext(env.Surface, env.Operation, env.Family, env.Route, env.KeyID, env.RuntimeGenerationID)
	if len(env.Attempts) != 0 {
		serving := &env.Attempts[len(env.Attempts)-1]
		var providerKind string
		snapshot := t.Snapshot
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
		t.Trace.RecordResponse(providerKind, serving.ResponseModel, telemetry.UsageFromWire(serving.Usage), serving.FinishReasons, firstChunk)
	}
	errorClass := env.ErrorClass
	if errorClass == "" && env.Outcome == "cancelled" {
		errorClass = "client_cancelled"
	}
	t.Trace.RecordTerminal(env.Status, errorClass, len(env.Attempts), firstByte, total)
}

func (t *Terminal) captureTerminal(ctx context.Context, env Envelope) bool {
	if t.Capture == nil {
		return false
	}
	var document map[string]json.RawMessage
	if t.Input.Valid() {
		document = t.Input.Fields()
	}
	t.Capture.CaptureDocument(document)
	streaming := t.Streaming
	if !streaming {
		t.Capture.CaptureResponse(wire.Format(env.Family), t.Response)
	}
	var traceID, spanID string
	if spanCtx := env.SpanContext; spanCtx.IsValid() {
		traceID, spanID = spanCtx.TraceID().String(), spanCtx.SpanID().String()
	}
	return t.Capture.Finish(ctx, capture.Identity{
		Route: env.Route, ProjectID: t.Project, KeyID: env.KeyID, EndUserDigest: env.EndUserDigest,
		TraceID: traceID, SpanID: spanID, Outcome: env.Outcome, Mode: capture.ModeOf(streaming),
	}, env.CompletedAt)
}

func (r *Recorder) recordBusiness(env Envelope, t *Terminal) {
	if r.business == nil {
		return
	}
	project := t.Project
	requestLabels := telemetry.BusinessLabels{Route: env.Route, Project: project, Key: env.KeyID, EndUser: env.EndUserDigest}
	caller := env.Origin == "" || env.Origin == usage.OriginCaller
	if caller {
		status, kind := requestMetricOutcome(env)
		r.business.Request(requestLabels, env.Operation, status, kind, env.Duration, env.SpanContext)
	}
	if t.Cache != nil {
		r.business.Cache(env.Route, t.Cache.Result, t.Cache.StoredBytes, t.Cache.BackendIssue)
	}
	for _, decision := range env.GuardrailDecisions {
		r.business.Guardrail(telemetry.BusinessLabels{Route: env.Route, Project: project, Key: env.KeyID}, string(decision.Phase), string(decision.Action), string(decision.Outcome), decision.LatencyMS)
	}
	snapshot := t.Snapshot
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
			r.business.Attempt(labels, fact.Class, fact.Status, fact.Duration, env.SpanContext)
			attemptsDuration += fact.Duration
			hasAttempt = true
		}
		if u := fact.Usage; u != nil && fact.UsageObserved {
			r.business.Tokens(labels, &u.InputTokens, &u.OutputTokens)
			r.business.TokenBreakdown(labels, u.CachedInputTokens, u.CacheWriteInputTokens, u.ReasoningTokens)
			if fact.Price != nil {
				if cost, ok := fact.Price.Cost(AttemptUsage(fact, env.Operation), fact.StartedAt, AttemptSuccessful(fact), fact.Discount); ok {
					// A committed attempt prices but owes nothing: record its
					// zero marginal cost rather than skipping the metric.
					if amount, err := strconv.ParseFloat(cost.String(), 64); err == nil {
						if fact.HasCommitment(snapshot) {
							amount = 0
						}
						r.business.Cost(labels, fact.Price.Currency, amount)
					}
				}
			}
		}
		if fact.FirstOutput != nil {
			elapsed := fact.StartedAt.Add(*fact.FirstOutput).Sub(env.StartedAt).Seconds()
			r.business.FirstToken(labels, elapsed, env.SpanContext)
			if u := fact.Usage; u != nil && fact.UsageObserved && u.OutputTokens > 0 {
				if seconds := fact.Duration.Seconds() - fact.FirstOutput.Seconds(); seconds > 0 {
					r.business.OutputRate(labels, u.OutputTokens, seconds)
				}
			}
		}
	}
	if caller && hasAttempt && t.Dispatched {
		r.business.Overhead(requestLabels, env.Duration-attemptsDuration-t.QueueWait)
	}
}

func requestMetricOutcome(env Envelope) (int, problem.ErrorKind) {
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

func (fact *AttemptFact) HasCommitment(snapshot *routing.View) bool {
	if fact.CommitmentPinned {
		return fact.Commitment != nil
	}
	if snapshot == nil {
		return false
	}
	p, ok := snapshot.LookupProvider(fact.ProviderID)
	return ok && p.CommittedAt(fact.StartedAt)
}
