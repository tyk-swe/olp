package ledger

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/limits"
)

type recordedExec struct {
	sql  string
	args []any
}

type fakeAccountTx struct {
	pgx.Tx
	execs []recordedExec
	errs  []error
}

func (f *fakeAccountTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	idx := len(f.execs)
	f.execs = append(f.execs, recordedExec{sql: sql, args: args})
	if idx < len(f.errs) && f.errs[idx] != nil {
		return pgconn.CommandTag{}, f.errs[idx]
	}
	return pgconn.CommandTag{}, nil
}

func TestSyncAggregateTotalAnchor(t *testing.T) {
	t.Parallel()

	const accountID = "acct-123"
	cases := []struct {
		name     string
		hadTotal bool
		hasTotal bool
		wantSQL  string
	}{
		{
			name:     "enable transition sets anchor to now",
			hadTotal: false,
			hasTotal: true,
			wantSQL:  "UPDATE olp.aggregate_budget_accounts SET total_anchor_at=now() WHERE id=$1",
		},
		{
			name:     "clear transition sets anchor to null",
			hadTotal: true,
			hasTotal: false,
			wantSQL:  "UPDATE olp.aggregate_budget_accounts SET total_anchor_at=NULL WHERE id=$1",
		},
		{
			name:     "unchanged true skips update",
			hadTotal: true,
			hasTotal: true,
		},
		{
			name:     "unchanged false skips update",
			hadTotal: false,
			hasTotal: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &fakeAccountTx{}
			if err := SyncAggregateTotalAnchor(t.Context(), tx, accountID, tc.hadTotal, tc.hasTotal); err != nil {
				t.Fatalf("SyncAggregateTotalAnchor error: %v", err)
			}
			if tc.wantSQL == "" {
				if len(tx.execs) != 0 {
					t.Fatalf("expected 0 execs, got %d: %+v", len(tx.execs), tx.execs)
				}
				return
			}
			if len(tx.execs) != 1 {
				t.Fatalf("expected 1 exec, got %d: %+v", len(tx.execs), tx.execs)
			}
			if tx.execs[0].sql != tc.wantSQL {
				t.Fatalf("sql = %q, want %q", tx.execs[0].sql, tc.wantSQL)
			}
			if len(tx.execs[0].args) != 1 || tx.execs[0].args[0] != accountID {
				t.Fatalf("args = %v, want [%q]", tx.execs[0].args, accountID)
			}
		})
	}

	t.Run("propagates anchor update error", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("db write failed")
		tx := &fakeAccountTx{errs: []error{wantErr}}
		if err := SyncAggregateTotalAnchor(t.Context(), tx, accountID, false, true); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestSyncAggregateBudgetAccount(t *testing.T) {
	t.Parallel()

	const (
		level   = "organization"
		subject = "org-123"
	)
	accountID := limits.AggregateBudgetID(level, subject)

	cases := []struct {
		name       string
		limited    bool
		hadTotal   bool
		hasTotal   bool
		wantEnsure bool
		wantAnchor string
	}{
		{
			name:       "limited and enable transition ensures account then anchors",
			limited:    true,
			hadTotal:   false,
			hasTotal:   true,
			wantEnsure: true,
			wantAnchor: "total_anchor_at=now()",
		},
		{
			name:       "limited and clear transition ensures account then clears anchor",
			limited:    true,
			hadTotal:   true,
			hasTotal:   false,
			wantEnsure: true,
			wantAnchor: "total_anchor_at=NULL",
		},
		{
			name:       "limited and unchanged true ensures account only",
			limited:    true,
			hadTotal:   true,
			hasTotal:   true,
			wantEnsure: true,
		},
		{
			name:       "limited and unchanged false ensures account only",
			limited:    true,
			hadTotal:   false,
			hasTotal:   false,
			wantEnsure: true,
		},
		{
			name:       "unlimited and clear transition clears anchor without insert",
			limited:    false,
			hadTotal:   true,
			hasTotal:   false,
			wantEnsure: false,
			wantAnchor: "total_anchor_at=NULL",
		},
		{
			name:       "unlimited and enable transition anchors without insert",
			limited:    false,
			hadTotal:   false,
			hasTotal:   true,
			wantEnsure: false,
			wantAnchor: "total_anchor_at=now()",
		},
		{
			name:       "unlimited and unchanged true performs no execs",
			limited:    false,
			hadTotal:   true,
			hasTotal:   true,
			wantEnsure: false,
		},
		{
			name:       "unlimited and unchanged false performs no execs",
			limited:    false,
			hadTotal:   false,
			hasTotal:   false,
			wantEnsure: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx := &fakeAccountTx{}
			if err := SyncAggregateBudgetAccount(t.Context(), tx, level, subject, tc.limited, tc.hadTotal, tc.hasTotal); err != nil {
				t.Fatalf("SyncAggregateBudgetAccount error: %v", err)
			}
			var wantCount int
			if tc.wantEnsure {
				wantCount++
			}
			if tc.wantAnchor != "" {
				wantCount++
			}
			if len(tx.execs) != wantCount {
				t.Fatalf("exec count = %d, want %d (%+v)", len(tx.execs), wantCount, tx.execs)
			}
			idx := 0
			if tc.wantEnsure {
				if !strings.HasPrefix(tx.execs[idx].sql, "INSERT INTO olp.aggregate_budget_accounts (id,organization_id)") {
					t.Fatalf("exec[%d] sql = %q, want organization insert", idx, tx.execs[idx].sql)
				}
				if len(tx.execs[idx].args) != 2 || tx.execs[idx].args[0] != accountID || tx.execs[idx].args[1] != subject {
					t.Fatalf("exec[%d] args = %v, want [%q %q]", idx, tx.execs[idx].args, accountID, subject)
				}
				idx++
			}
			if tc.wantAnchor != "" {
				if !strings.Contains(tx.execs[idx].sql, tc.wantAnchor) {
					t.Fatalf("exec[%d] sql = %q, want substring %q", idx, tx.execs[idx].sql, tc.wantAnchor)
				}
				if len(tx.execs[idx].args) != 1 || tx.execs[idx].args[0] != accountID {
					t.Fatalf("exec[%d] args = %v, want [%q]", idx, tx.execs[idx].args, accountID)
				}
			}
		})
	}

	t.Run("stops before anchor when ensure fails", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("insert failed")
		tx := &fakeAccountTx{errs: []error{wantErr}}
		if err := SyncAggregateBudgetAccount(t.Context(), tx, level, subject, true, false, true); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if len(tx.execs) != 1 {
			t.Fatalf("expected 1 exec before failure, got %d", len(tx.execs))
		}
	})

	t.Run("returns error on invalid level when limited", func(t *testing.T) {
		t.Parallel()
		tx := &fakeAccountTx{}
		if err := SyncAggregateBudgetAccount(t.Context(), tx, "unknown", subject, true, false, true); err == nil {
			t.Fatal("expected error for invalid aggregate budget level")
		}
		if len(tx.execs) != 0 {
			t.Fatalf("expected 0 execs for invalid level, got %d", len(tx.execs))
		}
	})

	t.Run("propagates anchor error after ensure succeeds", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("anchor failed")
		tx := &fakeAccountTx{errs: []error{nil, wantErr}}
		if err := SyncAggregateBudgetAccount(t.Context(), tx, level, subject, true, false, true); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if len(tx.execs) != 2 {
			t.Fatalf("expected 2 execs, got %d", len(tx.execs))
		}
	})
}
