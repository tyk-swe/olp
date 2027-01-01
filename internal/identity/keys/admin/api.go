package admin

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/management"
)

// SpendRefresher installs force-reset cost snapshots into Valkey so spend
// resets take effect immediately across gateway replicas.
type SpendRefresher interface {
	InstallResetSnapshots(ctx context.Context, snapshots []limits.Snapshot) error
}

type API struct {
	server         *access.Server
	overlaps       *keys.OverlapRecorder
	auth           *secrets.AuthKey
	keys           *secrets.KeyRing
	installation   string
	spendRefresher SpendRefresher
}

func NewAPI(server *access.Server, overlaps *keys.OverlapRecorder, auth *secrets.AuthKey) *API {
	return &API{server: server, overlaps: overlaps, auth: auth}
}

func (a *API) WithSecretStore(ring *secrets.KeyRing, installation string) *API {
	a.keys = ring
	a.installation = installation
	return a
}

func (a *API) WithSpendRefresher(refresher SpendRefresher) *API {
	a.spendRefresher = refresher
	return a
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/api-keys", a.apiKeys)
	a.server.Route(mux, "POST /api/v1/api-keys", a.createAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/bulk", a.bulkAPIKeys)
	a.server.Route(mux, "GET /api/v1/api-keys/{api_key_id}", a.apiKey)
	a.server.Route(mux, "PATCH /api/v1/api-keys/{api_key_id}", a.updateAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/revoke", a.revokeAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/rotate", a.rotateAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/claim-rotated-secret", a.claimRotatedAPIKeySecret)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/pause", a.pauseAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/resume", a.resumeAPIKey)
	a.server.Route(mux, "GET /api/v1/api-keys/{api_key_id}/pause-rollout", a.pauseRollout)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/reset-spend", a.resetAPIKeySpend)
	a.server.Route(mux, "GET /api/v1/personal-api-keys", a.personalAPIKeys)
	a.server.Route(mux, "POST /api/v1/personal-api-keys", a.createPersonalAPIKey)
	a.server.Route(mux, "PATCH /api/v1/personal-api-keys/{api_key_id}", a.updatePersonalAPIKey)
	a.server.Route(mux, "POST /api/v1/personal-api-keys/{api_key_id}/rotate", a.rotatePersonalAPIKey)
	a.server.Route(mux, "POST /api/v1/personal-api-keys/{api_key_id}/claim-rotated-secret", a.claimRotatedPersonalAPIKeySecret)
	a.server.Route(mux, "POST /api/v1/personal-api-keys/{api_key_id}/pause", a.pausePersonalAPIKey)
	a.server.Route(mux, "POST /api/v1/personal-api-keys/{api_key_id}/resume", a.resumePersonalAPIKey)
	a.server.Route(mux, "POST /api/v1/personal-api-keys/{api_key_id}/revoke", a.revokePersonalAPIKey)
	a.server.Route(mux, "GET /api/v1/workload-issuers", a.workloadIssuers)
	a.server.Route(mux, "POST /api/v1/workload-issuers", a.createWorkloadIssuer)
	a.server.Route(mux, "GET /api/v1/workload-issuers/{issuer_id}", a.workloadIssuer)
	a.server.Route(mux, "PUT /api/v1/workload-issuers/{issuer_id}", a.putWorkloadIssuer)
	if _, declared := management.Lookup("delete_workload_issuer"); declared {
		a.server.Route(mux, "DELETE /api/v1/workload-issuers/{issuer_id}", a.deleteWorkloadIssuer)
	}
}
