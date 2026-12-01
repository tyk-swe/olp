package projects

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
)

// Deletion removes an empty project boundary. PostgreSQL foreign keys retain
// provider, route, key and accounting history until those dependencies permit it.
func (s *Server) deleteProject(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.access, r, map[string]string{"project_id": id}, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		var etag string
		if err = tx.QueryRow(r.Context(), "SELECT etag::text FROM olp.projects WHERE id=$1 FOR UPDATE", id).Scan(&etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = httpkit.Match(r, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var used bool
		if err = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM olp.providers WHERE project_id=$1)
		 OR EXISTS(SELECT 1 FROM olp.routes WHERE project_id=$1)
		 OR EXISTS(SELECT 1 FROM olp.route_drafts WHERE project_id=$1)
		 OR EXISTS(SELECT 1 FROM olp.api_keys WHERE project_id=$1)`, id).Scan(&used); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if used {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "project_in_use", "Project still has resources or retained accounting history.")
		}
		if err := identity.TouchSCIMGroupsForProject(r.Context(), tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = tx.Exec(r.Context(), "DELETE FROM olp.projects WHERE id=$1", id); err != nil {
			var constraint *pgconn.PgError
			if errors.As(err, &constraint) && constraint.Code == "23503" {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "project_in_use", "Project still has resources or retained accounting history.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = access.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: http.StatusNoContent}
		return result, access.Event{Action: "project.delete", Resource: "project", ID: id}, nil
	})
}
