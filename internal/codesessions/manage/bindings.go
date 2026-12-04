package manage

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/codemode/codeadmin"
	"github.com/tyk-swe/olp/internal/codesessions"
)

func (a *API) listBindings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return codeadmin.List(a.access, r, p, codesessions.BindingListQuery, codeadmin.Match{
		Field: "account_id",
		SQL:   codesessions.BindingAccountMatchSQL,
	})
}

func (a *API) retireBinding(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.access, r, id, func(tx pgx.Tx, p authz.Principal) (codesessions.BindingScope, error) {
		scope, err := codesessions.ReadBindingScope(r.Context(), tx, id)
		if err != nil {
			return codesessions.BindingScope{}, err
		}
		project := scope.ProjectID
		if err := p.Project(&project, authz.Change); err != nil {
			return codesessions.BindingScope{}, err
		}
		return scope, nil
	}, func(tx pgx.Tx, _ authz.Principal, scope codesessions.BindingScope) (httpkit.Reply, access.Event, error) {
		body, err := codesessions.RetireBinding(r.Context(), tx, scope)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		project := scope.ProjectID
		return httpkit.OK(body), access.Event{Action: "code_binding.retire", Resource: "code_binding", ID: scope.RootID, Project: &project}, nil
	})
}
