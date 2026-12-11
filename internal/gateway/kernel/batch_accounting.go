package kernel

import (
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func (s *Server) SettlementEvent(x *Call, p *Pin, surface, lineOperation string, now time.Time) (*usage.Event, events.AttemptFact, error) {
	if x == nil || x.request.release == nil || x.Route == nil || p == nil {
		return nil, events.AttemptFact{}, errors.New("batch accounting identity is incomplete")
	}
	if s.deps.Runtime == nil {
		return nil, events.AttemptFact{}, errors.New("batch pricing inputs are unavailable")
	}
	inputs := s.deps.Runtime.RoutingInputs()
	if inputs == nil || now.Sub(inputs.RefreshedAt()) > signals.PerformanceMaxAge {
		return nil, events.AttemptFact{}, errors.New("batch pricing inputs are unavailable or stale")
	}
	fact := s.buildFact(x, p.attempt, p.Slot, 1, now, inputs, &p.Provider)
	fact.Status = http.StatusOK
	fact.Class = ClassSuccess
	fact.Committed = true
	fact.UsageObserved = false
	fact.UsageComplete = false
	fact.BillingUncertain = true
	if fact.Interaction != nil {
		fact.Interaction.UpstreamState = upstream.Accepted
		fact.Interaction.ClientState = usage.ClientUnobserved
	}
	if p.Hold != nil {
		fact.Budgets = append([]string(nil), p.Hold.budgets...)
	}
	fact.Price = inputs.Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, lineOperation, now)
	fact.Discount = inputs.Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, now)
	fact.PricingPinned = true
	fact.CardPinned = true
	accountingID := x.request.accountingID()
	event, err := events.UsageEvent(events.Envelope{
		SpanContext: x.request.trace.SpanContext(),
		RequestID:   accountingID, AccountingID: accountingID, KeyID: x.keyID,
		EndUserDigest: x.endUserDigest, Origin: usage.OriginBatchSettlement, ParentRequestID: accountingID,
		BudgetGroupID: x.budgetGroupID, Attribution: x.attribution,
		EvaluatorGuardrailID: x.evaluatorGuardrailID, GuardrailDecisions: x.guard.Evidence(),
		Route: x.Route.Slug, RouteRevisionID: x.Route.RevisionID,
		Operation: lineOperation, Surface: surface, RuntimeGenerationID: x.request.release.Snapshot().Generation().ID,
		StartedAt: now, CompletedAt: now, Attempts: []events.AttemptFact{fact},
	})
	if err != nil {
		return nil, events.AttemptFact{}, err
	}
	if event == nil {
		return nil, events.AttemptFact{}, errors.New("batch usage event is unavailable")
	}
	return event, fact, nil
}
