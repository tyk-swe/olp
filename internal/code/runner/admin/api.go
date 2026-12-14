package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type Runtime interface {
	Command(context.Context, string, protocol.Command) (protocol.Result, error)
	Revoke(runnerID, poolID string)
	RevokeBuild(buildID string)
}

type API struct {
	server  *access.Server
	runtime Runtime
}

type change struct {
	ID string `json:"id"`
}

func NewAPI(server *access.Server, runtime Runtime) *API {
	return &API{server: server, runtime: runtime}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/code/plugin-registry", a.registry)
	a.server.Route(mux, "GET /api/v1/code/plugin-builds", a.listBuilds)
	a.server.Route(mux, "POST /api/v1/code/plugin-builds", a.approveBuild)
	a.server.Route(mux, "POST /api/v1/code/plugin-builds/{id}/revoke", a.revokeBuild)
	a.server.Route(mux, "GET /api/v1/code/plugin-runners", a.listRunners)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners", a.pairRunner)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/commands", a.command, access.Deadline(5*time.Minute))
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/activate", a.activate)
	a.server.Route(mux, "POST /api/v1/code/plugin-runners/{id}/revoke", a.revokeRunner)
	a.registerShares(mux)
}
