package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	a2aadmin "github.com/tyk-swe/olp/internal/agents/a2a/admin"
	delegationadmin "github.com/tyk-swe/olp/internal/agents/delegation/admin"
	"github.com/tyk-swe/olp/internal/agents/investigations"
	"github.com/tyk-swe/olp/internal/agents/publications"
	runsadmin "github.com/tyk-swe/olp/internal/agents/runs/admin"
	tasksadmin "github.com/tyk-swe/olp/internal/agents/tasks/admin"
	"github.com/tyk-swe/olp/internal/audit"
	cacheadmin "github.com/tyk-swe/olp/internal/cache/admin"
	codeadmin "github.com/tyk-swe/olp/internal/code/admin"
	runneradmin "github.com/tyk-swe/olp/internal/code/runner/admin"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/evals"
	captureadmin "github.com/tyk-swe/olp/internal/export/capture/admin"
	destinationadmin "github.com/tyk-swe/olp/internal/export/destination/admin"
	"github.com/tyk-swe/olp/internal/export/focus"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/surface/playground"
	personaladmin "github.com/tyk-swe/olp/internal/grants/personal/admin"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/attachment"
	credentialadmin "github.com/tyk-swe/olp/internal/guardrails/credential/admin"
	"github.com/tyk-swe/olp/internal/guardrails/definition"
	"github.com/tyk-swe/olp/internal/guardrails/policy"
	"github.com/tyk-swe/olp/internal/identity"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	keysadmin "github.com/tyk-swe/olp/internal/identity/keys/admin"
	"github.com/tyk-swe/olp/internal/identity/mfa"
	"github.com/tyk-swe/olp/internal/identity/oidc"
	"github.com/tyk-swe/olp/internal/identity/saml"
	"github.com/tyk-swe/olp/internal/identity/scim"
	accountingadmin "github.com/tyk-swe/olp/internal/mcp/accounting/admin"
	"github.com/tyk-swe/olp/internal/mcp/mgmt"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	mediaadmin "github.com/tyk-swe/olp/internal/media/jobs/admin"
	notificationsadmin "github.com/tyk-swe/olp/internal/notifications/admin"
	"github.com/tyk-swe/olp/internal/observability"
	"github.com/tyk-swe/olp/internal/overview"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/plugins"
	pluginsadmin "github.com/tyk-swe/olp/internal/plugins/admin"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/internal/projects/settings"
	promotionadmin "github.com/tyk-swe/olp/internal/promotion/admin"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/codeimport"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/release"
	releaseadmin "github.com/tyk-swe/olp/internal/release/admin"
	"github.com/tyk-swe/olp/internal/resources"
	resourcesadmin "github.com/tyk-swe/olp/internal/resources/admin"
	batchesadmin "github.com/tyk-swe/olp/internal/resources/batches/admin"
	batchupstream "github.com/tyk-swe/olp/internal/resources/batches/upstream"
	retrievaladmin "github.com/tyk-swe/olp/internal/retrieval/admin"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routes/catalog"
	"github.com/tyk-swe/olp/internal/routes/simulate"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/billing/imports"
	"github.com/tyk-swe/olp/internal/usage/billing/reconcile"
	completenessadmin "github.com/tyk-swe/olp/internal/usage/completeness/admin"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	pricebookadmin "github.com/tyk-swe/olp/internal/usage/pricebook/admin"
	reportsadmin "github.com/tyk-swe/olp/internal/usage/reports/admin"
	reportsexports "github.com/tyk-swe/olp/internal/usage/reports/exports"
)

// Management is everything the management API is composed from, so processes
// cannot drift from the routes the contract declares.
type Management struct {
	foundation
	serving       serving
	documents     signedDocuments
	Access        *access.Server
	Identity      *identity.Server
	mfa           *mfa.API
	oidc          *oidc.API
	saml          *saml.API
	scim          *scim.API
	ownerCheck    identity.OwnerCheck
	PluginRuntime *plugins.Runtime
}

// Register mounts the whole management API: the published contract, every
// feature's routes, and the catch-all that answers 404 for the rest.
func (m Management) Register(mux *http.ServeMux) {
	m.registerOperations(mux)
	m.registerAccess(mux)
	m.registerGuardrails(mux)
	mcpServers := m.registerAgents(mux)
	m.registerRouting(mux)
	providerServer := m.registerProviders(mux)
	codeadmin.NewAPI(m.Access).Register(mux)
	runners := runneradmin.NewAPI(m.Access, m.core.runners)
	runners.Orchestrator = m.core.runners.Orchestrator
	runners.Proxy = m.core.proxy
	runners.Register(mux)
	m.core.runners.Register(mux)
	m.registerInference(mux, mcpServers)
	m.registerAccounting(mux)
	m.registerPromotion(mux, providerServer)
}

