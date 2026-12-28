// Package adminquery provides shared project-scoped list and lookup helpers
// for agent admin HTTP endpoints.
package adminquery

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/platform/database"
)

// ListProjectScoped parses cursor pagination and project scope from r, queries
// rows from table ordered by id DESC, and builds a paginated HTTP reply.
// Callers must pass table and columns as package-level constants.
func ListProjectScoped[T any](
	r *http.Request,
	p authz.Principal,
	db database.Queryer,
	table string,
	columns string,
	id func(T) string,
) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	project, err := p.ProjectFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items, err := database.QueryRowsByName[T](r.Context(), db, `SELECT `+columns+` FROM `+table+`
 WHERE id<$1 AND ($2 OR project_id=ANY($3::uuid[])) AND ($4='' OR project_id=NULLIF($4,'')::uuid)
 ORDER BY id DESC LIMIT $5`, page.Before, p.AllProjects, p.ProjectIDs(), project, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, page, id), nil
}

// GetVisible parses the UUID path parameter param from r, loads one row from
// table by id, and verifies that p has authz.View access to its project.
// Callers must pass table and columns as package-level constants.
func GetVisible[T any](
	r *http.Request,
	p authz.Principal,
	db database.Queryer,
	param string,
	table string,
	columns string,
	projectID func(T) string,
) (T, error) {
	var zero T
	id, err := httpkit.IDParam(r, param)
	if err != nil {
		return zero, err
	}
	item, err := database.QueryOneByName[T](r.Context(), db, `SELECT `+columns+` FROM `+table+` WHERE id=$1`, id)
	if err != nil {
		return zero, err
	}
	project := projectID(item)
	if err := p.Project(&project, authz.View); err != nil {
		return zero, err
	}
	return item, nil
}
