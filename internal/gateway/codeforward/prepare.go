package codeforward

import (
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
	"github.com/tyk-swe/olp/internal/codesessions"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

type boundCodeTarget struct {
	target codeTarget
	auth   codemode.Authorization
}

func (f *Forwarder) resolveCodeIngress(req codeRequest, recovery *codesessions.Recovery) (keyauthority.Authority, codemode.Operation, *codeAttempt, error) {
	authority, failure := f.gate.Authenticate(req.r, "inference")
	if failure != nil {
		return keyauthority.Authority{}, codemode.Operation{}, nil, codemode.Refuse(failure.Status, "code_authentication_refused")
	}
	if !authority.Allows("inference", req.route.Slug, &req.route.ProjectID, f.clock()) {
		return keyauthority.Authority{}, codemode.Operation{}, nil, codemode.Refuse(403, "code_permission_denied")
	}
	resolved, err := req.route.ResolveModel(req.observation.Operation)
	if err != nil {
		return keyauthority.Authority{}, codemode.Operation{}, nil, err
	}
	operation := resolved
	if recovery == nil && len(req.route.PaidTargets) > 0 && resolved.PublicModel() != resolved.Model {
		operation, err = f.ledgerPaid().ResolvePaidModel(req.r.Context(), codesessions.Admission{Route: req.route, APIKeyID: authority.ID, Operation: resolved, EndUserDigest: authority.EndUserDigest, PreviousResponse: req.observation.PreviousResponse}, authority)
		if err != nil {
			return keyauthority.Authority{}, codemode.Operation{}, nil, err
		}
	}
	if _, paid := req.route.PaidTargets[operation.Model]; paid && recovery == nil {
		attempt, err := f.preparePaidCode(req, operation, authority, nil, false)
		return authority, operation, attempt, err
	}
	if recovery == nil && len(req.route.PaidFallbackTargets) > 0 {
		selected, err := f.ledgerPaid().ResolvePaidFallback(req.r.Context(), codesessions.Admission{Route: req.route, APIKeyID: authority.ID, Operation: operation, PreviousResponse: req.observation.PreviousResponse}, authority)
		if err != nil {
			return keyauthority.Authority{}, codemode.Operation{}, nil, err
		}
		if selected != nil {
			attempt, err := f.preparePaidCode(req, *selected, authority, nil, true)
			return authority, operation, attempt, err
		}
	}
	return authority, operation, nil, nil
}

type codePermitInput struct {
	operation codemode.Operation
	authority keyauthority.Authority
	labels    map[string]string
	providers []string
	lease     *admission.Lease
	recovery  *codesessions.Recovery
}

func (f *Forwarder) admitCodePermit(req codeRequest, in codePermitInput) (codesessions.Permit, *codeAttempt, error) {
	permit, err := f.ledgerAdmitter().Admit(req.r.Context(), codesessions.Admission{
		Attribution: in.labels, Route: req.route, APIKeyID: in.authority.ID, EndUserDigest: in.authority.EndUserDigest,
		InitialRecovery: req.observation.Recoverable, Recovery: in.recovery, Operation: in.operation, Providers: in.providers, ModelSource: req.release.Snapshot(), ModelPath: req.inbound.path, ModelTransport: req.transport, PreviousResponse: req.observation.PreviousResponse,
	})
	if err == nil {
		return permit, nil, nil
	}
	quota.SettleKey(req.r.Context(), in.lease, false, nil, f.log)
	if refusal, ok := errors.AsType[*codemode.Refusal](err); ok && refusal.Code == "code_account_unavailable" && (in.recovery == nil || in.recovery.AccountID == "") && req.transport == codeadapter.HTTP && req.observation.Recoverable && len(req.route.PaidFallbackTargets) > 0 {
		selected, selectionErr := f.ledgerPaid().ResolvePaidFallback(req.r.Context(), codesessions.Admission{Route: req.route, APIKeyID: in.authority.ID, Operation: in.operation, InitialRecovery: req.observation.Recoverable, Recovery: in.recovery, PreviousResponse: req.observation.PreviousResponse}, in.authority)
		if selectionErr != nil {
			return codesessions.Permit{}, nil, selectionErr
		}
		if selected != nil {
			attempt, paidErr := f.preparePaidCode(req, *selected, in.authority, in.recovery, true)
			return codesessions.Permit{}, attempt, paidErr
		}
	}
	return codesessions.Permit{}, nil, err
}

func (f *Forwarder) reconcileCodePermit(r *http.Request, permit *codesessions.Permit, lease *admission.Lease, authority keyauthority.Authority, labels map[string]string, observation codemode.Request, slug string) (*admission.Lease, error) {
	if err := bindCodeWorkload(&permit.Authority, authority); err != nil {
		return lease, err
	}
	if !permit.Authority.AllowsAttribution(labels) {
		return lease, codemode.Refuse(409, "code_attribution_changed")
	}
	activeLease := lease
	if !reflect.DeepEqual(authority.Policy, permit.Authority.Policy) || !reflect.DeepEqual(authority.ProjectEndUserPolicy, permit.Authority.ProjectEndUserPolicy) || !reflect.DeepEqual(authority.BudgetGroupID, permit.Authority.BudgetGroupID) || !reflect.DeepEqual(authority.GroupLimits(), permit.Authority.GroupLimits()) {
		quota.SettleKey(r.Context(), activeLease, false, nil, f.log)
		fresh := permit.Authority
		if failure := f.gate.CheckKeyAddress(r, fresh); failure != nil {
			return nil, codemode.Refuse(failure.Status, "code_ip_not_allowed")
		}
		fresh, failure := f.gate.IdentifyEndUser(r, fresh)
		if failure != nil {
			return nil, codemode.Refuse(failure.Status, "code_end_user_invalid")
		}
		if fresh.EndUserDigest != authority.EndUserDigest {
			return nil, codemode.Refuse(409, "code_end_user_changed")
		}
		activeLease, failure = f.admission.ReserveCodeRate(r.Context(), fresh, observation.Estimate, codeGenerationTimeout+time.Minute, slug)
		if failure != nil {
			return nil, codemode.Refuse(failure.Status, "code_rate_limited")
		}
	}
	if permit.Pin.AccountID != permit.Account.ID || permit.Pin.Principal != permit.Account.Principal || permit.Authority.ID != authority.ID {
		return activeLease, codemode.Refuse(503, "code_binding_invalid")
	}
	return activeLease, nil
}

func (f *Forwarder) bindCodeTarget(req codeRequest, permit codesessions.Permit, recovery *codesessions.Recovery, model string) (boundCodeTarget, *admission.Lease, error) {
	target, err := resolveCodeTarget(req.release.Snapshot(), req.route, permit.Account.ProviderID, req.inbound, req.transport)
	if err != nil {
		return boundCodeTarget{}, nil, err
	}
	if !target.adapter.ServesModel(target.endpoint.Protocol, model) {
		return boundCodeTarget{}, nil, codemode.Refuse(503, "code_configuration_unsupported")
	}
	providerLease, gateFailure := f.admission.ReserveCodeProvider(req.r.Context(), permit.Account.ProviderID, target.config, codeProviderDemand(req.observation), codeGenerationTimeout+time.Minute)
	if gateFailure != nil {
		return boundCodeTarget{}, nil, codemode.Refuse(gateFailure.Status, "code_provider_rate_limited")
	}
	auth, failure := f.authorizer.AuthorizeCode(req.r.Context(), target.config, permit.Account, target.dispatchDescriptor())
	if failure != nil {
		return boundCodeTarget{}, providerLease, codemode.Refuse(503, "code_account_unavailable")
	}
	if err := target.adapter.ValidateAuthorization(target.endpoint, auth, permit.Pin.Principal); err != nil {
		return boundCodeTarget{}, providerLease, err
	}
	if recovery != nil && recovery.AccountID != "" && (auth.CredentialID != recovery.CredentialID || auth.GrantGeneration <= recovery.GrantGeneration) {
		return boundCodeTarget{}, providerLease, codemode.Refuse(409, "code_recovery_unsafe")
	}
	return boundCodeTarget{target: target, auth: auth}, providerLease, nil
}