func (m Management) fleetHealth() observability.FleetHealth {
	if m.stores.fleet == nil {
		return nil
	}
	return m.stores.fleet
}

func (f foundation) installationSecrets() secrets.SecretStore {
	return secrets.SecretStore{Installation: f.stores.installation, Keys: f.core.keys}
}

func publishRuntime(ctx context.Context, tx pgx.Tx, actor string) error {
	_, err := release.Publish(ctx, tx, actor)
	return err
}

func newManagement(startup context.Context, base foundation, served serving, documents signedDocuments) (Management, error) {
	c, stores, core, log := base.config, base.stores, base.core, base.log
	if err := access.PrepareInstallation(startup, stores.pool, stores.installation, core.auth, core.keys); err != nil {
		return Management{}, err
	}
	identityClient := egress.IdentityHTTPClient()
	control := access.New(access.Config{
		Pool: stores.pool, Installation: stores.installation, Origin: c.HTTP.PublicOrigin, Auth: core.auth, Keys: core.keys, Egress: core.policy, Log: log,
		OIDCClient:         identityClient,
		ConsumeRecent:      identity.ConsumeRecent,
		ClientIP:           func(r *http.Request) string { return consumer.ClientIP(r, c.HTTP.TrustedProxyCIDRs) },
		LocalLoginDisabled: !c.LocalLoginEnabled, LimitsEnforced: stores.limiter != nil,
	})
	checks := identity.SignInChecks{
		SAML: identity.FederatedSignInChecks{UsableOwner: saml.UsableOwner, HasUsableIdentity: saml.HasUsableIdentity},
		OIDC: identity.FederatedSignInChecks{UsableOwner: oidc.UsableOwner, HasUsableIdentity: oidc.HasUsableIdentity},
	}
	security := base.installationSecrets()
	sessions := identity.NewSessions(control, security, core.auth)
	localMFA := mfa.NewAPI(control, security, core.auth, sessions)
	signIn := identity.New(sessions, identity.Config{
		MFA:                         localMFA,
		OwnerCheck:                  checks.EnsureUsableOwner,
		Bootstrap:                   c.Secrets.bootstrapToken,
		SeedSettings:                settings.SeedDefaults,
		ManagementNetworkRestricted: len(c.HTTP.ManagementAllowedCIDRs) != 0,
		ResponseCacheConfigured:     core.responseCache != nil,
	})
	// Installing reads a module's manifest once, which the
	// interpreter is ready to do several times sooner.
	pluginRuntime, err := plugins.NewRuntime(startup, plugins.Interpreted, log)
	if err != nil {
		return Management{}, err
	}
	return Management{
		foundation: base, serving: served, documents: documents,
		Access: control, Identity: signIn, PluginRuntime: pluginRuntime,
		mfa:        localMFA,
		oidc:       oidc.NewAPI(control, security, core.auth, sessions, checks),
		saml:       saml.NewAPI(control, security, core.auth, sessions, checks),
		scim:       scim.NewAPI(control, checks.EnsureUsableOwner),
		ownerCheck: checks.EnsureUsableOwner,
	}, nil
}

func (m Management) registerOperations(mux *http.ServeMux) {
	access.RegisterOpenAPI(mux)
	mgmt.NewMCP(m.Access, mux).Register(mux)
	notificationsadmin.NewAPI(m.Access, *m.core.policy, m.installationSecrets()).Register(mux)
	(&overview.API{Access: m.Access}).Register(mux)
	(&observability.Management{Access: m.Access, Cache: m.health, Pool: m.Access.Pool, Fleet: m.fleetHealth()}).Register(mux)
}

func (m Management) registerAccess(mux *http.ServeMux) {
	m.scim.Register(mux)
	m.saml.Register(mux)
	m.oidc.Register(mux)
	m.mfa.Register(mux)
	m.Identity.Register(mux)
	projects.New(m.Access, m.ownerCheck).Register(mux)
	settings.NewAPI(m.Access, m.stores.installation, publishRuntime, m.ownerCheck).Register(mux)
	budgetsAPI := budgets.NewAPI(m.Access, m.stores.installation)
	if m.stores.limiter != nil {
		budgetsAPI.WithSpendRefresher(m.stores.limiter)
	}
	budgetsAPI.Register(mux)
	keysAPI := keysadmin.NewAPI(m.Access, m.serving.overlaps, m.core.auth).WithSecretStore(m.core.keys, m.stores.installation)
	if m.stores.limiter != nil {
		keysAPI.WithSpendRefresher(m.stores.limiter)
	}
	keysAPI.Register(mux)
	audit.NewAPI(m.Access).Register(mux)
}

