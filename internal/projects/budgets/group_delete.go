package budgets

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/release"
)

func (a *API) deleteGroup(r *http.Request, caller authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "budget_group_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.managesGroup(r, caller, id); err != nil {
		return httpkit.Reply{}, err
	}
	type lockedGroup struct {
		projectID *string
		name      string
	}
	return access.Remove(a.server, r, access.ProjectRow("budget_groups", id).Authority(), map[string]string{"budget_group_id": id}, func(tx pgx.Tx, p authz.Principal) (lockedGroup, error) {
		var etag string
		var target lockedGroup
		if err := tx.QueryRow(r.Context(), "SELECT etag::text,project_id::text,name FROM olp.budget_groups WHERE id=$1 AND retired_at IS NULL FOR UPDATE", id).Scan(&etag, &target.projectID, &target.name); err != nil {
			return lockedGroup{}, err
		}
		if err := p.Project(target.projectID, authz.Change); err != nil {
			return lockedGroup{}, err
		}
		return target, httpkit.Match(r, etag)
	}, func(tx pgx.Tx, _ authz.Principal, target lockedGroup) (httpkit.Reply, access.Event, error) {
		if err := retireBudgetGroup(r.Context(), tx, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		_, err := release.AdvanceAuthority(r.Context(), tx)
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{
			Action:   "budget_group.delete",
			Resource: "budget_group",
			ID:       id,
			Project:  target.projectID,
			Before:   map[string]any{"id": id, "name": target.name, "retired": false},
			After:    map[string]any{"id": id, "name": target.name, "retired": true},
		}, err
	})
}

// A replayed delete returns its stored reply before the row is locked, and the
// retired row no longer matches the lock query, so the project check for that
// path is made here.
func (a *API) managesGroup(r *http.Request, caller authz.Principal, id string) error {
	var projectID *string
	if err := a.server.Pool.QueryRow(r.Context(), "SELECT project_id::text FROM olp.budget_groups WHERE id=$1", id).Scan(&projectID); err != nil {
		return err
	}
	return caller.Project(projectID, authz.Change)
}
