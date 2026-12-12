package kernel

import (
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Retained) BatchAccount(x *Run, p *Pin) pinned.BatchAccount {
	now := s.Now()
	inputs := s.Runtime.RoutingInputs()
	fact := s.settle.buildFact(x, p.Attempt, p.Slot, 1, now, inputs, &p.Provider)
	if p.Hold != nil {
		fact.Budgets = append([]string(nil), p.Hold.budgets...)
	}
	accountingID := x.Identity.accountingID()
	return pinned.BatchAccount{
		Route: x.Plan.Leg.Route, Binding: &p.Binding, Inputs: inputs, Fact: fact,
		Envelope: events.Envelope{
			SpanContext: x.Identity.trace.SpanContext(),
			RequestID:   accountingID, AccountingID: accountingID, KeyID: x.Caller.keyID,
			EndUserDigest: x.Caller.endUserDigest, Origin: usage.OriginBatchSettlement, ParentRequestID: accountingID,
			BudgetGroupID: x.Caller.budgetGroupID, Attribution: x.Caller.attribution,
			EvaluatorGuardrailID: x.lineage.evaluatorGuardrailID, GuardrailDecisions: x.Accounting.guard.Evidence(),
			Route: x.Plan.Leg.Route.Slug, RouteRevisionID: x.Plan.Leg.Route.RevisionID,
			RuntimeGenerationID: x.Identity.release.Snapshot().Generation().ID, StartedAt: now, CompletedAt: now,
		},
	}
}
