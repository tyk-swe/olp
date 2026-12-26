// Package providers owns provider connections: configuration drafts, model
// discovery and capability declarations, credential pools, activation into immutable
// revisions, and history for the connector matrix.
package providers

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/probe"
	"github.com/tyk-swe/olp/internal/release"
)

// Quotas is nil where no Valkey is configured, and the console then shows the
// live counters as unknown instead of an idle zero.
type QuotaSource interface {
	Usage(ctx context.Context, lookup string) (fleet.Usage, error)
	Cooling(ctx context.Context, scopes ...string) (bool, error)
	Cooldown(ctx context.Context, scope string, d time.Duration) error
}

type Deps struct {
	Access          *access.Server
	Secrets         secrets.SecretStore
	Egress          *egress.Policy
	Getenv          func(string) string
	ExternalSecrets release.ExternalSecrets
	Quotas          QuotaSource
	Plugins         *plugins.Host
	Catalog         *catalog.Signed
	Log             *slog.Logger
}

// Server owns the HTTP handlers and the clients used for live probes and grants.
type Server struct {
	access   *access.Server
	drafts   *Drafts
	external release.ExternalSecrets
	quota    QuotaSource
	prober   *probe.Prober
	plugins  *plugins.Host
	catalog  *catalog.Signed
	log      *slog.Logger
}

// Drafts prepares and stores provider configuration for both the API and
// promotion. Callers supply the transaction and handle authorization.
type Drafts struct {
	egress  *egress.Policy
	secrets secrets.SecretStore
}

func New(deps Deps) *Server {
	return &Server{
		access:   deps.Access,
		drafts:   &Drafts{egress: deps.Egress, secrets: deps.Secrets},
		external: deps.ExternalSecrets,
		quota:    deps.Quotas,
		prober:   probe.New(deps.Egress, deps.Getenv, deps.Plugins, networkSecrets{server: deps.Access, secrets: deps.Secrets}),
		plugins:  deps.Plugins,
		catalog:  deps.Catalog,
		log:      deps.Log,
	}
}

func (s *Server) Register(mux *http.ServeMux) {
	s.access.Route(mux, "GET /api/v1/provider-profiles", s.profiles)
	s.access.Route(mux, "GET /api/v1/operation-dialects", operationDialects)
	s.access.Route(mux, "GET /api/v1/provider-kinds", kinds)
	s.access.Route(mux, "GET /api/v1/provider-kinds/{provider_kind}/capabilities", kindCapabilities)
	s.access.Route(mux, "GET /api/v1/provider-vendors", listVendors)
	s.access.Route(mux, "GET /api/v1/provider-models", s.inventory)
	s.access.Route(mux, "GET /api/v1/providers", s.providers)
	s.access.Route(mux, "POST /api/v1/providers", s.createProvider, access.MaxBody(1<<20))
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}", s.provider)
	s.access.Route(mux, "PATCH /api/v1/providers/{provider_id}", s.updateProvider, access.MaxBody(1<<20))
	s.access.Route(mux, "DELETE /api/v1/providers/{provider_id}", s.deleteProvider)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/activate", s.activateProvider)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/disable", s.disableProvider)
	// Each advertised capability, or each declared model of a provider without
	// discovery, can consume a full probe budget; reserve another management
	// budget for preparation, queueing, and persistence.
	probeTimeout := time.Duration(len(connection.Vocabulary())+1) * probe.Timeout
	s.access.Route(mux, "POST /api/v1/providers/probe", s.probeDraft, access.MaxBody(1<<20), access.Deadline(probeTimeout))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/probe", s.probe, access.Deadline(probeTimeout))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/discovery", s.discover, access.MaxBody(1<<20), access.Deadline(probeTimeout))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/restore-as-draft", s.restoreActiveAsDraft)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/models", s.models)
	s.access.Route(mux, "PATCH /api/v1/providers/{provider_id}/models", s.setModels)
	s.access.Route(mux, "PATCH /api/v1/providers/{provider_id}/models/{model_id}", s.setModel)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/network-credentials", s.networkCredentials)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/network-credentials", s.createNetworkCredential, access.MaxBody(256<<10))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/network-credentials/{credential_id}/revoke", s.revokeNetworkCredential)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/credentials", s.credentials)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/credentials", s.rotate, access.MaxBody(65536), access.Deadline(probeTimeout))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/credentials/{credential_id}/revoke", s.revoke)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/grant-enrollments", s.startGrantEnrollment, access.MaxBody(1<<10), access.Deadline(GrantStepTimeout))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}/continue", s.continueGrantEnrollment, access.MaxBody(2*maxGrantInput), access.Deadline(GrantStepTimeout))
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}/poll", s.pollGrantEnrollment, access.MaxBody(65536), access.Deadline(GrantStepTimeout))
	s.access.Route(mux, "DELETE /api/v1/providers/{provider_id}/grant-enrollments/{enrollment_id}", s.cancelGrantEnrollment)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/credential-slots", s.slots)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/credential-slots/{slot_id}", s.getSlot)
	s.access.Route(mux, "DELETE /api/v1/providers/{provider_id}/credential-slots/{slot_id}", s.deleteSlot)
	s.access.Route(mux, "PUT /api/v1/providers/{provider_id}/credential-slots/{slot_id}", s.writeSlot)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/credential-slots/{slot_id}/validate", s.validateSlot, access.MaxBody(65536), access.Deadline(probeTimeout))
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/revisions", s.revisions)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/revisions/diff", s.revisionDiff)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/revisions/{revision_id}", s.revision)
	s.access.Route(mux, "GET /api/v1/providers/{provider_id}/revisions/{revision_id}/models", s.revisionModels)
	s.access.Route(mux, "POST /api/v1/providers/{provider_id}/revisions/{revision_id}/restore-as-draft", s.restoreRevisionAsDraft)
}

func (s *Server) Drafts() *Drafts {
	return s.drafts
}
