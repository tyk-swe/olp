package workflow

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const debitCleanupTimeout = 10 * time.Second

type Debit struct {
	id              string
	claim           string
	runID           string
	stepID          string
	targetID        string
	routeRevisionID string
	dispatched      bool
	leaseStarted    chan struct{}
}

func (d *Debit) Reference() *usage.ExecutionReference {
	if d == nil {
		return nil
	}
	return &usage.ExecutionReference{DispatchID: d.id, RunID: d.runID, StepID: d.stepID, TargetID: d.targetID, RouteRevisionID: d.routeRevisionID}
}

func validSessionID(id string) string {
	if !ids.Valid(id) {
		return ""
	}
	return id
}

func newDebitID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

func (d *Debit) Dispatched() bool { return d != nil && d.dispatched }

type DebitRequest struct {
	ReleaseID       string
	RouteRevisionID string
	Authority       keyauthority.Authority
	Attempt         routing.Attempt
	Boundaries      keyauthority.CostBoundaries
	Supply          []quota.CappedOwner
	Bound, Charge   rates.Cost
	Workflow        *State
}

type Reservation struct {
	Debit    *Debit
	Prepared bool
	Err      *fault.Error
}

func (e *Engine) ReserveDebit(ctx context.Context, req DebitRequest) Reservation {
	releaseID := validSessionID(req.ReleaseID)
	routeRevisionID := validSessionID(req.RouteRevisionID)
	if releaseID == "" {
		return Reservation{Err: fault.ServerError(http.StatusInternalServerError, "debit_ledger_unavailable", "The session cannot be reserved without a pinned release.")}
	}
	if !req.Boundaries.Resolved {
		return Reservation{Err: quota.LimitsUnavailable()}
	}
	attempt, authority := req.Attempt, req.Authority
	currency := ""
	if attempt.Price != nil {
		currency = attempt.Price.Currency
	}
	if currency == "" {
		resolved, err := e.Ledger.Currency(ctx)
		if err != nil || resolved == "" {
			return Reservation{Err: quota.LimitsUnavailable()}
		}
		currency = resolved
	}
	dispatchID, err := newDebitID()
	if err != nil {
		return Reservation{Err: quota.LimitsUnavailable()}
	}
	claimID, err := newDebitID()
	if err != nil {
		return Reservation{Err: quota.LimitsUnavailable()}
	}
	projectID := ""
	if authority.ProjectID != nil {
		projectID = *authority.ProjectID
	}
	debit := &Debit{id: dispatchID, claim: claimID, targetID: validSessionID(attempt.TargetID), routeRevisionID: routeRevisionID, leaseStarted: make(chan struct{})}
	intent := debits.Intent{
		ID: dispatchID, APIKeyID: authority.ID, ProjectID: projectID, Kind: debits.KindAPI, ClaimID: claimID,
		Currency: currency, CostBound: req.Bound.String(), ChargeBound: req.Charge.String(),
		PreparedUntil: e.Now().Add(90 * time.Second),
		Affinity: debits.Affinity{
			ReleaseID: releaseID, RevisionID: cmp.Or(routeRevisionID, releaseID), RouteRevisionID: routeRevisionID,
			ProviderID: validSessionID(attempt.ProviderID), ProviderRevisionID: validSessionID(attempt.ProviderRevisionID),
			TargetID: debit.targetID,
		},
	}
	if req.Workflow != nil {
		stepID, err := newDebitID()
		if err != nil {
			return Reservation{Err: quota.LimitsUnavailable()}
		}
		debit.runID, debit.stepID = req.Workflow.RunID, stepID
		intent.Kind, intent.RunID, intent.StepID = debits.KindModel, debit.runID, debit.stepID
	}
	owners, admissions := req.Boundaries.Owners(), req.Boundaries.Admissions()
	for _, owner := range req.Supply {
		if owner.Limits == nil {
			continue
		}
		cap := quota.CapRequest(owner, time.Hour).Cost
		owners = append(owners, cap.Owner)
		admissions = append(admissions, limits.Boundary{Owner: cap.Owner, Budget: cap})
	}
	var state debits.State
	if req.Workflow != nil {
		state, err = e.Runs.Prepare(ctx, authority, intent, req.Workflow.Ordinal, owners)
	} else {
		state, err = e.Ledger.Prepare(ctx, intent, owners)
	}
	if err != nil || state != debits.Prepared {
		return Reservation{Err: quota.LimitsUnavailable()}
	}
	if err := e.Ledger.Admit(ctx, dispatchID, claimID, admissions); err != nil {
		e.ReleaseUndispatched(ctx, debit)
		if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
			if e.Admission != nil {
				e.Admission.RecordRejection(exceeded.Dimension)
			}
			return Reservation{Prepared: true, Err: quota.RateLimitedBasis(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate, exceeded.Basis)}
		}
		return Reservation{Prepared: true, Err: quota.LimitsUnavailable()}
	}
	return Reservation{Prepared: true, Debit: debit}
}

func (e *Engine) MarkDispatched(ctx context.Context, debit *Debit) *fault.Error {
	if debit == nil || debit.dispatched {
		return nil
	}
	err := func() error {
		if debit.stepID == "" {
			return e.Ledger.MarkDispatched(ctx, debit.id, debit.claim)
		}
		return e.Ledger.MarkWorkflowModelDispatched(ctx, debit.id, debit.claim)
	}()
	if err != nil {
		return fault.ServerError(http.StatusInternalServerError, "debit_ledger_unavailable", "The durable debit could not be dispatched, so the provider session was not created.")
	}
	debit.dispatched = true
	if debit.stepID != "" {
		close(debit.leaseStarted)
	}
	return nil
}

func (e *Engine) ReleaseUndispatched(ctx context.Context, debit *Debit) {
	if debit == nil || debit.dispatched {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), debitCleanupTimeout)
	if err := e.Ledger.ReleaseUndispatched(releaseCtx, debit.id, debit.claim); err != nil && e.Log != nil {
		e.Log.Warn("session debit release failed", "error", err.Error())
	}
	cancel()
}

func (e *Engine) MarkUnknown(ctx context.Context, debit *Debit) {
	if !debit.Dispatched() {
		return
	}
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), debitCleanupTimeout)
	if err := e.Ledger.MarkUnknown(markCtx, debit.id, debit.claim); err != nil && e.Log != nil {
		e.Log.Warn("session debit exposure could not be marked unknown", "error", err.Error())
	}
	cancel()
}
