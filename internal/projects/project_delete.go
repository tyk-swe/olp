package projects

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
)

func (s *Server) deleteProject(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Remove(s.access, r, access.Row("projects", id).With(database.Membership("projects", id, database.Exclusive)).Authority(), map[string]string{"project_id": id}, func(tx pgx.Tx, _ authz.Principal) (string, error) {
		return loadProject(r, tx, id)
	}, func(tx pgx.Tx, _ authz.Principal, etag string) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var used bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM olp.providers WHERE project_id=$1)
		 OR EXISTS(SELECT 1 FROM olp.routes WHERE project_id=$1)
		 OR EXISTS(SELECT 1 FROM olp.route_drafts WHERE project_id=$1)
		 OR EXISTS(SELECT 1 FROM olp.api_keys WHERE project_id=$1)`, id).Scan(&used); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if used {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "project_in_use", "Project still has resources or retained accounting history.")
		}
		if err := notifications.DeleteUnusedDefaultProjectRules(r.Context(), tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := identity.TouchSCIMGroupsForProject(r.Context(), tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), "DELETE FROM olp.projects WHERE id=$1", id); err != nil {
			if database.IsForeignKeyViolation(err) {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "project_in_use", "Project still has resources or retained accounting history.")
			}
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: http.StatusNoContent}
		return result, access.Event{Action: "project.delete", Resource: "project", ID: id}, nil
	})
}
