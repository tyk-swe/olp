package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/code"
)

type recordingRow struct {
	scanFn func(dest ...any) error
}

func (r recordingRow) Scan(dest ...any) error {
	return r.scanFn(dest...)
}

type recordingRows struct {
	pgx.Rows
	idx  int
	rows [][]any
}

func (r *recordingRows) Close()     {}
func (r *recordingRows) Err() error { return nil }

func (r *recordingRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *recordingRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = row[i].(string)
		case **int64:
			*d = row[i].(*int64)
		case **string:
			*d = row[i].(*string)
		case *time.Time:
			*d = row[i].(time.Time)
		default:
			return errors.New("unsupported scan dest")
		}
	}
	return nil
}

type recordingTx struct {
	pgx.Tx
	queries   []string
	queryFn   func(sql string, args ...any) (pgx.Rows, error)
	queryRowF func(sql string, args ...any) pgx.Row
	execFn    func(sql string, args ...any) (pgconn.CommandTag, error)
}

func (tx *recordingTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.queries = append(tx.queries, sql)
	return tx.queryFn(sql, args...)
}

func (tx *recordingTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	tx.queries = append(tx.queries, sql)
	return tx.queryRowF(sql, args...)
}

func (tx *recordingTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.queries = append(tx.queries, sql)
	return tx.execFn(sql, args...)
}

func TestReserveCodeTokensConstantStatements(t *testing.T) {
	t.Parallel()

	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	dayCap := int64(1000)
	monthCap := int64(10000)

	// 3 budgets x 2 periods = 6 active windows.
	budgetRows := [][]any{
		{"b1", &dayCap, &monthCap, (*string)(nil), (*string)(nil), dayStart, monthStart},
		{"b2", &dayCap, &monthCap, new("route-1"), (*string)(nil), dayStart, monthStart},
		{"b3", &dayCap, &monthCap, new("route-1"), new("key-1"), dayStart, monthStart},
	}

	tx := &recordingTx{
		queryFn: func(sql string, _ ...any) (pgx.Rows, error) {
			return &recordingRows{rows: budgetRows}, nil
		},
		queryRowF: func(sql string, _ ...any) pgx.Row {
			return recordingRow{scanFn: func(dest ...any) error {
				if strings.Contains(sql, "WITH attempts AS MATERIALIZED") {
					*(dest[0].(*bool)) = true
					return nil
				}
				if strings.Contains(sql, "inserted_reservations") {
					*(dest[0].(*int)) = 6
					return nil
				}
				return errors.New("unexpected QueryRow SQL: " + sql)
			}}
		},
	}

	attempt := code.Attempt{ID: "att-1", ProjectID: "proj-1", RouteID: "route-1", APIKeyID: "key-1"}
	bound := &code.TokenBound{Tokens: 100, Evidence: "max_output_tokens"}
	if err := reserveCodeTokens(t.Context(), tx, attempt, bound); err != nil {
		t.Fatalf("reserveCodeTokens: %v", err)
	}
	if len(tx.queries) != 3 {
		t.Fatalf("reserveCodeTokens executed %d SQL statements for 6 windows, want 3", len(tx.queries))
	}
}

func TestSettleCodeTokensSingleWindowUpdate(t *testing.T) {
	t.Parallel()

	tx := &recordingTx{
		queryRowF: func(sql string, _ ...any) pgx.Row {
			return recordingRow{scanFn: func(dest ...any) error {
				if strings.Contains(sql, "FROM olp.code_attempts") {
					*(dest[0].(*string)) = "prepared"
					*(dest[1].(**int64)) = nil
					*(dest[2].(*int64)) = 100
					return nil
				}
				if strings.Contains(sql, "UPDATE olp.code_token_windows") {
					*(dest[0].(*int)) = 6
					*(dest[1].(*int)) = 6
					return nil
				}
				return errors.New("unexpected QueryRow SQL: " + sql)
			}}
		},
		execFn: func(sql string, _ ...any) (pgconn.CommandTag, error) {
			return pgconn.NewCommandTag("UPDATE 1"), nil
		},
	}

	if err := settleCodeTokens(t.Context(), tx, "att-1", code.Usage{Total: new(int64(80))}, false); err != nil {
		t.Fatalf("settleCodeTokens: %v", err)
	}
	var windowUpdates int
	for _, q := range tx.queries {
		if strings.Contains(q, "UPDATE olp.code_token_windows") {
			windowUpdates++
		}
	}
	if windowUpdates != 1 {
		t.Fatalf("settleCodeTokens executed %d code_token_windows updates for 6 reservations, want 1", windowUpdates)
	}
}