func (m Management) registerGuardrails(mux *http.ServeMux) {
	credentialadmin.NewAPI(m.Access, m.installationSecrets()).Register(mux)
	definition.NewAPI(m.Access, publishRuntime).Register(mux)
	policy.NewAPI(m.Access, publishRuntime, func(r *http.Request, p authz.Principal, pinned guardrails.Pinned, in guardrails.Application) (guardrails.Result, error) {
		result, err := m.serving.guardrails.EvaluateGuardrails(r, guardrailsMember(p), pinned, in)
		return result, guardrailsHTTPError(err)
	}, func(r *http.Request, p authz.Principal, batch []guardrails.PinnedApplication) ([]guardrails.Result, error) {
		results, err := m.serving.guardrails.EvaluateGuardrailsBatch(r, guardrailsMember(p), batch)
		for i := range results {
			if results[i].Err != nil {
				results[i].Err = guardrailsHTTPError(results[i].Err)
			}
		}
		return results, guardrailsHTTPError(err)
	}).Register(mux)
	attachment.NewAPI(m.Access, publishRuntime).Register(mux)
}

func guardrailsMember(p authz.Principal) guardeval.Member {
	return guardeval.Member{
		UserID: p.UserID(),
		Admit: func(route *routing.Route) *fault.Error {
			if err := p.Authorize(authz.Playground); err != nil {
				return fault.PermissionError("guardrail_forbidden", "Playground access is required.")
			}
			if err := p.Project(route.ProjectID, authz.View); err != nil {
				return fault.ModelNotFound(route.Slug)
			}
			return nil
		},
	}
}

func guardrailsHTTPError(err error) error {
	failure, ok := errors.AsType[*fault.Error](err)
	if !ok {
		return err
	}
	if failure.Code == "guardrails_unavailable" || failure.Code == fault.Overloaded.Code {
		return problem.Fail(failure.Status, failure.Code, failure.Message)
	}
	return problem.Fail(failure.Status, failure.Code, "The guardrail could not be evaluated.")
}

func (m Management) registerAgents(mux *http.ServeMux) *registration.Server {
	plane := m.serving.agents
	a2aadmin.NewAPI(m.Access, plane.tasks, plane.operations).Register(mux)
	publications.New(m.Access, m.core.policy, plane.peers.ValidateCard, m.installationSecrets(), publishRuntime).Register(mux)
	evals.New(m.Access, m.serving.inference.MemberGeneration, m.log).Register(mux)
	runsadmin.NewAPI(m.Access).Register(mux)
	tasksadmin.NewAPI(m.Access).Register(mux)
	investigations.NewManagement(m.Access).Register(mux)
	delegationadmin.NewAPI(m.Access, m.core.rt, m.core.auth).Register(mux)
	mcpServers := registration.New(m.Access, m.core.policy, registration.NewExecutables(m.core.mcpExecutables, m.Access.Pool), m.installationSecrets(), publishRuntime)
	mcpServers.Register(mux)
	accountingadmin.NewAPI(m.Access).Register(mux)
	personaladmin.NewAPI(m.Access, mcpServers, plane.grants).Register(mux)
	return mcpServers
}

func (m Management) registerRouting(mux *http.ServeMux) {
	releaseadmin.NewAPI(m.Access).Register(mux)
	cacheadmin.NewAPI(m.Access, m.core.responseCache).Register(mux)
	(&catalog.Server{Access: m.Access, Runtime: m.core.rt, AuthenticateKey: m.catalogAuthority, Origin: m.Access.Origin}).Register(mux)
	routeServer := &routes.Server{Access: m.Access, Catalog: m.documents.catalog}
	routeServer.Register(mux)
	simulation := simulate.Config{
		DurableContinuation: m.core.keys != nil, InlineMedia: m.serving.inference.InlineMediaLimits(),
		Workflows: m.serving.inference.WorkflowResolver(), Release: m.core.rt.Release,
		Inputs: m.core.rt.RoutingInputs, Region: m.core.rt.Region(),
		Fleet: m.fleetHealth(),
	}
	if admission := m.serving.gateway.Admission; admission != nil {
		simulation.Supply = admission
	}
	simulate.NewAPI(m.Access, simulation).Register(mux)
}

func (m Management) catalogAuthority(r *http.Request) (keyauthority.Authority, error) {
	if m.serving.gateway == nil {
		return keyauthority.Authority{}, problem.Fail(503, "authority_unavailable", "Key authority is unavailable.")
	}
	authority, failure := m.serving.inference.Gate.Authenticate(r, "models_read")
	if failure != nil {
		return keyauthority.Authority{}, problem.Fail(failure.Status, failure.Code, failure.Message)
	}
	return authority, nil
}

