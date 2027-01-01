package budgets

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/limits"
)

// SpendRefresher installs force-reset cost snapshots into Valkey so spend
// resets take effect immediately across gateway replicas.
type SpendRefresher interface {
	InstallResetSnapshots(ctx context.Context, snapshots []limits.Snapshot) error
}

type API struct {
	server         *access.Server
	installation   string
	spendRefresher SpendRefresher
}

func NewAPI(server *access.Server, installation string) *API {
	return &API{server: server, installation: installation}
}

func (a *API) WithSpendRefresher(refresher SpendRefresher) *API {
	a.spendRefresher = refresher
	return a
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "GET /api/v1/projects/{project_id}/attribution-budgets", a.projectAttributionBudgets)
	a.server.Route(mux, "PUT /api/v1/projects/{project_id}/attribution-budgets", a.putProjectAttributionBudgets)
	a.server.Route(mux, "GET /api/v1/projects/{project_id}/budget", a.projectBudget)
	a.server.Route(mux, "PUT /api/v1/projects/{project_id}/budget", a.putProjectBudget)
	a.server.Route(mux, "POST /api/v1/projects/{project_id}/budget/reset-spend", a.resetProjectBudgetSpend)
	a.server.Route(mux, "GET /api/v1/budgets/installation", a.installationBudget)
	a.server.Route(mux, "PUT /api/v1/budgets/installation", a.putInstallationBudget)
	a.server.Route(mux, "POST /api/v1/budgets/installation/reset-spend", a.resetInstallationBudgetSpend)
	a.server.Route(mux, "GET /api/v1/organizations/{organization_id}/budget", a.installationBudget)
	a.server.Route(mux, "PUT /api/v1/organizations/{organization_id}/budget", a.putInstallationBudget)
	a.server.Route(mux, "POST /api/v1/organizations/{organization_id}/budget/reset-spend", a.resetOrganizationBudgetSpend)
	a.server.Route(mux, "GET /api/v1/budget-groups", a.groups)
	a.server.Route(mux, "POST /api/v1/budget-groups", a.createGroup)
	a.server.Route(mux, "GET /api/v1/budget-groups/{budget_group_id}", a.group)
	a.server.Route(mux, "PATCH /api/v1/budget-groups/{budget_group_id}", a.updateGroup)
	a.server.Route(mux, "DELETE /api/v1/budget-groups/{budget_group_id}", a.deleteGroup)
	a.server.Route(mux, "POST /api/v1/budget-groups/{budget_group_id}/reset-spend", a.resetBudgetGroupSpend)
	a.server.Route(mux, "GET /api/v1/budget-increases", a.increases)
	a.server.Route(mux, "POST /api/v1/budget-increases", a.createIncrease)
	a.server.Route(mux, "GET /api/v1/budget-increases/{increase_id}", a.increase)
	a.server.Route(mux, "DELETE /api/v1/budget-increases/{increase_id}", a.revokeIncrease)
	a.server.Route(mux, "GET /api/v1/budget-increase-requests", a.increaseRequests)
	a.server.Route(mux, "POST /api/v1/budget-increase-requests", a.createIncreaseRequest)
	a.server.Route(mux, "GET /api/v1/budget-increase-requests/{request_id}", a.increaseRequestByID)
	a.server.Route(mux, "POST /api/v1/budget-increase-requests/{request_id}/approve", a.approveIncreaseRequest)
	a.server.Route(mux, "POST /api/v1/budget-increase-requests/{request_id}/decline", a.declineIncreaseRequest)
	a.server.Route(mux, "GET /api/v1/execution-debits", a.debits)
}
