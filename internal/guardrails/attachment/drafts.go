package attachment

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type Draft struct {
	Slug             string
	PolicyRevisionID string
	Position         int
}

func Stage(ctx context.Context, tx pgx.Tx, actor, draftID, revisionID string, position int) error {
	_, err := tx.Exec(ctx, "INSERT INTO olp.guardrail_draft_attachments(draft_id,policy_revision_id,position,created_by) VALUES($1,$2,$3,$4) ON CONFLICT(draft_id,position) DO UPDATE SET policy_revision_id=excluded.policy_revision_id", draftID, revisionID, position, actor)
	return err
}

func Drafts(ctx context.Context, q database.Queryer) ([]Draft, error) {
	rows, err := q.Query(ctx, "SELECT d.slug,a.policy_revision_id::text,a.position FROM olp.guardrail_draft_attachments a JOIN olp.route_drafts d ON d.id=a.draft_id ORDER BY d.updated_at,a.position")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Draft])
}

func Staged(ctx context.Context, q database.Queryer, draftID, routeID string) ([]guardrails.Attachment, error) {
	rows, err := q.Query(ctx, "SELECT policy_revision_id::text,$2,$3::text,policy_revision_id::text,position FROM olp.guardrail_draft_attachments WHERE draft_id=$1 ORDER BY position", draftID, guardrail.RouteScope, routeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[guardrails.Attachment])
}

func Promote(ctx context.Context, tx pgx.Tx, actor, draftID, routeID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO olp.guardrail_attachments(id,scope,scope_id,policy_revision_id,position,etag,created_by)
 SELECT gen_random_uuid(),'route',$2,policy_revision_id,position,gen_random_uuid(),$3 FROM olp.guardrail_draft_attachments WHERE draft_id=$1
 ON CONFLICT(scope,scope_id,position) DO UPDATE SET policy_revision_id=excluded.policy_revision_id,etag=excluded.etag
 WHERE olp.guardrail_attachments.policy_revision_id<>excluded.policy_revision_id`, draftID, routeID, actor)
	return err
}
