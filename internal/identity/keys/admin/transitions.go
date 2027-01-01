package admin

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	auditActionPause      = "api_key.pause"
	auditActionResume     = "api_key.resume"
	auditActionRevoke     = "api_key.revoke"
	auditActionResetSpend = "api_key.reset_spend"
)

func pauseKeyRow(ctx context.Context, tx pgx.Tx, id, etag string, authoritySequence int64) (*time.Time, error) {
	var pausedAt *time.Time
	err := tx.QueryRow(ctx, `UPDATE olp.api_keys SET paused_at=now(),paused_authority_sequence=$1,etag=$2 WHERE id=$3 RETURNING paused_at`,
		authoritySequence, etag, id).Scan(&pausedAt)
	return pausedAt, err
}

func resumeKeyRow(ctx context.Context, tx pgx.Tx, id, etag string) error {
	_, err := tx.Exec(ctx, `UPDATE olp.api_keys SET paused_at=NULL,paused_authority_sequence=NULL,etag=$1 WHERE id=$2`,
		etag, id)
	return err
}

func revokeKeyRow(ctx context.Context, tx pgx.Tx, id, etag string) (*time.Time, error) {
	var revokedAt *time.Time
	err := tx.QueryRow(ctx, `UPDATE olp.api_keys SET revoked_at=now(),etag=$1 WHERE id=$2 RETURNING revoked_at`,
		etag, id).Scan(&revokedAt)
	if err != nil {
		return nil, err
	}
	if err := secrets.Delete(ctx, tx, secrets.RotatedAPIKeySecret, id); err != nil {
		return nil, err
	}
	return revokedAt, nil
}
