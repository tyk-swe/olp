package bundles

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type Store interface {
	Put(ctx context.Context, archive []byte) (string, error)
	Get(ctx context.Context, digest string) ([]byte, error)
	PruneUnreferenced(ctx context.Context, before time.Time) (int64, error)
}

type PostgresStore struct {
	Pool *pgxpool.Pool
}

var _ Store = PostgresStore{}

func (s PostgresStore) Put(ctx context.Context, archive []byte) (string, error) {
	if len(archive) == 0 || len(archive) > MaxCompressed {
		return "", errors.New("invalid bundle size")
	}
	digest := protocol.Digest(archive)
	_, err := s.Pool.Exec(ctx, `INSERT INTO olp.code_plugin_bundles (digest,size_bytes,archive)
        VALUES ($1,$2,$3) ON CONFLICT (digest) DO NOTHING`, digest, len(archive), archive)
	if err != nil {
		return "", err
	}
	return digest, nil
}

func (s PostgresStore) Get(ctx context.Context, digest string) ([]byte, error) {
	var archive []byte
	err := s.Pool.QueryRow(ctx, `SELECT archive FROM olp.code_plugin_bundles WHERE digest=$1`, digest).Scan(&archive)
	return archive, err
}

func (s PostgresStore) PruneUnreferenced(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.Pool.Exec(ctx, `DELETE FROM olp.code_plugin_bundles b WHERE b.created_at<$1
        AND NOT EXISTS (SELECT FROM olp.code_plugin_builds WHERE bundle_digest=b.digest)
        AND NOT EXISTS (SELECT FROM olp.code_plugin_stage_jobs WHERE bundle_digest=b.digest)`, before)
	return result.RowsAffected(), err
}
