package admin

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/management"
)

type API struct {
	server   *access.Server
	overlaps *keys.OverlapRecorder
	auth     *secrets.AuthKey
}

func NewAPI(server *access.Server, overlaps *keys.OverlapRecorder, auth *secrets.AuthKey) *API {
	return &API{server: server, overlaps: overlaps, auth: auth}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/api-keys", a.apiKeys)
	a.server.Route(mux, "POST /api/v1/api-keys", a.createAPIKey)
	a.server.Route(mux, "GET /api/v1/api-keys/{api_key_id}", a.apiKey)
	a.server.Route(mux, "PATCH /api/v1/api-keys/{api_key_id}", a.updateAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/revoke", a.revokeAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/rotate", a.rotateAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/pause", a.pauseAPIKey)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/resume", a.resumeAPIKey)
	a.server.Route(mux, "GET /api/v1/api-keys/{api_key_id}/pause-rollout", a.pauseRollout)
	a.server.Route(mux, "POST /api/v1/api-keys/{api_key_id}/end-user", a.lookupEndUser)
	a.server.Route(mux, "GET /api/v1/workload-issuers", a.workloadIssuers)
	a.server.Route(mux, "POST /api/v1/workload-issuers", a.createWorkloadIssuer)
	a.server.Route(mux, "GET /api/v1/workload-issuers/{issuer_id}", a.workloadIssuer)
	a.server.Route(mux, "PUT /api/v1/workload-issuers/{issuer_id}", a.putWorkloadIssuer)
	if _, declared := management.Lookup("delete_workload_issuer"); declared {
		a.server.Route(mux, "DELETE /api/v1/workload-issuers/{issuer_id}", a.deleteWorkloadIssuer)
	}
}

func (a *API) lookupEndUser(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var projectID *string
	if err = a.server.Pool.QueryRow(r.Context(), "SELECT project_id::text FROM olp.api_keys WHERE id=$1", id).Scan(&projectID); err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(projectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		Identifier string `json:"identifier"`
	}
	if err = httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if !authority.ValidEndUserIdentifier(input.Identifier) {
		return httpkit.Reply{}, problem.Invalid("identifier", "Provide an end-user machine token of 1–128 characters.")
	}
	// Deliberately no mutation replay, audit payload, or raw-identifier query.
	return httpkit.OK(map[string]string{"end_user_digest": secrets.DigestEndUser(a.auth, projectID, input.Identifier)}), nil
}
