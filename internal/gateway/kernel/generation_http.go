package kernel

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Server) pendingGeneration(x *Call, fact *events.AttemptFact) (*events.Deferred, json.RawMessage, error) {
	current := *fact
	if decisions, active := x.guard.DuringAttempt(); active {
		current.GuardrailDecisions = decisions
	}
	now := s.Now()
	return events.PendingHTTP(events.Envelope{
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
}

func (s *Server) PendingGenerationUsage(x *Call, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	pending, encoded, err := s.pendingGeneration(x, fact)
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
