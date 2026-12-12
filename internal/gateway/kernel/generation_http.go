package kernel

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Settlement) pendingGeneration(x *Run, fact *events.AttemptFact) (*events.Deferred, json.RawMessage, error) {
	current := *fact
	if decisions, active := x.Accounting.guard.DuringAttempt(); active {
		current.GuardrailDecisions = decisions
	}
	now := s.Now()
	return events.PendingHTTP(events.Envelope{
		SpanContext:  x.Identity.trace.SpanContext(),
		AccountingID: x.Identity.accountingID(), KeyID: x.Caller.keyID,
		BudgetGroupID: x.Caller.budgetGroupID, Attribution: x.Caller.attribution, EndUserDigest: x.Caller.endUserDigest,
		EvaluatorGuardrailID: x.lineage.evaluatorGuardrailID, GuardrailDecisions: x.Accounting.guard.Evidence(), Route: x.Plan.named().Slug,
		Operation: x.Identity.family.Operation(), Surface: x.Identity.family.Surface(),
		RuntimeGenerationID: x.Identity.release.Snapshot().Generation().ID,
		StartedAt:           x.Identity.startedAt, CompletedAt: now,
		Duration: now.Sub(x.Identity.startedAt),
		Attempts: x.Accounting.facts,
	}, current)
}

func (s *Settlement) PendingGenerationUsage(x *Run, fact *events.AttemptFact, metadata map[string]json.RawMessage) bool {
	pending, encoded, err := s.pendingGeneration(x, fact)
	if err != nil {
		return false
	}
	metadata["pending_usage"] = encoded
	x.Accounting.deferred = pending
	return true
}

func AttachGenerationHTTP(x *Run, resource *resources.Resource) error {
	return x.Accounting.deferred.Attach(resource)
}
