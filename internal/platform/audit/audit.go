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
	Before          any
	After           any
}

func Insert(ctx context.Context, tx pgx.Tx, entry Entry) error {
	_, err := tx.Exec(ctx, insertSQL, entry.values()...)
	return err
}

func InsertBatch(ctx context.Context, tx pgx.Tx, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	n := len(entries)
	entryIDs := make([]string, n)
	userIDs := make([]*string, n)
	tokenIDs := make([]*string, n)
	actions := make([]string, n)
	resourceTypes := make([]string, n)
	resourceIDs := make([]string, n)
	outcomes := make([]string, n)
	sourceIPs := make([]*string, n)
	userAgentFamilies := make([]string, n)
	projectIDs := make([]*string, n)
	beforeValues := make([]*string, n)
	afterValues := make([]*string, n)
	for i, e := range entries {
		entryIDs[i] = ids.New()
		userIDs[i] = ptr.NonZero(e.UserID)
		tokenIDs[i] = ptr.NonZero(e.TokenID)
		actions[i] = e.Action
		resourceTypes[i] = e.ResourceType
		resourceIDs[i] = e.ResourceID
		outcomes[i] = e.Outcome
		sourceIPs[i] = ptr.NonZero(e.SourceIP)
		userAgentFamilies[i] = e.UserAgentFamily
		projectIDs[i] = e.ProjectID
		beforeValues[i] = jsonTextPtr(RedactPayload(e.Before))
		afterValues[i] = jsonTextPtr(RedactPayload(e.After))
	}
	_, err := tx.Exec(ctx, insertBatchSQL, entryIDs, userIDs, tokenIDs, actions, resourceTypes, resourceIDs, outcomes, sourceIPs, userAgentFamilies, projectIDs, beforeValues, afterValues)
	return err
}

func Purge(ctx context.Context, tx pgx.Tx, before time.Time, limit int) (int64, error) {
	tag, err := tx.Exec(ctx, purgeSQL, before, limit)
	return tag.RowsAffected(), err
}

func (e Entry) values() []any {
	return []any{
		ids.New(),
		ptr.NonZero(e.UserID),
		ptr.NonZero(e.TokenID),
		e.Action,
		e.ResourceType,
		e.ResourceID,
		e.Outcome,
		ptr.NonZero(e.SourceIP),
		e.UserAgentFamily,
		e.ProjectID,
		jsonTextPtr(RedactPayload(e.Before)),
		jsonTextPtr(RedactPayload(e.After)),
	}
}

func jsonTextPtr(raw []byte) *string {
	if len(raw) == 0 {
		return nil
	}
	s := string(raw)
	return &s
}
