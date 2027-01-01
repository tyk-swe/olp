package code

import (
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

func (f *Forwarder) resolveCodeIngress(req codeRequest, recovery *sessions.Recovery) (keyauthority.Authority, code.Operation, *paidAttempt, error) {
	authority, failure := f.gate.Authenticate(req.r, "inference")
	if failure != nil {
		return keyauthority.Authority{}, code.Operation{}, nil, code.Refuse(failure.Status, "code_authentication_refused")
	}
	if !authority.Allows("inference", req.route.Slug, &req.route.ProjectID, f.clock()) {
		return keyauthority.Authority{}, code.Operation{}, nil, code.Refuse(403, "code_permission_denied")
	}
	resolved, err := req.route.ResolveModel(req.observation.Operation)
	if err != nil {
		return keyauthority.Authority{}, code.Operation{}, nil, err
	}
	operation := resolved
	if recovery == nil && len(req.route.PaidTargets) > 0 && resolved.PublicModel() != resolved.Model {
		operation, err = f.ledger.ResolvePaidModel(req.r.Context(), sessions.Admission{Route: req.route, APIKeyID: authority.ID, Operation: resolved, EndUserDigest: authority.EndUserDigest, PreviousResponse: req.observation.PreviousResponse}, authority)
		if err != nil {
			return keyauthority.Authority{}, code.Operation{}, nil, err
		}
	}
	if _, paid := req.route.PaidTargets[operation.Model]; paid && recovery == nil {
		attempt, err := f.preparePaidCode(req, operation, authority, nil, false)
		return authority, operation, attempt, err
	}
	if recovery == nil && len(req.route.PaidFallbackTargets) > 0 {
		selected, err := f.ledger.ResolvePaidFallback(req.r.Context(), sessions.Admission{Route: req.route, APIKeyID: authority.ID, Operation: operation, PreviousResponse: req.observation.PreviousResponse}, authority)
		if err != nil {
			return keyauthority.Authority{}, code.Operation{}, nil, err
		}
		if selected != nil {
			attempt, err := f.preparePaidCode(req, *selected, authority, nil, true)
			return authority, operation, attempt, err
		}
	}
	return authority, operation, nil, nil
}

type codePermitInput struct {
	operation code.Operation
	authority keyauthority.Authority
	labels    map[string]string
	providers []string
	lease     *admission.Lease
	recovery  *sessions.Recovery
}

func (f *Forwarder) admitCodePermit(req codeRequest, in codePermitInput) (sessions.Permit, *paidAttempt, error) {
	permit, err := f.ledger.Admit(req.r.Context(), sessions.Admission{
		Attribution: in.labels, Route: req.route, APIKeyID: in.authority.ID, EndUserDigest: in.authority.EndUserDigest,
		InitialRecovery: req.observation.Recoverable, Recovery: in.recovery, Operation: in.operation, Providers: in.providers, ModelSource: req.release.Snapshot(), ModelPath: req.inbound.path, ModelTransport: req.transport, PreviousResponse: req.observation.PreviousResponse,
	})
	if err == nil {
		return permit, nil, nil
	}
	quota.SettleKey(req.r.Context(), in.lease, false, nil, f.log)
	if refusal, ok := errors.AsType[*code.Refusal](err); ok && refusal.Code == "code_account_unavailable" && (in.recovery == nil || in.recovery.AccountID == "") && req.transport == adapter.HTTP && req.observation.Recoverable && len(req.route.PaidFallbackTargets) > 0 {
		selected, selectionErr := f.ledger.ResolvePaidFallback(req.r.Context(), sessions.Admission{Route: req.route, APIKeyID: in.authority.ID, Operation: in.operation, InitialRecovery: req.observation.Recoverable, Recovery: in.recovery, PreviousResponse: req.observation.PreviousResponse}, in.authority)
		if selectionErr != nil {
			return sessions.Permit{}, nil, selectionErr
		}
		if selected != nil {
			attempt, paidErr := f.preparePaidCode(req, *selected, in.authority, in.recovery, true)
			return sessions.Permit{}, attempt, paidErr
		}
	}
	return sessions.Permit{}, nil, err
}

func (f *Forwarder) reconcileCodePermit(req codeRequest, permit *sessions.Permit, lease *admission.Lease, authority keyauthority.Authority, labels map[string]string, target codeTarget, model string) (*admission.Lease, quota.TokenDemand, error) {
	current, err := requestpolicy.BindWorkload(permit.Authority, authority)
	if err != nil {
		return lease, quota.TokenDemand{}, err
	}
	permit.Authority = current
	if !permit.Authority.AllowsAttribution(labels) {
		return lease, quota.TokenDemand{}, code.Refuse(409, "code_attribution_changed")
	}
	if permit.Pin.AccountID != permit.Account.ID || permit.Pin.Principal != permit.Account.Principal || permit.Authority.ID != authority.ID {
		return lease, quota.TokenDemand{}, code.Refuse(503, "code_binding_invalid")
	}
	changed := !reflect.DeepEqual(authority.Policy, permit.Authority.Policy) || !reflect.DeepEqual(authority.ProjectEndUserPolicy, permit.Authority.ProjectEndUserPolicy) || !authority.ProjectEndUsers.EqualForDigest(permit.Authority.ProjectEndUsers, authority.EndUserDigest) || !reflect.DeepEqual(authority.BudgetGroup.ID, permit.Authority.BudgetGroup.ID) || !reflect.DeepEqual(authority.BudgetGroup.Limits, permit.Authority.BudgetGroup.Limits)
	rateAuthority, err := f.codeRateAuthority(req.r, authority, permit.Authority, changed)
	if err != nil {
		return lease, quota.TokenDemand{}, err
	}
	keyTokenLimited := rateAuthority.LimitsFor(req.route.Slug).TokenBudgeted()
	demand, keyEstimate, err := target.rateDemand(req, model, keyTokenLimited)
	if err != nil {
		return lease, quota.TokenDemand{}, err
	}
	if !changed && (!keyTokenLimited || keyEstimate == req.initialRateEstimate()) {
		return lease, demand, nil
	}
	quota.SettleKey(req.r.Context(), lease, false, nil, f.log)
	updated, failure := f.admission.ReserveCodeRate(req.r.Context(), rateAuthority, keyEstimate, codeGenerationTimeout+time.Minute, req.route.Slug)
	if failure != nil {
		return nil, quota.TokenDemand{}, code.Refuse(failure.Status, "code_rate_limited")
	}
	return updated, demand, nil
}

func (f *Forwarder) codeRateAuthority(r *http.Request, verified, fresh keyauthority.Authority, changed bool) (keyauthority.Authority, error) {
	if !changed {
		return verified, nil
	}
	if failure := f.gate.CheckKeyAddress(r, fresh); failure != nil {
		return keyauthority.Authority{}, code.Refuse(failure.Status, "code_ip_not_allowed")
	}
	identified, failure := f.gate.IdentifyEndUser(r, fresh)
	if failure != nil {
		return keyauthority.Authority{}, code.Refuse(failure.Status, "code_end_user_invalid")
	}
	if identified.EndUserDigest != verified.EndUserDigest {
		return keyauthority.Authority{}, code.Refuse(409, "code_end_user_changed")
	}
	// The ledger's authority document carries no labels or label limits.
	identified.Attribution, identified.ProjectAttributionBudgets = verified.Attribution, verified.ProjectAttributionBudgets
	return identified, nil
}

func (f *Forwarder) bindCodeTarget(req codeRequest, permit sessions.Permit, recovery *sessions.Recovery, target codeTarget, demand quota.TokenDemand) (code.Authorization, *admission.Lease, error) {
	providerLease, gateFailure := f.admission.ReserveCodeProvider(req.r.Context(), permit.Account.ProviderID, target.config, demand, codeGenerationTimeout+time.Minute)
	if gateFailure != nil {
		return code.Authorization{}, nil, code.Refuse(gateFailure.Status, "code_provider_rate_limited")
	}
	if adapter.IsRunner(target.adapter.Adapter) {
		if recovery != nil && recovery.AccountID != "" {
			return code.Authorization{}, providerLease, code.Refuse(409, "code_recovery_unsafe")
		}
		return code.Authorization{}, providerLease, f.authorizeRunner(req, permit, target)
	}
	auth, failure := f.authorizer.AuthorizeCode(req.r.Context(), target.config, permit.Account, target.dispatchDescriptor())
	if failure != nil {
		return code.Authorization{}, providerLease, code.Refuse(503, "code_account_unavailable")
	}
	if err := target.adapter.ValidateAuthorization(target.endpoint, auth, permit.Pin.Principal); err != nil {
		return code.Authorization{}, providerLease, err
	}
	if recovery != nil && recovery.AccountID != "" && (auth.CredentialID != recovery.CredentialID || auth.GrantGeneration <= recovery.GrantGeneration) {
		return code.Authorization{}, providerLease, code.Refuse(409, "code_recovery_unsafe")
	}
	return auth, providerLease, nil
}
