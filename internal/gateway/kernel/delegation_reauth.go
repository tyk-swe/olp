package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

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
