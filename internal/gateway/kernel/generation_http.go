package kernel

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Server) pendingResponseUsage(x *Call, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	if !refs.BackgroundRequested(x.generation.parsed) {
		return false
	}
	return s.PendingGenerationUsage(x, fact, metadata)
}

func (s *Server) PendingGenerationUsage(x *Call, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	current := *fact
	if decisions, active := x.guard.DuringAttempt(); active {
		current.GuardrailDecisions = decisions
	}
	now := s.Now()
	pending, encoded, err := events.PendingHTTP(events.Envelope{
		SpanContext:  x.request.trace.SpanContext(),
		AccountingID: x.request.accountingID(), KeyID: x.keyID,
		BudgetGroupID: x.budgetGroupID, Attribution: x.attribution, EndUserDigest: x.endUserDigest,
		EvaluatorGuardrailID: x.evaluatorGuardrailID, GuardrailDecisions: x.guard.Evidence(), Route: x.named().Slug,
		Operation: x.family.Operation(), Surface: x.family.Surface(),
		RuntimeGenerationID: x.request.release.Snapshot().Generation().ID,
		StartedAt:           x.request.startedAt, CompletedAt: now,
		Duration: now.Sub(x.request.startedAt),
		Attempts: x.facts,
	}, current)
	if err != nil {
		return false
	}
	metadata["pending_usage"] = encoded
	x.generation.generationHTTP = pending
	return true
}

func AttachGenerationHTTP(x *Call, resource *resources.Resource) error {
	return x.generation.generationHTTP.Attach(resource)
}
