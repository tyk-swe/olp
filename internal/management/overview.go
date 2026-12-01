package management

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/management/contract"
)

// Overview serves the console's aggregate readiness counts so the overview
// page does not paginate full collections just to count them.
type Overview struct {
	Access *access.Server
}

// Register mounts the overview summary on the management surface.
func (o *Overview) Register(mux *http.ServeMux) {
	o.Access.Route(mux, "GET /api/v1/overview", o.summary)
}

func (o *Overview) summary(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	var err error
	var response contract.OverviewResponse
	err = o.Access.Pool.QueryRow(r.Context(),
		"SELECT "+
			"(SELECT count(*) FROM olp.providers WHERE state='active' AND active_revision IS NOT NULL AND ($1 OR project_id = ANY($2::uuid[]))),"+
			"(SELECT count(*) FROM olp.routes WHERE state='active' AND ($1 OR project_id = ANY($2::uuid[]))),"+
			"(SELECT count(*) FROM olp.provider_models WHERE enabled AND ($1 OR provider_id IN"+
			" (SELECT id FROM olp.providers WHERE project_id = ANY($2::uuid[])))),"+
			"EXISTS(SELECT 1 FROM olp.api_keys WHERE revoked_at IS NULL AND paused_at IS NULL"+
			" AND (expires_at IS NULL OR expires_at > now()) AND ($1 OR project_id = ANY($2::uuid[])))",
		p.AllProjects, p.ProjectIDs()).
		Scan(&response.ActiveProviders, &response.ActiveRoutes, &response.EnabledModels, &response.UsableApiKey)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(response), nil
}
