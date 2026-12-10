package projects

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
)

func AssignOrganization(ctx context.Context, tx pgx.Tx, project, organization string) error {
	if _, err := tx.Exec(ctx, "UPDATE olp.projects SET organization_id=$2,etag=$3,updated_at=now() WHERE id=$1", project, organization, ids.New()); err != nil {
		return err
	}
	snapshots, err := ledger.ReconcileAggregateBudget(ctx, tx, "organization", organization, time.Now())
	if err != nil {
		return err
	}
	if len(snapshots) > 0 {
		if err := debits.BumpOwnerVersionsTx(ctx, tx, []string{snapshots[0].OwnerID}); err != nil {
			return err
		}
	}
	_, err = database.AdvanceAuthority(ctx, tx)
	return err
}
