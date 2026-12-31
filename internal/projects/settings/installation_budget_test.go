package settings

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

type budgetPolicyRow struct {
	policy *authority.BudgetPolicy
	err    error
}

func (r budgetPolicyRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(**authority.BudgetPolicy)) = r.policy
	return nil
}

type recordedBudgetExec struct {
	sql  string
	args []any
}

type fakeBudgetTx struct {
	pgx.Tx
	current  *authority.BudgetPolicy
	readErr  error
	readSQLs []string
	execs    []recordedBudgetExec
	execErrs []error
}

func (f *fakeBudgetTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	f.readSQLs = append(f.readSQLs, sql)
	return budgetPolicyRow{policy: f.current, err: f.readErr}
}

func (f *fakeBudgetTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	idx := len(f.execs)
	f.execs = append(f.execs, recordedBudgetExec{sql: sql, args: args})
	if idx < len(f.execErrs) && f.execErrs[idx] != nil {
		return pgconn.CommandTag{}, f.execErrs[idx]
	}
	return pgconn.CommandTag{}, nil
}

func TestValidateBudgetTimeZone(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"UTC", "Europe/Berlin"} {
		if err := ValidateBudgetTimeZone(zone); err != nil {
			t.Errorf("%q rejected: %v", zone, err)
		}
	}
	for _, zone := range []string{"", "Local", "/usr/share/zoneinfo/UTC", "../UTC", "Not/AZone"} {
		if err := ValidateBudgetTimeZone(zone); err == nil {
			t.Errorf("%q accepted", zone)
		}
	}
}

func TestSetInstallationBudget(t *testing.T) {
	t.Parallel()

	t.Run("enables total limit in order: read, ensure, anchor, update", func(t *testing.T) {
		t.Parallel()
		tx := &fakeBudgetTx{}
		total := "100.00"
		desired := &authority.BudgetPolicy{TotalCostLimit: &total}

		etag, err := SetInstallationBudget(t.Context(), tx, "inst-1", desired)
		if err != nil {
			t.Fatalf("SetInstallationBudget error: %v", err)
		}
		if etag == "" {
			t.Fatal("expected non-empty etag")
		}
		if len(tx.readSQLs) != 1 || tx.readSQLs[0] != "SELECT budget_policy FROM olp.installation WHERE id=$1" {
			t.Fatalf("readSQLs = %v", tx.readSQLs)
		}
		if len(tx.execs) != 3 {
			t.Fatalf("expected 3 execs (ensure, anchor, update), got %d: %+v", len(tx.execs), tx.execs)
		}
		if !strings.HasPrefix(tx.execs[0].sql, "INSERT INTO olp.aggregate_budget_accounts (id,installation_id)") {
			t.Fatalf("exec[0] = %q, want ensure insert", tx.execs[0].sql)
		}
		if !strings.Contains(tx.execs[1].sql, "total_anchor_at=now()") {
			t.Fatalf("exec[1] = %q, want anchor enable", tx.execs[1].sql)
		}
		if !strings.HasPrefix(tx.execs[2].sql, "UPDATE olp.installation SET budget_policy=") {
			t.Fatalf("exec[2] = %q, want installation update", tx.execs[2].sql)
		}
		encoded, ok := tx.execs[2].args[1].([]byte)
		if !ok {
			t.Fatalf("update arg[1] type = %T, want []byte", tx.execs[2].args[1])
		}
		var roundTrip authority.BudgetPolicy
		if err := json.Unmarshal(encoded, &roundTrip); err != nil {
			t.Fatalf("unmarshal encoded policy: %v", err)
		}
		if roundTrip.TotalCostLimit == nil || *roundTrip.TotalCostLimit != "100.00" {
			t.Fatalf("encoded policy total = %v, want 100.00", roundTrip.TotalCostLimit)
		}
		if tx.execs[2].args[2] != etag {
			t.Fatalf("update etag = %v, want %q", tx.execs[2].args[2], etag)
		}
	})

	t.Run("clears total limit when removing policy without inserting account", func(t *testing.T) {
		t.Parallel()
		prevTotal := "50.00"
		tx := &fakeBudgetTx{
			current: &authority.BudgetPolicy{TotalCostLimit: &prevTotal},
		}

		etag, err := SetInstallationBudget(t.Context(), tx, "inst-1", nil)
		if err != nil {
			t.Fatalf("SetInstallationBudget error: %v", err)
		}
		if etag == "" {
			t.Fatal("expected non-empty etag")
		}
		if len(tx.execs) != 2 {
			t.Fatalf("expected 2 execs (clear anchor, update), got %d: %+v", len(tx.execs), tx.execs)
		}
		if !strings.Contains(tx.execs[0].sql, "total_anchor_at=NULL") {
			t.Fatalf("exec[0] = %q, want anchor clear", tx.execs[0].sql)
		}
		if string(tx.execs[1].args[1].([]byte)) != "null" {
			t.Fatalf("encoded nil policy = %q, want null", string(tx.execs[1].args[1].([]byte)))
		}
	})

	t.Run("propagates read error without syncing or updating", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("read failed")
		tx := &fakeBudgetTx{readErr: wantErr}
		if _, err := SetInstallationBudget(t.Context(), tx, "inst-1", nil); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if len(tx.execs) != 0 {
			t.Fatalf("expected 0 execs on read error, got %d", len(tx.execs))
		}
	})

	t.Run("propagates update callback error", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("update failed")
		tx := &fakeBudgetTx{}
		_, err := SetAggregateBudget(t.Context(), tx, "organization", "org-1", nil,
			"SELECT budget_policy FROM olp.organizations WHERE id=$1",
			func([]byte, string) error { return wantErr },
		)
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}
