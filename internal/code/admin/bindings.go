package admin

import (
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code/sessions"
)

type codeBindingListItem struct {
	AccountID      *string         `json:"account_id"`
	APIKeyID       string          `json:"api_key_id"`
	Conversation   string          `json:"conversation"`
	CreatedAt      string          `json:"created_at"`
	ID             string          `json:"id"`
	PaidProviderID *string         `json:"paid_provider_id"`
	PaidSlotID     *string         `json:"paid_slot_id"`
	ParentID       *string         `json:"parent_id"`
	Pins           json.RawMessage `json:"pins"`
	Principal      *string         `json:"principal"`
	ProjectID      string          `json:"project_id"`
	RetiredAt      *string         `json:"retired_at"`
	RootID         string          `json:"root_id"`
	RouteID        string          `json:"route_id"`
}

func (a *API) listBindings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return List(a.server, r, p, func(item codeBindingListItem) string { return item.ID }, sessions.BindingListQuery, Match{
		Field: "account_id",
		SQL:   sessions.BindingAccountMatchSQL,
	})
}

func (a *API) retireBinding(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, id, func(tx pgx.Tx, p authz.Principal) (sessions.BindingScope, error) {
		scope, err := sessions.ReadBindingScope(r.Context(), tx, id)
		if err != nil {
			return sessions.BindingScope{}, err
		}
		project := scope.ProjectID
		if err := p.Project(&project, authz.Change); err != nil {
			return sessions.BindingScope{}, err
		}
		return scope, nil
	}, func(tx pgx.Tx, _ authz.Principal, scope sessions.BindingScope) (httpkit.Reply, access.Event, error) {
		body, err := sessions.RetireBinding(r.Context(), tx, scope)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		project := scope.ProjectID
		return httpkit.OK(body), access.Event{Action: "code_binding.retire", Resource: "code_binding", ID: scope.RootID, Project: &project}, nil
	})
}
