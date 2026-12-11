package kernel

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Server) SessionExposureHeld(ctx context.Context, keyID string) (bool, *fault.Error) {
	return s.flow.SessionExposureHeld(ctx, keyID)
}

func (s *Server) HoldSessionExposure(keyID string, until time.Time) {
	s.flow.HoldSessionExposure(keyID, until)
}

func (s *Server) ReservePinSessionDebit(ctx context.Context, x *Call, authority keyauthority.Authority, p *Pin, supply []quota.CappedOwner) *fault.Error {
	return s.reserveSessionDebit(ctx, x, authority, p.attempt, supply)
}

func (s *Server) reserveSessionDebit(ctx context.Context, x *Call, authority keyauthority.Authority, attempt routing.Attempt, supply []quota.CappedOwner) *fault.Error {
	if e := x.workflowModelCost(attempt); e != nil {
		return e
	}
	if s.flow.Ledger == nil || s.flow.Ledger.Session == nil || x.callerCostExempt() && x.workflow == nil {
		return nil
	}
	snapshot := x.Snapshot()
	if snapshot == nil || x.Route == nil {
		return fault.ServerError(http.StatusInternalServerError, "debit_ledger_unavailable", "The session cannot be reserved without a pinned release.")
	}
	bound := x.attemptCostBound(attempt)
	reservation := s.flow.ReserveDebit(ctx, workflow.DebitRequest{
		ReleaseID: snapshot.Generation().ID, RouteRevisionID: x.Route.RevisionID, Authority: authority,
		Attempt: attempt, Boundaries: x.AdmissionAuthority(authority).CostBoundaries(x.limitRoute()), Supply: supply,
		Bound: bound, Charge: x.attemptChargeBound(attempt, bound), Workflow: x.workflow,
	})
	if reservation.Prepared && x.workflow != nil {
		x.workflow.Ordinal++
	}
	x.sessionDebit = reservation.Debit
	return reservation.Err
}

func (s *Server) MarkSessionDispatched(ctx context.Context, x *Call) *fault.Error {
	return s.flow.MarkDispatched(ctx, x.sessionDebit)
}

func (s *Server) AbandonSessionDebit(ctx context.Context, x *Call) {
	if x.sessionDebit == nil || x.sessionDebit.Dispatched() {
		return
	}
	s.flow.ReleaseUndispatched(ctx, x.sessionDebit)
	for i := range x.facts {
		x.facts[i].Execution = nil
	}
	x.sessionDebit = nil
}

func (s *Server) FinishSessionDebit(ctx context.Context, x *Call, failed bool) {
	if x.sessionDebit == nil {
		return
	}
	if !x.sessionDebit.Dispatched() {
		s.AbandonSessionDebit(ctx, x)
		return
	}
	if failed {
		s.flow.MarkUnknown(ctx, x.sessionDebit)
	}
}
