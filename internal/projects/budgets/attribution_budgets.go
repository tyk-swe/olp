package budgets

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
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

func readAttributionBudgets(r *http.Request, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string) (httpkit.Reply, error) {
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
	return access.Transact(a.server, r, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		if err = p.Project(&id, authz.Change); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		current, etag, err := projects.ReadPolicies(r.Context(), tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = httpkit.Match(r, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		_, err = projects.WritePolicies(r.Context(), tx, id, projects.Policies{EndUser: current.EndUser, Attribution: current.Attribution, RouteGroups: current.RouteGroups, Budget: current.Budget, Templates: current.Templates, AttributionBudgets: normalized})
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = database.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, err := readAttributionBudgets(r, tx, id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return reply, access.Event{Action: "project.attribution_budgets.update", Resource: "project", ID: id}, nil
	})
}
