package admin

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func lock(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var project string
	err := tx.QueryRow(ctx, "SELECT project_id::text FROM olp.guardrail_credentials WHERE id=$1 FOR UPDATE", id).Scan(&project)
	return project, err
}

func referenced(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.guardrail_revisions WHERE CASE WHEN pg_input_is_valid(configuration->>'credential_ref','uuid') THEN (configuration->>'credential_ref')::uuid END=$1::uuid OR CASE WHEN pg_input_is_valid(configuration->'network'->>'credential_id','uuid') THEN (configuration->'network'->>'credential_id')::uuid END=$1::uuid)", id).Scan(&found)
	return found, err
}

func remove(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM olp.guardrail_credentials WHERE id=$1", id); err != nil {
		return err
	}
	return secrets.Delete(ctx, tx, secrets.GuardrailCredential, id)
}
