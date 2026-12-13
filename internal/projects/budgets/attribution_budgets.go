package budgets

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
)

func (a *API) projectAttributionBudgets(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&id, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return readAttributionBudgets(r, a.server.Pool, id)
}

func readAttributionBudgets(r *http.Request, q database.Queryer, id string) (httpkit.Reply, error) {
	var budgets, usage json.RawMessage
	var etag string
	if err := q.QueryRow(r.Context(), `SELECT attribution_budgets,etag::text,`+ledger.AttributionBudgetsSQL("p")+` FROM olp.projects p WHERE id=$1`, id).Scan(&budgets, &etag, &usage); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(map[string]any{"budgets": budgets, "usage": usage, "etag": etag}, etag), nil
}

func (a *API) putProjectAttributionBudgets(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		Budgets authority.AttributionBudgets `json:"budgets"`
	}
	if err = httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Budgets == nil {
		return httpkit.Reply{}, problem.Invalid("budgets", "Supply a budget map; an empty object clears caps without resetting spend.")
	}
	normalized, err := input.Budgets.Normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	return projects.UpdateProjectPolicy(a.server, r, id, "project.attribution_budgets.update",
		func(_ pgx.Tx, cur projects.Policies) (projects.Policies, error) {
			cur.AttributionBudgets = normalized
			return cur, nil
		},
		func(tx pgx.Tx, _ string) (httpkit.Reply, error) {
			return readAttributionBudgets(r, tx, id)
		},
	)
}
