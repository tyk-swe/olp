package admin

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
)

type API struct{ server *access.Server }

func NewAPI(server *access.Server) *API { return &API{server: server} }

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/code/routes", a.codeRoutes)
	a.server.Route(mux, "POST /api/v1/code/routes", a.writeCodeRoute)
	a.server.Route(mux, "PUT /api/v1/code/routes/{id}", a.writeCodeRoute)
	a.server.Route(mux, "POST /api/v1/code/routes/{id}/publish", a.publishCodeRoute)
	a.server.Route(mux, "GET /api/v1/code/routes/{id}/revisions", a.codeRevisions)
	a.server.Route(mux, "GET /api/v1/code/routes/{id}/client-config", a.codeClientConfiguration)
	a.server.Route(mux, "GET /api/v1/code/pools", a.pools)
	a.server.Route(mux, "POST /api/v1/code/pools", a.writePool)
	a.server.Route(mux, "PUT /api/v1/code/pools/{id}", a.writePool)
	a.server.Route(mux, "GET /api/v1/code/budgets", a.budgets)
	a.server.Route(mux, "POST /api/v1/code/budgets", a.writeBudget)
	a.server.Route(mux, "PUT /api/v1/code/budgets/{id}", a.writeBudget)
	a.server.Route(mux, "GET /api/v1/code/accounts", a.listAccounts)
	a.server.Route(mux, "POST /api/v1/code/accounts", a.writeAccount)
	a.server.Route(mux, "PUT /api/v1/code/accounts/{id}", a.writeAccount)
	a.server.Route(mux, "PUT /api/v1/code/accounts/{id}/drain", a.setDrain)
	a.server.Route(mux, "POST /api/v1/code/accounts/{id}/allowance-reads", a.requestAllowanceRead)
	a.server.Route(mux, "GET /api/v1/code/bindings", a.listBindings)
	a.server.Route(mux, "POST /api/v1/code/bindings/{id}/retire", a.retireBinding)
	a.server.Route(mux, "GET /api/v1/code/attempts", a.codeAttempts)
	a.server.Route(mux, "GET /api/v1/code/decisions", a.codeDecisions)
	a.server.Route(mux, "GET /api/v1/code/refusals", a.codeRefusals)
	a.server.Route(mux, "GET /api/v1/code/token-windows", a.codeTokenWindows)
}

func (a *API) pools(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return List(a.server, r, p, poolJSON)
}

func (a *API) budgets(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return List(a.server, r, p, `SELECT to_jsonb(x)-'created_by' FROM olp.code_token_budgets x`)
}

func (a *API) writePool(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in PoolInput
	if err := httpkit.Decode(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	input, validationError := in.Validated()
	if validationError != nil {
		return httpkit.Reply{}, validationError
	}
	return Write(a.server, r, Pools, input.ProjectID, input, func(tx pgx.Tx, p authz.Principal, id, etag string, existing bool) (any, error) {
		return SavePool(r.Context(), tx, p, id, etag, input, existing)
	})
}

func (a *API) writeBudget(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in BudgetInput
	if err := httpkit.Decode(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	input, validationError := in.Validated()
	if validationError != nil {
		return httpkit.Reply{}, validationError
	}
	return Write(a.server, r, Budgets, input.ProjectID, input, func(tx pgx.Tx, p authz.Principal, id, etag string, existing bool) (any, error) {
		return SaveBudget(r.Context(), tx, p, id, etag, input, existing)
	})
}
