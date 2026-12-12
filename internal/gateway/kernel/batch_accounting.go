package kernel

import (
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Retained) BatchAccount(x *Call, p *Pin) pinned.BatchAccount {
	now := s.Now()
	inputs := s.Runtime.RoutingInputs()
	fact := s.settle.buildFact(x, p.Attempt, p.Slot, 1, now, inputs, &p.Provider)
	if p.Hold != nil {
		fact.Budgets = append([]string(nil), p.Hold.budgets...)
	}
	accountingID := x.request.accountingID()
	return pinned.BatchAccount{
		Route: x.Route, Binding: &p.Binding, Inputs: inputs, Fact: fact,
		Envelope: events.Envelope{
			SpanContext: x.request.trace.SpanContext(),
			RequestID:   accountingID, AccountingID: accountingID, KeyID: x.keyID,
			EndUserDigest: x.endUserDigest, Origin: usage.OriginBatchSettlement, ParentRequestID: accountingID,
			BudgetGroupID: x.budgetGroupID, Attribution: x.attribution,
			EvaluatorGuardrailID: x.evaluatorGuardrailID, GuardrailDecisions: x.guard.Evidence(),
			Route: x.Route.Slug, RouteRevisionID: x.Route.RevisionID,
			RuntimeGenerationID: x.request.release.Snapshot().Generation().ID, StartedAt: now, CompletedAt: now,
		},
	}
}
