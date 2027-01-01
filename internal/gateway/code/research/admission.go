package research

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type researchAttempt struct {
	log                  *slog.Logger
	account              code.Account
	config               routing.Configuration
	auth                 code.Authorization
	binding              code.ResearchSessionBinding
	lease, providerLease *admission.Lease
	streamLease          *admission.Lease
	dispatched           bool
}

func (h *Handler) prepareResearch(r *http.Request, release *release.Release, route code.Route, service string, authority keyauthority.Authority, notification bool) (*researchAttempt, error) {
	ctx := r.Context()
	fresh, account, err := h.researchAuthority(r, route, service, authority)
	if err != nil {
		return nil, err
	}
	a := &researchAttempt{log: h.log, account: account}
	prepared := false
	defer func() {
		if !prepared {
			a.finish(ctx)
		}
	}()
	var failure *fault.Error
	excluded := keyauthority.Tokens
	control := notification || r.Method == http.MethodGet
	if control {
		excluded |= keyauthority.Concurrency
	}
	a.lease, failure = h.admission.ReserveCodeRate(ctx, fresh.WithoutLimits(excluded), 0, researchTimeout+time.Minute, route.Slug)
	if failure != nil {
		return nil, code.Refuse(failure.Status, "code_rate_limited")
	}
	var found bool
	a.config, found = release.Snapshot().CodeConnection(route, account.ProviderID)
	if !found || a.config.ProfileID != plans.ZAIProfile {
		return nil, code.Refuse(503, "code_configuration_unsupported")
	}
	limited := a.config
	if limited.Options.Limits != nil {
		copy := *limited.Options.Limits
		copy.TokensPerMinute = nil
		copy.InputTokensPerMinute = nil
		copy.OutputTokensPerMinute = nil
		if control {
			copy.MaxConcurrency = nil
		}
		limited.Options.Limits = &copy
	}
	a.providerLease, failure = h.admission.ReserveCodeProvider(ctx, account.ProviderID, limited, quota.TokenDemand{}, researchTimeout+time.Minute)
	if failure != nil {
		return nil, code.Refuse(failure.Status, "code_provider_rate_limited")
	}
	if r.Method == http.MethodGet {
		a.streamLease, failure = h.admission.ReserveResearchStream(ctx, fresh, route.Slug, service, account.ProviderID, a.config.Options.Limits, researchTimeout)
		if failure != nil {
			return nil, code.Refuse(failure.Status, "code_research_stream_limited")
		}
	}
	a.auth, err = h.researchAuthorization(ctx, a.config, account, service)
	if err != nil {
		return nil, err
	}
	a.binding = researchBinding(fresh.ID, route, service, account, a.auth)
	prepared = true
	return a, nil
}

func (h *Handler) researchAuthority(r *http.Request, route code.Route, service string, authority keyauthority.Authority) (keyauthority.Authority, code.Account, error) {
	ctx := r.Context()
	fresh, account, err := h.ledger.AuthorizeResearch(ctx, route, authority.ID, service, authority.EndUserDigest)
	if err != nil {
		return fresh, account, err
	}
	if fresh.ID != authority.ID || account.ID != route.Tools.AccountID || account.ProjectID != route.ProjectID {
		return fresh, account, code.Refuse(403, "code_research_account_unavailable")
	}
	current, err := requestpolicy.BindWorkload(fresh, authority)
	if err != nil {
		return fresh, account, err
	}
	failure := h.gate.CheckKeyAddress(r, current)
	if failure == nil {
		current, failure = h.gate.IdentifyEndUser(r, current)
	}
	if failure != nil {
		return current, account, code.Refuse(failure.Status, "code_permission_denied")
	}
	if current.EndUserDigest != authority.EndUserDigest {
		digest := current.EndUserDigest
		fresh, account, err = h.ledger.AuthorizeResearch(ctx, route, authority.ID, service, digest)
		if err != nil {
			return fresh, account, err
		}
		if fresh.ID != authority.ID || account.ID != route.Tools.AccountID || account.ProjectID != route.ProjectID {
			return fresh, account, code.Refuse(403, "code_research_account_unavailable")
		}
		current, err = requestpolicy.BindWorkload(fresh, authority)
		if err != nil {
			return fresh, account, err
		}
		current = current.WithRequestContext(current.Attribution, digest)
	}
	if !current.AllowsEndUser(current.EndUserDigest) {
		return current, account, code.Refuse(403, "code_permission_denied")
	}
	labels, failure := ingress.ParseAttribution(r, current)
	if failure != nil {
		return current, account, code.Refuse(failure.Status, "code_invalid_attribution")
	}
	// The ledger's authority document carries no labels or label limits.
	current = current.WithRequestContext(labels, current.EndUserDigest)
	current.ProjectAttributionBudgets = authority.ProjectAttributionBudgets
	return current, account, nil
}

func (h *Handler) researchAuthorization(ctx context.Context, config routing.Configuration, account code.Account, service string) (code.Authorization, error) {
	auth, err := h.authorizer.AuthorizeResearch(ctx, config, account, service)
	if err != nil {
		return auth, err
	}
	vendor, _ := adapter.Lookup(code.AdapterZAICoding)
	endpoint, _ := vendor.Endpoint("v1/chat/completions")
	if err = vendor.ValidateAuthorization(endpoint, auth, account.Principal); err != nil || auth.CredentialID != account.CredentialID || auth.GrantGeneration < 1 {
		return auth, code.Refuse(503, "code_authorization_invalid")
	}
	return auth, nil
}

func researchBinding(key string, route code.Route, service string, account code.Account, auth code.Authorization) code.ResearchSessionBinding {
	return code.ResearchSessionBinding{APIKeyID: key, RevisionID: route.RevisionID, Service: service, AccountID: account.ID, CredentialID: auth.CredentialID, Generation: auth.GrantGeneration}
}

func (a *researchAttempt) finish(ctx context.Context) {
	// Research consumes requests and concurrency, without inference token usage.
	zero := int64(0)
	quota.SettleKey(ctx, a.lease, a.dispatched, &zero, a.log)
	quota.SettleKey(ctx, a.providerLease, a.dispatched, &zero, a.log)
	quota.SettleKey(ctx, a.streamLease, a.dispatched, &zero, a.log)
}
