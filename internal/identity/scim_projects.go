package identity

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func SCIMManagedProjects(ctx context.Context, tx pgx.Tx) ([]string, error) {
	var ids []string
	err := tx.QueryRow(ctx, "SELECT COALESCE(array_agg(DISTINCT project_id::text),'{}'::text[]) FROM olp.effective_project_members WHERE role='manager' AND project_id IN (SELECT project_id FROM olp.scim_group_projects WHERE role='manager')").Scan(&ids)
	return ids, err
}

func SCIMOrphansProject(ctx context.Context, tx pgx.Tx, projects []string) (bool, error) {
	if len(projects) == 0 {
		return false, nil
	}
	var orphaned bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.projects p WHERE p.id=ANY($1::uuid[]) AND NOT EXISTS(SELECT 1 FROM olp.effective_project_members m WHERE m.project_id=p.id AND m.role='manager'))", projects).Scan(&orphaned)
	return orphaned, err
}

func KeepSCIMManagers(ctx context.Context, tx pgx.Tx, projects []string) error {
	orphaned, err := SCIMOrphansProject(ctx, tx, projects)
	if err == nil && orphaned {
		err = problem.Fail(409, "last_project_manager", "Keep at least one project manager.")
	}
	return err
}

func TouchSCIMGroupsForProject(ctx context.Context, tx pgx.Tx, projectID string) error {
	_, err := tx.Exec(ctx, `UPDATE olp.scim_groups g SET etag=uuidv7(),updated_at=now()
		WHERE EXISTS(SELECT 1 FROM olp.scim_group_projects m WHERE m.group_id=g.id AND m.project_id=$1)`, projectID)
	return err
}
