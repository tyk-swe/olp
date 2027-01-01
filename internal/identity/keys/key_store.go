package keys

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type StoredKey struct {
	Name      string
	ProjectID *string
	Revoked   bool
	Expired   bool
}

type NamedKey struct {
	ID      string
	Expired bool
}

func ReadAPIKey(ctx context.Context, q database.Queryer, id string) (StoredKey, bool, error) {
	var key StoredKey
	err := q.QueryRow(ctx, "SELECT name,project_id::text,revoked_at IS NOT NULL,expires_at IS NOT NULL AND expires_at<=now() FROM olp.api_keys WHERE id=$1", id).Scan(&key.Name, &key.ProjectID, &key.Revoked, &key.Expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredKey{}, false, nil
	}
	return key, err == nil, err
}

func ReadKeysNamed(ctx context.Context, q database.Queryer, projectID *string, name string) ([]NamedKey, error) {
	rows, err := q.Query(ctx, "SELECT id::text,expires_at IS NOT NULL AND expires_at<=now() FROM olp.api_keys WHERE project_id IS NOT DISTINCT FROM $1::uuid AND name=$2 AND revoked_at IS NULL", projectID, name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[NamedKey])
}

func ProjectKeyUsable(ctx context.Context, q database.Queryer, keyID, projectID string, createdBy *string) (bool, error) {
	var usable bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.api_keys WHERE id=$1 AND project_id=$2 AND revoked_at IS NULL AND ($3::uuid IS NULL OR created_by=$3))`, keyID, projectID, createdBy).Scan(&usable)
	return usable, err
}

const expireKeyOverlapsSQL = `DELETE FROM olp.api_key_overlaps WHERE expires_at<=now()
 OR api_key_id IN (SELECT id FROM olp.api_keys WHERE revoked_at IS NOT NULL)`

const expireRevokedRotatedSecretsSQL = `DELETE FROM olp.secrets
 WHERE purpose='rotated_api_key_secret'
   AND (expires_at<=now() OR id IN (SELECT id FROM olp.api_keys WHERE revoked_at IS NOT NULL))`

func ExpireKeyOverlaps(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, expireKeyOverlapsSQL); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, expireRevokedRotatedSecretsSQL)
	return err
}

func SetETag(ctx context.Context, tx pgx.Tx, id, etag string) error {
	_, err := tx.Exec(ctx, "UPDATE olp.api_keys SET etag=$2 WHERE id=$1", id, etag)
	return err
}
