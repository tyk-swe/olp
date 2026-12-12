package quota

import (
	"slices"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Evidence struct {
	Attempts  []events.AttemptFact
	Operation string
	Snapshot  *routing.View
	CacheHit  bool
}

func (e Evidence) Cost(owner string) rates.Cost {
	var total rates.Cost
	operation := e.Operation
	for index := range e.Attempts {
		fact := &e.Attempts[index]
		if fact.BudgetExempt || !fact.UsageObserved || fact.Price == nil || owner != "" && !slices.Contains(fact.Budgets, owner) {
			continue
		}
		if cost, ok := fact.Price.Cost(events.AttemptUsage(fact, operation), fact.StartedAt, events.AttemptSuccessful(fact), fact.Discount); ok {
			if !fact.HasCommitment(e.Snapshot) {
				total = total.Add(cost)
			}
		}
	}
	return total
}

func (e Evidence) ResponseCost() (rates.Cost, bool) {
	if e.CacheHit {
		return rates.Cost{}, true
	}
	var total rates.Cost
	billable := false
	operation := e.Operation
	for index := range e.Attempts {
		fact := &e.Attempts[index]
		if !fact.UsageObserved && !fact.BillingUncertain {
			continue
		}
		billable = true
		if fact.Price == nil || !fact.UsageObserved && fact.Class == events.ClassSuccess {
			return rates.Cost{}, false
		}
		if !fact.UsageObserved {
			continue
		}
		cost, ok := fact.Price.Cost(events.AttemptUsage(fact, operation), fact.StartedAt, events.AttemptSuccessful(fact), fact.Discount)
		if !ok {
			return rates.Cost{}, false
		}
		if !fact.HasCommitment(e.Snapshot) {
			total = total.Add(cost)
		}
	}
	return total, billable
}

func (e Evidence) Charge() rates.Cost {
	var total rates.Cost
	operation := e.Operation
	for index := range e.Attempts {
		fact := &e.Attempts[index]
		if fact.BudgetExempt || !fact.UsageObserved {
			continue
		}
		var cost rates.Cost
		var costPtr *rates.Cost
		if fact.Price != nil {
			if priced, ok := fact.Price.Cost(events.AttemptUsage(fact, operation), fact.StartedAt, events.AttemptSuccessful(fact), fact.Discount); ok {
				cost = priced
				if fact.HasCommitment(e.Snapshot) {
					cost = rates.Cost{}
				}
				costPtr = &cost
			}
		}
		rev := fact.CardRev
		if rev == nil {
			total = total.Add(cost)
			continue
		}
		provider, _ := e.Snapshot.LookupProvider(fact.ProviderID)
		if charge, ok := rev.Charge(events.AttemptUsage(fact, operation), fact.StartedAt, events.AttemptSuccessful(fact), costPtr,
			string(provider.Kind()), provider.VendorID(), fact.UpstreamModel, operation); ok {
			total = total.Add(charge)
		}
	}
	return total
}
