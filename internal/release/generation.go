package release

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

const runtimeChangeChannel = "olp_runtime_change"

type AuthorityGeneration struct {
	ID       string `json:"id"`
	Sequence int64  `json:"sequence"`
}

func AdvanceAuthority(ctx context.Context, tx pgx.Tx) (AuthorityGeneration, error) {
	var generation AuthorityGeneration
	if err := tx.QueryRow(ctx, "UPDATE olp.runtime_authority SET id=$1, sequence=sequence+1 WHERE singleton RETURNING id::text,sequence", ids.New()).Scan(&generation.ID, &generation.Sequence); err != nil {
		return AuthorityGeneration{}, err
	}
	_, err := tx.Exec(ctx, "SELECT pg_notify($1,'authority')", runtimeChangeChannel)
	return generation, err
}

func nextReleaseSequence(ctx context.Context, tx pgx.Tx) (int64, error) {
	var sequence int64
	if err := tx.QueryRow(ctx, "UPDATE olp.runtime_publication SET sequence=sequence+1 WHERE singleton RETURNING sequence").Scan(&sequence); err != nil {
		return 0, err
	}
	_, err := tx.Exec(ctx, "SELECT pg_notify($1,'release')", runtimeChangeChannel)
	return sequence, err
}

type Changes struct {
	Authority bool
	Snapshot  bool
}

func (c Changes) Merge(other Changes) Changes {
	return Changes{Authority: c.Authority || other.Authority, Snapshot: c.Snapshot || other.Snapshot}
}

func (c Changes) Publish(ctx context.Context, tx pgx.Tx, actor string) error {
	if c.Authority {
		if _, err := AdvanceAuthority(ctx, tx); err != nil {
			return err
		}
	}
	if !c.Snapshot {
		return nil
	}
	_, err := Publish(ctx, tx, actor)
	return err
}
