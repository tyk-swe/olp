package settings

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/identity"
)

type API struct {
	ownerCheck       identity.OwnerCheck
	server           *access.Server
	installation     string
	runtimePublisher func(context.Context, pgx.Tx, string) error
}

func NewAPI(server *access.Server, installation string, publish func(context.Context, pgx.Tx, string) error, ownerCheck identity.OwnerCheck) *API {
	return &API{server: server, installation: installation, runtimePublisher: publish, ownerCheck: ownerCheck}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/settings", a.list)
	a.server.Route(mux, "GET /api/v1/settings/export", a.getExportSettings)
	a.server.Route(mux, "PUT /api/v1/settings/export", a.updateExportSettings)
	a.server.Route(mux, "GET /api/v1/settings/{key}", a.get)
	a.server.Route(mux, "PUT /api/v1/settings/{key}", a.update)
	a.server.Public(mux, "GET /api/v1/branding", a.branding, access.CachePublicRevalidate())
	a.server.Route(mux, "PUT /api/v1/branding", a.updateBranding, access.MaxBody(100<<10))
}
