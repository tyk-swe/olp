package kernel

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

type Sessions struct {
	Egress         *egress.Policy
	Now            func() time.Time
	Runtime        Runtime
	auth           *transport.Auth
	delegationAuth DelegationReauthenticator
	flow           *workflow.Engine
	health         *health.Coordinator
	taskAuth       consumer.TaskCapabilityAuthenticator
	settle         *Settlement
	plan           *Planner
	services       *Services
}

func (s *Sessions) SessionExposureHeld(ctx context.Context, keyID string) (bool, *fault.Error) {
	return s.flow.SessionExposureHeld(ctx, keyID)
}

func (s *Sessions) HoldSessionExposure(keyID string, until time.Time) {
	s.flow.HoldSessionExposure(keyID, until)
}

func (s *Sessions) ReservePinSessionDebit(ctx context.Context, x *Run, authority keyauthority.Authority, p *Pin, supply []quota.CappedOwner) *fault.Error {
	return s.reserveSessionDebit(ctx, x, authority, p.Attempt, supply)
}

func (s *Sessions) reserveSessionDebit(ctx context.Context, x *Run, authority keyauthority.Authority, attempt routing.Attempt, supply []quota.CappedOwner) *fault.Error {
	if e := x.workflowModelCost(attempt); e != nil {
		return e
	}
	if s.flow.Ledger == nil || s.flow.Ledger.Session == nil || x.CallerCostExempt() && x.model.workflow == nil {
		return nil
	}
	snapshot := x.Snapshot()
	if snapshot == nil || x.Plan.Leg.Route == nil {
		return fault.ServerError(http.StatusInternalServerError, "debit_ledger_unavailable", "The session cannot be reserved without a pinned release.")
	}
	bounds := x.attemptBounds(attempt)
	reservation := s.flow.ReserveDebit(ctx, workflow.DebitRequest{
		ReleaseID: snapshot.Generation().ID, RouteRevisionID: x.Plan.Leg.Route.RevisionID, Authority: authority,
		Attempt: attempt, Boundaries: x.AdmissionAuthority(authority).CostBoundaries(x.limitRoute()), Supply: supply,
		Bound: bounds.Cost, Charge: bounds.Charge, Workflow: x.model.workflow,
	})
	if reservation.Prepared && x.model.workflow != nil {
		x.model.workflow.Ordinal++
	}
	x.Accounting.sessionDebit = reservation.Debit
	return reservation.Err
}

func (s *Sessions) MarkSessionDispatched(ctx context.Context, x *Run) *fault.Error {
	return s.flow.MarkDispatched(ctx, x.Accounting.sessionDebit)
}

func (s *Sessions) AbandonSessionDebit(ctx context.Context, x *Run) {
	if x.Accounting.sessionDebit == nil || x.Accounting.sessionDebit.Dispatched() {
		return
	}
	s.flow.ReleaseUndispatched(ctx, x.Accounting.sessionDebit)
	for i := range x.Accounting.facts {
		x.Accounting.facts[i].Execution = nil
	}
	x.Accounting.sessionDebit = nil
}

func (s *Sessions) FinishSessionDebit(ctx context.Context, x *Run, failed bool) {
	if x.Accounting.sessionDebit == nil {
		return
	}
	if !x.Accounting.sessionDebit.Dispatched() {
		s.AbandonSessionDebit(ctx, x)
		return
	}
	if failed {
		s.flow.MarkUnknown(ctx, x.Accounting.sessionDebit)
	}
}
