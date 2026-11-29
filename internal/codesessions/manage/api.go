package manage

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
)

type API struct {
	access *access.Server
}

func New(server *access.Server) *API {
	return &API{access: server}
}

func (a *API) Register(mux *http.ServeMux) {
	a.access.Route(mux, "GET /api/v1/code/accounts", a.listAccounts)
	a.access.Route(mux, "POST /api/v1/code/accounts", a.writeAccount)
	a.access.Route(mux, "PUT /api/v1/code/accounts/{id}", a.writeAccount)
	a.access.Route(mux, "PUT /api/v1/code/accounts/{id}/drain", a.setDrain)
	a.access.Route(mux, "POST /api/v1/code/accounts/{id}/allowance-reads", a.requestAllowanceRead)
	a.access.Route(mux, "GET /api/v1/code/bindings", a.listBindings)
	a.access.Route(mux, "POST /api/v1/code/bindings/{id}/retire", a.retireBinding)
}
