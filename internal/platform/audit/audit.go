package audit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

type Entry struct {
	UserID          string
	TokenID         string
	Action          string
	ResourceType    string
	ResourceID      string
	Outcome         string
	SourceIP        string
	UserAgentFamily string
	ProjectID       *string
}

func Insert(ctx context.Context, tx pgx.Tx, entry Entry) error {
	_, err := tx.Exec(ctx, insertSQL, entry.values()...)
	return err
}

func Purge(ctx context.Context, tx pgx.Tx, before time.Time, limit int) (int64, error) {
	tag, err := tx.Exec(ctx, purgeSQL, before, limit)
	return tag.RowsAffected(), err
}

func (e Entry) values() []any {
	return []any{ids.New(), ptr.NonZero(e.UserID), ptr.NonZero(e.TokenID), e.Action, e.ResourceType, e.ResourceID, e.Outcome, ptr.NonZero(e.SourceIP), e.UserAgentFamily, e.ProjectID}
}