func (m Management) registerProviders(mux *http.ServeMux) *providers.Server {
	var quotas providers.QuotaSource
	if m.stores.fleet != nil {
		quotas = m.stores.fleet
	}
	providerServer := providers.New(providers.Deps{
		Access: m.Access, Secrets: m.installationSecrets(), Egress: m.core.policy, Getenv: os.Getenv, ExternalSecrets: store.New(*m.core.policy, os.Getenv),
		Log: m.log, Plugins: m.core.pluginHost, Catalog: m.documents.catalog,
		Quotas: quotas,
	})
	providerServer.Register(mux)
	codeimport.NewAPI(m.Access, providerServer, m.core.pluginHost).Register(mux)
	pluginsadmin.NewAPI(m.Access, m.PluginRuntime, m.core.pluginHost, m.documents.pluginIndex, grants.RetireByPlugin).Register(mux)
	return providerServer
}

func playgroundCaller(principal authz.Principal) playground.Caller {
	return playground.Caller{
		UserID: principal.ID,
		Admit: func(route *routing.Route) *fault.Error {
			if principal.Project(route.ProjectID, authz.View) != nil {
				return fault.ModelNotFound(route.Slug)
			}
			return nil
		},
		AuthorizeProject: principal.Project,
	}
}

func (m Management) registerInference(mux *http.ServeMux, mcpServers *registration.Server) {
	retrievaladmin.NewAPI(m.Access).Register(mux)
	runner := playground.New(m.serving.inference.MemberGeneration, m.serving.inference.Config.MaxResponseBytes).
		WithTools(newPlaygroundToolRuntime(m.Access.Pool, mcpServers))
	playgroundLimits := []access.RouteOption{access.MaxBody(playground.BodyLimit), access.Deadline(playground.Timeout)}
	m.Access.Route(mux, "POST /api/v1/playground", func(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
		result, err := runner.Handle(r, playgroundCaller(principal))
		if err != nil {
			return httpkit.Reply{}, err
		}
		return httpkit.Reply{
			Status:              http.StatusOK,
			Body:                result.Body,
			DisableHTMLEscaping: result.DisableHTMLEscaping,
		}, nil
	}, playgroundLimits...)
	m.Access.Stream(mux, "POST /api/v1/playground/stream", func(w http.ResponseWriter, r *http.Request, principal authz.Principal) error {
		return runner.Stream(w, r, playgroundCaller(principal))
	}, playgroundLimits...)
	(&mediaadmin.API{Access: m.Access, Jobs: m.media.service, Spool: m.media.spool, Log: m.log}).Register(mux)
	batchAuth := transport.NewSigningAuth(m.core.policy, os.Getenv, m.core.pluginHost)
	(&batchesadmin.API{
		Access:      m.Access,
		Resolver:    resources.NewResolver(m.stores.pool),
		Credentials: m.core.rt,
		Egress:      m.core.policy,
		Connections: egress.NewConnectionClientCache(128),
		Client:      m.core.policy.Client(5 * time.Minute),
		Readers:     batchupstream.New(batchAuth, m.core.policy),
		Release:     m.core.rt.Release,
		Log:         m.log,
	}).Register(mux)
	resourcesadmin.New(m.Access).Register(mux)
}

func (m Management) registerAccounting(mux *http.ServeMux) {
	sinks.NewAPI(m.Access, m.core.policy, m.installationSecrets()).Register(mux)
	// Usage, pricing, request history and recovery reporting are part
	// of the management surface; their patterns are more specific than
	// its catch-all, which answers everything no surface claims.
	(&reportsadmin.API{
		Access:     m.Access,
		ExportJobs: reportsexports.NewStore(m.Access.Pool),
		Artifacts:  &reportsexports.SpoolStore{Spool: m.media.spool},
	}).Register(mux)
	(&pricebookadmin.API{Access: m.Access, Normalizer: pricebook.NewNormalizer(vendors.Kind), Egress: m.core.policy, Catalog: m.documents.catalog, CatalogKeys: m.documents.catalogKeys}).Register(mux)
	(&completenessadmin.API{Access: m.Access}).Register(mux)
	destinationadmin.NewAPI(m.Access, m.core.policy, m.installationSecrets()).Register(mux)
	focus.NewAPI(m.Access).Register(mux)
	captureadmin.NewAPI(m.Access).Register(mux)
	imports.NewAPI(m.Access, m.installationSecrets()).Register(mux)
	reconcile.NewAPI(m.Access, time.Now).Register(mux)
}

func (m Management) registerPromotion(mux *http.ServeMux, providerServer *providers.Server) {
	promotionadmin.NewAPI(promotionadmin.Deps{
		Access:     m.Access,
		SAML:       m.saml,
		SCIM:       m.scim,
		Egress:     m.core.policy,
		Normalizer: pricebook.NewNormalizer(vendors.Kind),
		Drafts:     providerServer.Drafts(),
		Secrets:    m.installationSecrets(),
	}).Register(mux)
}
