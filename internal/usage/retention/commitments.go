package retention

import (
	"context"
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
)

const commitmentBatch = 512

func MaintainCommitments(ctx context.Context, db database.Execer, now, retained time.Time) error {
	if _, err := db.Exec(ctx, `SELECT olp.materialize_commitments($1,$2,$3)`, now, retained, commitmentBatch); err != nil {
		return fmt.Errorf("materialize commitments: %w", err)
	}
	return nil
}
