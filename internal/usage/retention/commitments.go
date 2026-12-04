package retention

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const commitmentBatch = 512

func MaintainCommitments(ctx context.Context, db execer, now, retained time.Time) error {
	if _, err := db.Exec(ctx, `SELECT olp.materialize_commitments($1,$2,$3)`, now, retained, commitmentBatch); err != nil {
		return fmt.Errorf("materialize commitments: %w", err)
	}
	return nil
}

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}
