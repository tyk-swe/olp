package identity

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/identity/scim"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type SCIMProjectGrant struct {
	Project string `json:"project"`
	Role    string `json:"role"`
}

type SCIMGroupMapping struct {
	Name        string
	Role        *string
	AccessScope string
	Projects    []SCIMProjectGrant
}

type SCIMGroupProjectRef struct {
	Value string `json:"value"`
	Role  string `json:"role"`
}

type SCIMGroupExtension struct {
	Role        *string               `json:"role,omitempty"`
	AccessScope string                `json:"accessScope"`
	Projects    []SCIMGroupProjectRef `json:"projects"`
}

const scimGroupExtensionSQL = `COALESCE(NULLIF(g.document->'` + scim.GroupExtension + `','null'::jsonb),'{}'::jsonb) ||
	jsonb_build_object('projects',COALESCE((SELECT jsonb_agg(jsonb_build_object('value',m.project_id,'role',m.role) ORDER BY m.project_id)
	FROM olp.scim_group_projects m WHERE m.group_id=g.id),'[]'::jsonb))`

func TouchSCIMGroupsForProject(ctx context.Context, tx pgx.Tx, projectID string) error {
	_, err := tx.Exec(ctx, `UPDATE olp.scim_groups g SET etag=uuidv7(),updated_at=now()
		WHERE EXISTS(SELECT 1 FROM olp.scim_group_projects m WHERE m.group_id=g.id AND m.project_id=$1)`, projectID)
	return err
}

func ReadSCIMGroupMappings(ctx context.Context, q database.Queryer) ([]SCIMGroupMapping, error) {
	rows, err := q.Query(ctx, `SELECT g.document->>'displayName',g.document->'`+scim.GroupExtension+`'->>'role',COALESCE(g.document->'`+scim.GroupExtension+`'->>'accessScope','assigned'),COALESCE((SELECT jsonb_agg(jsonb_build_object('project',p.name,'role',m.role) ORDER BY p.name) FROM olp.scim_group_projects m JOIN olp.projects p ON p.id=m.project_id WHERE m.group_id=g.id),'[]'::jsonb) FROM olp.scim_groups g ORDER BY lower(g.document->>'displayName')`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[SCIMGroupMapping])
}
