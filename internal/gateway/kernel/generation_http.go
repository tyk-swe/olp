package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

func backgroundResponseRequested(parsed *wire.Request) bool {
	var background bool
	return json.Unmarshal(parsed.Field("background"), &background) == nil && background
}

func (s *Server) pendingResponseUsage(x *Call, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	if !backgroundResponseRequested(x.generation.parsed) {
		return false
	}
	return s.PendingGenerationUsage(x, fact, metadata)
}

func (s *Server) PendingGenerationUsage(x *Call, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	copyFact := *fact
	if decisions, active := x.guard.ledger.duringAttempt(); active {
		copyFact.GuardrailDecisions = decisions
	}
	copyFact.GenerationUsageDeferred = false
	copyFact.RecordEvidence(true)
	copyFact.Class = ""
	copyFact.Committed = false
	if fact.Interaction != nil {
		interaction := *fact.Interaction
		interaction.ClientState = usage.ClientUnobserved
		if interaction.UpstreamState == upstream.NotSent {
			interaction.UpstreamState = upstream.Accepted
		}
		copyFact.Interaction = &interaction
	}
	copyFact.UsageComplete, copyFact.BillingUncertain = false, true
	facts := append([]events.AttemptFact{}, x.facts...)
	if len(facts) > 0 && facts[len(facts)-1].Ordinal == fact.Ordinal {
		facts[len(facts)-1] = copyFact
	} else {
		facts = append(facts, copyFact)
	}
	now := s.Now()
	ev, err := events.UsageEvent(events.Envelope{
		SpanContext:  x.request.trace.SpanContext(),
		AccountingID: x.request.accountingID(), KeyID: x.keyID,
		BudgetGroupID: x.budgetGroupID, Attribution: x.attribution, EndUserDigest: x.endUserDigest,
		EvaluatorGuardrailID: x.evaluatorGuardrailID, GuardrailDecisions: x.guard.evidence(), Route: x.named().Slug,
		Operation: x.family.Operation(), Surface: x.family.Surface(),
		RuntimeGenerationID: x.request.release.Snapshot().Generation().ID,
		StartedAt:           x.request.startedAt, CompletedAt: now,
		Duration: now.Sub(x.request.startedAt),
		Attempts: facts,
	})
	if err != nil || ev == nil {
		return false
	}
	ev.HTTPOutcomePending = true
	encoded, err := usage.Encode(ev)
	if err != nil {
		return false
	}
	metadata["pending_usage"] = encoded
	x.generation.generationHTTP = &generationHTTPFinalizer{event: ev}
	return true
}

type generationHTTPFinalizer struct {
	event   *usage.Event
	localID string
}

func AttachGenerationHTTP(x *Call, resource *resources.Resource) error {
	if x.generation.generationHTTP == nil || resource == nil {
		return errors.New("deferred generation HTTP owner is unavailable")
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(resource.Metadata, &metadata); err != nil {
		return err
	}
	retained, err := usage.Decode(metadata["pending_usage"])
	if err != nil {
		return err
	}
	owner := x.generation.generationHTTP
	if retained.EventID != owner.event.EventID || retained.RequestID != owner.event.RequestID || retained.APIKeyID != owner.event.APIKeyID ||
		resource.APIKeyID != owner.event.APIKeyID || owner.event.ProviderID == nil || resource.ProviderID != *owner.event.ProviderID || len(retained.Attempts) != len(owner.event.Attempts) {
		return errors.New("deferred generation HTTP identity does not own the retained resource")
	}
	for index := range retained.Attempts {
		if retained.Attempts[index].ID != owner.event.Attempts[index].ID {
			return errors.New("deferred generation HTTP attempt identity does not own the retained resource")
		}
	}
	owner.localID = resource.ID
	return nil
}

func (s *Server) finalizeGenerationHTTP(x *Call, env events.Envelope) {
	owner := x.generation.generationHTTP
	if owner == nil || owner.localID == "" || s.deps.Resources == nil || len(env.Attempts) == 0 {
		return
	}
	last := &owner.event.Attempts[len(owner.event.Attempts)-1]
	fact := &env.Attempts[len(env.Attempts)-1]
	if fact.Ordinal != last.Ordinal || fact.ProviderID != last.ProviderID || fact.UpstreamModel != last.UpstreamModel || !fact.StartedAt.Equal(last.StartedAt) {
		s.Log.Warn("deferred generation HTTP outcome has a different final attempt", "request_id", env.RequestID)
		return
	}
	completion := usage.HTTPCompletion{
		EventID: owner.event.EventID, RequestID: owner.event.RequestID, APIKeyID: owner.event.APIKeyID,
		RequestStartedAt: owner.event.RequestStartedAt, CompletedAt: env.CompletedAt,
		StatusCode: events.OptionalStatus(env.Status), ErrorClass: ptr.NonZero(env.ErrorClass),
		LatencyMS: events.Milliseconds(env.Duration), FirstByteMS: events.OptionalMilliseconds(env.FirstByte),
		BudgetBoundary: env.BudgetBoundary, PayloadCaptured: env.PayloadCaptured,
		Attempt: usage.HTTPAttemptCompletion{ID: last.ID, Ordinal: last.Ordinal, ProviderID: last.ProviderID, UpstreamModel: last.UpstreamModel,
			StartedAt: last.StartedAt, CompletedAt: fact.StartedAt.Add(max(fact.Duration, 0)), StatusCode: events.OptionalStatus(fact.Status),
			Committed: fact.Committed, LatencyMS: events.Milliseconds(fact.Duration), FirstByteMS: events.OptionalMilliseconds(fact.FirstByte)},
	}
	if fact.Class != ClassSuccess {
		completion.Attempt.ErrorClass = ptr.NonZero(fact.Class)
	}
	if fact.Interaction != nil {
		completion.Attempt.ClientState = fact.Interaction.ClientState
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.completeGenerationHTTP(ctx, owner.localID, completion); err != nil {
		s.Log.Warn("deferred generation HTTP outcome not recorded", "request_id", env.RequestID, "error", err)
	}
}

func (s *Server) completeGenerationHTTP(ctx context.Context, localID string, completion usage.HTTPCompletion) error {
	if s.deps.Contracts.Encrypted() {
		return s.deps.Contracts.CompleteGenerationHTTP(ctx, localID, completion)
	}
	return s.deps.Retained.CompleteGenerationHTTP(ctx, localID, completion)
}

func (s *Server) ObserveStoredResponseUsage(ctx context.Context, localID, status string, observed *wire.Usage, complete bool) *fault.Error {
	evidence := usage.AttemptUsage{Evidence: usage.EvidenceUnobservedUncertain}
	if observed != nil {
		evidence = events.ObservedUsage(observed, complete, "generation")
	}
	result, err := s.deps.Retained.ObserveResponseUsage(ctx, localID, status, evidence, s.Now())
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "response_usage_unavailable", "The stored response usage could not be reconciled; retry the request.")
	}
	if err := s.deps.Admission.InstallSnapshots(ctx, result.CostSnapshots); err != nil {
		s.Log.Warn("response cost snapshot application failed; reconciliation will repair it", "error", err)
	}
	return nil
}
