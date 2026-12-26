package kernel

import (
	"context"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"net/http"
	"time"
)

type Sessions struct {
	Egress         *egress.Policy
	Now            func() time.Time
	Runtime        Runtime
	delegationAuth DelegationReauthenticator
	taskAuth       consumer.TaskCapabilityAuthenticator
	plan           *Planner
	settle         *Settlement
	services       *Services
	health         *health.Coordinator
	flow           *workflow.Engine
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
	applicable := x.admissionLimits(authority)
	if x.model.workflow != nil {
		applicable = x.admissionLimitsForModel(authority, attempt.UpstreamModel)
	}
	debit, failure := s.flow.ReserveDebit(ctx, workflow.DebitRequest{
		ReleaseID: snapshot.Generation().ID, RouteRevisionID: x.Plan.Leg.Route.RevisionID, Authority: authority,
		Attempt: attempt, Boundaries: applicable.CostBoundaries(), Supply: supply,
		Bound: bounds.Cost, Charge: bounds.Charge, Workflow: x.model.workflow,
	})
	x.Accounting.sessionDebit = debit
	return failure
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

type DelegationReauthenticator interface {
	ReauthenticateDelegation(context.Context, string, string) (*keyauthority.Authority, error)
}

func (s *Sessions) sessionAuthorityValue(ctx context.Context, x *Run, token, keyID string) (*keyauthority.Authority, bool) {
	authority, err := s.reauthenticateSession(ctx, x, token)
	if err != nil || authority == nil || authority.ID != keyID || !authority.Allows("inference", x.Plan.Leg.Route.Slug, x.Plan.Leg.Route.ProjectID, s.Now()) || !authority.AllowsEndUser(x.Caller.endUserDigest) || (authority.WorkloadIssuerID != nil && authority.EndUserDigest != x.Caller.endUserDigest) || !authority.AllowsAttribution(x.Caller.attribution) || !authority.AllowsClientIP(x.Identity.clientIP) {
		return nil, false
	}
	return authority, true
}

func (s *Sessions) SessionStillAuthorized(ctx context.Context, x *Run, token, keyID string) bool {
	_, ok := s.sessionAuthorityValue(ctx, x, token, keyID)
	return ok
}

type sessionAuthStatus int

const (
	sessionAuthorized sessionAuthStatus = iota
	sessionAuthorityRevoked
	sessionCredentialIneligible
	sessionBudgetChanged
)

type sessionAuthCheck struct {
	Status      sessionAuthStatus
	Eligibility routing.Eligibility
	Err         *fault.Error
}

func (s *Sessions) checkSessionAuthority(ctx context.Context, x *Run, token, keyID string, p *Pin) sessionAuthCheck {
	authority, ok := s.sessionAuthorityValue(ctx, x, token, keyID)
	if !ok {
		return sessionAuthCheck{Status: sessionAuthorityRevoked}
	}
	if eligibility := s.services.PinEligibility(p); eligibility != routing.Eligible {
		return sessionAuthCheck{Status: sessionCredentialIneligible, Eligibility: eligibility}
	}
	current := authority.WithRequestContext(authority.Attribution, x.Caller.endUserDigest)
	if e := s.services.UnboundedPinLimits(x.AdmissionAuthority(current), p, x.Plan.Leg.Route); e != nil {
		return sessionAuthCheck{Status: sessionBudgetChanged, Err: e}
	}
	return sessionAuthCheck{Status: sessionAuthorized}
}

func (s *Sessions) SessionAuthority(ctx context.Context, x *Run, token, keyID string, p *Pin) *fault.Error {
	check := s.checkSessionAuthority(ctx, x, token, keyID, p)
	switch check.Status {
	case sessionAuthorized:
		return nil
	case sessionAuthorityRevoked:
		return fault.PermissionError("key_revoked", "The realtime session no longer has route authority.")
	case sessionCredentialIneligible:
		return fault.PermissionError("provider_credential_"+string(check.Eligibility), "The realtime provider credential is no longer eligible.")
	default:
		return check.Err
	}
}

func (s *Sessions) reauthenticateSession(ctx context.Context, x *Run, token string) (*keyauthority.Authority, error) {
	if x.Caller.authority.TaskCapability != nil {
		auth := s.taskAuth
		if auth == nil {
			return nil, release.ErrInvalidKey
		}
		return auth.AuthenticateTaskCapability(ctx, token)
	}
	if x.Caller.authority.DelegationAgentID == "" {
		return s.Runtime.Authenticate(token)
	}
	delegate := s.delegationAuth
	if delegate == nil {
		return nil, release.ErrInvalidKey
	}
	return delegate.ReauthenticateDelegation(ctx, token, x.Identity.delegationAssertion)
}
