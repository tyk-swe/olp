package budgets

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type executionDebitItem struct {
	ID              string  `json:"id"`
	APIKeyID        string  `json:"api_key_id"`
	ProjectID       *string `json:"project_id"`
	RunID           *string `json:"run_id"`
	Kind            string  `json:"kind"`
	State           string  `json:"state"`
	Currency        string  `json:"currency"`
	CostBound       string  `json:"cost_bound"`
	ChargeBound     string  `json:"charge_bound"`
	ObservedCost    string  `json:"observed_cost"`
	ObservedCharge  string  `json:"observed_charge"`
	RemainingCost   string  `json:"remaining_cost"`
	RemainingCharge string  `json:"remaining_charge"`
	BoundViolation  bool    `json:"bound_violation"`
	CreatedAt       string  `json:"created_at"`
}

func (a *API) debits(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	key := r.URL.Query().Get("api_key_id")
	if key != "" && !ids.Valid(key) {
		return httpkit.Reply{}, problem.Invalid("api_key_id", "Use a canonical API key UUID.")
	}
	rows, err := a.server.Pool.Query(r.Context(), `SELECT id::text,api_key_id::text,project_id::text,run_id::text,kind,state,currency,cost_bound::text,charge_bound::text,observed_cost::text,observed_charge::text,CASE WHEN closed_at IS NOT NULL THEN 0 ELSE GREATEST(0,cost_bound-observed_cost) END::text,CASE WHEN closed_at IS NOT NULL THEN 0 ELSE GREATEST(0,charge_bound-observed_charge) END::text,bound_violation,to_char(created_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM olp.execution_debits WHERE id<$1 AND ($2 OR project_id=ANY($3::uuid[])) AND ($4='' OR api_key_id=NULLIF($4,'')::uuid) ORDER BY id DESC LIMIT $5`, page.Before, p.AllProjects, p.ProjectIDs(), key, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[executionDebitItem])
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, func(item executionDebitItem) string { return item.ID }), nil
}
