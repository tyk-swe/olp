package kernel

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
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
	current := *fact
	if decisions, active := x.guard.ledger.duringAttempt(); active {
		current.GuardrailDecisions = decisions
	}
	now := s.Now()
	pending, encoded, err := events.PendingHTTP(events.Envelope{
		SpanContext:  x.request.trace.SpanContext(),
		AccountingID: x.request.accountingID(), KeyID: x.keyID,
		BudgetGroupID: x.budgetGroupID, Attribution: x.attribution, EndUserDigest: x.endUserDigest,
		EvaluatorGuardrailID: x.evaluatorGuardrailID, GuardrailDecisions: x.guard.evidence(), Route: x.named().Slug,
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
