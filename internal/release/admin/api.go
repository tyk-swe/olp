package admin

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
)

type API struct {
	server *access.Server
}

func NewAPI(server *access.Server, _ *release.Manager) *API {
	return &API{server: server}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/runtime-generations", a.listGenerations)
}

func (a *API) listGenerations(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	page, pageErr := httpkit.Page(r)
	if pageErr != nil {
		return httpkit.Reply{}, pageErr
	}
	items, itemsErr := runtimeGenerations(r.Context(), a.server.Pool, page)
	if itemsErr != nil {
		return httpkit.Reply{}, itemsErr
	}
	return httpkit.ListReply(items, page)
}

func runtimeGenerations(ctx context.Context, q database.Queryer, page database.Pagination) ([]map[string]any, error) {
	return database.QueryJSON(ctx, q, "SELECT jsonb_build_object('id',g.id,'sequence',g.sequence,'sha256',g.sha256,'created_by',g.created_by,'created_by_email',u.email,'created_at',g.created_at) FROM olp.runtime_releases g JOIN olp.users u ON u.id=g.created_by WHERE g.id<$1 ORDER BY g.id DESC LIMIT $2", page.Before, page.Limit+1)
}
