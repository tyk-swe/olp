package audit

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

type fakeAuditTx struct {
	pgx.Tx
	execs []struct {
		sql  string
		args []any
	}
}

func (f *fakeAuditTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.execs = append(f.execs, struct {
		sql  string
		args []any
	}{sql: sql, args: args})
	return pgconn.CommandTag{}, nil
}

func TestInsertBatch(t *testing.T) {
	t.Parallel()

	t.Run("empty entries skips Exec", func(t *testing.T) {
		tx := &fakeAuditTx{}
		if err := InsertBatch(t.Context(), tx, nil); err != nil {
			t.Fatalf("InsertBatch(nil) error: %v", err)
		}
		if len(tx.execs) != 0 {
			t.Fatalf("expected 0 Exec calls, got %d", len(tx.execs))
		}
	})

	t.Run("inserts multiple entries in one unnest statement", func(t *testing.T) {
		tx := &fakeAuditTx{}
		userID := uuid.NewString()
		tokenID := uuid.NewString()
		projID := uuid.NewString()
		r1, r2 := uuid.NewString(), uuid.NewString()

		entries := []Entry{
			{
				UserID:          userID,
				Action:          "api_key.pause",
				ResourceType:    "api_key",
				ResourceID:      r1,
				Outcome:         "success",
				SourceIP:        "198.51.100.1",
				UserAgentFamily: "Chrome",
				ProjectID:       &projID,
				Before:          map[string]any{"paused": false, "api_key": "olp_secret"},
				After:           map[string]any{"paused": true},
			},
			{
				TokenID:         tokenID,
				Action:          "api_key.pause",
				ResourceType:    "api_key",
				ResourceID:      r2,
				Outcome:         "success",
				SourceIP:        "",
				UserAgentFamily: "other",
				ProjectID:       nil,
			},
		}

		if err := InsertBatch(t.Context(), tx, entries); err != nil {
			t.Fatalf("InsertBatch error: %v", err)
		}
		if len(tx.execs) != 1 {
			t.Fatalf("expected 1 Exec call, got %d", len(tx.execs))
		}
		call := tx.execs[0]
		if !strings.Contains(call.sql, "INSERT INTO olp.audit") || !strings.Contains(call.sql, "unnest(") {
			t.Fatalf("unexpected SQL: %s", call.sql)
		}
		if len(call.args) != 12 {
			t.Fatalf("expected 12 slice args, got %d", len(call.args))
		}
		entryIDs := call.args[0].([]string)
		if len(entryIDs) != 2 || entryIDs[0] == entryIDs[1] {
			t.Fatalf("expected 2 distinct generated entry IDs, got %v", entryIDs)
		}
		userIDs := call.args[1].([]*string)
		if ptr.Value(userIDs[0]) != userID || userIDs[1] != nil {
			t.Fatalf("unexpected userIDs: %+v", userIDs)
		}
		tokenIDs := call.args[2].([]*string)
		if tokenIDs[0] != nil || ptr.Value(tokenIDs[1]) != tokenID {
			t.Fatalf("unexpected tokenIDs: %+v", tokenIDs)
		}
		resourceIDs := call.args[5].([]string)
		if !slices.Equal(resourceIDs, []string{r1, r2}) {
			t.Fatalf("unexpected resourceIDs: %v", resourceIDs)
		}
		sourceIPs := call.args[7].([]*string)
		if ptr.Value(sourceIPs[0]) != "198.51.100.1" || sourceIPs[1] != nil {
			t.Fatalf("unexpected sourceIPs: %+v", sourceIPs)
		}
		projectIDs := call.args[9].([]*string)
		if ptr.Value(projectIDs[0]) != projID || projectIDs[1] != nil {
			t.Fatalf("unexpected projectIDs: %+v", projectIDs)
		}
		beforeValues := call.args[10].([]*string)
		if beforeValues[0] == nil || strings.Contains(*beforeValues[0], "olp_secret") || !strings.Contains(*beforeValues[0], `"paused":false`) || beforeValues[1] != nil {
			t.Fatalf("unexpected beforeValues: %+v", beforeValues)
		}
		afterValues := call.args[11].([]*string)
		if afterValues[0] == nil || !strings.Contains(*afterValues[0], `"paused":true`) || afterValues[1] != nil {
			t.Fatalf("unexpected afterValues: %+v", afterValues)
		}
	})
}
