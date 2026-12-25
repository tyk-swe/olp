package kernel

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
)

// Model rate leases belong to individual dispatches. A cost hold is keyed
// by model owner and request ID, so retries must grow the same hold and
// reconcile all attempts for that model once at request settlement.
type modelCostHolds struct {
	mu      sync.Mutex
	entries map[string]modelCostHold
}

type modelCostHold struct {
	lease  *admission.Lease
	bounds quota.Bounds
}

func (s *Executor) reserveModel(ctx context.Context, x *Run, route *routing.Route, attempt routing.Attempt, hold *dispatchHold, deadline time.Time) *fault.Error {
	x.mu.Lock()
	applicable := x.admissionLimitsForModel(x.Caller.authority, attempt.UpstreamModel)
	costed := x.model.workflow == nil && applicable.Policy(authority.Model).CostBudgeted()
	var bounds quota.Bounds
	if costed {
		bounds = x.attemptBoundsForRoute(attempt, route)
	}
	req := x.keyRequest(max(x.Input.estimate, hold.demand.Total), max(time.Until(deadline), time.Millisecond), quota.CostReservation{})
	id := x.Identity.accountingID()
	x.mu.Unlock()

	req.Exclude = authority.Budgets
	rate, failure := s.Admission.ReserveModel(ctx, applicable, req)
	if failure != nil {
		return failure
	}
	hold.modelLease, hold.modelLog = rate, s.Admission.Logger()
	if !costed {
		return nil
	}

	// Serialize only growth of this request's model holds. Retained page
	// workers must be able to record their evidence during quota I/O.
	costs := &x.Accounting.modelCosts
	costs.mu.Lock()
	defer costs.mu.Unlock()
	model := attempt.UpstreamModel
	current := costs.entries[model]
	next := current.bounds.Add(bounds)
	req.Cost = next.Reservation(id)
	req.Exclude = authority.Requests | authority.Concurrency | authority.Tokens
	if current.lease.HasCostReservation() {
		if failure := s.Admission.GrowCost(ctx, current.lease, req.Cost, req.TTL); failure != nil {
			if failure.Code == "budget_exhausted" {
				failure.Param = new("model_limits." + model)
			}
			return failure
		}
	} else {
		lease, failure := s.Admission.ReserveModel(ctx, applicable, req)
		if failure != nil {
			return failure
		}
		current.lease = lease
	}
	if current.lease.HasCostReservation() {
		if costs.entries == nil {
			costs.entries = make(map[string]modelCostHold)
		}
		current.bounds = next
		costs.entries[model] = current
	}
	return nil
}

func (h *modelCostHolds) settle(ctx context.Context, evidence quota.Evidence, log *slog.Logger) {
	h.mu.Lock()
	entries := h.entries
	h.entries = nil
	h.mu.Unlock()
	for model, held := range entries {
		selected := evidence
		selected.Attempts = make([]events.AttemptFact, 0, len(evidence.Attempts))
		for _, fact := range evidence.Attempts {
			if fact.UpstreamModel == model && !fact.AdmissionRefused {
				selected.Attempts = append(selected.Attempts, fact)
			}
		}
		held.lease.SetActualCost(selected.Cost("").String(), selected.Charge().String())
		quota.SettleLease(ctx, held.lease, len(selected.Attempts) > 0, nil, log)
	}
}
