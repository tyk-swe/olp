package ledger

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/limits"
)

var placeholderPattern = regexp.MustCompile(`\$(\d+)`)

func sqlPlaceholders(query string) []int {
	matches := placeholderPattern.FindAllStringSubmatch(query, -1)
	seen := make(map[int]struct{}, len(matches))
	for _, m := range matches {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			panic(err)
		}
		seen[n] = struct{}{}
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// finalSelectColumns splits the top-level comma-separated projection list from
// the final SELECT ... FROM clause of a CTE query.
func finalSelectColumns(t *testing.T, query string) []string {
	t.Helper()
	// Find the top-level SELECT after all CTE definitions by tracking parenthesis depth.
	depth := 0
	selectIdx := -1
	fromIdx := -1
	for i := range len(query) {
		switch query[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth != 0 {
			continue
		}
		if selectIdx == -1 && strings.HasPrefix(query[i:], "SELECT ") {
			selectIdx = i + len("SELECT ")
		} else if selectIdx != -1 && strings.HasPrefix(query[i:], "FROM ") {
			fromIdx = i
			break
		}
	}
	if selectIdx == -1 || fromIdx == -1 || fromIdx <= selectIdx {
		t.Fatalf("could not locate top-level SELECT ... FROM in query:\n%s", query)
	}
	projection := query[selectIdx:fromIdx]
	var cols []string
	start := 0
	depth = 0
	for i := range len(projection) {
		switch projection[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				cols = append(cols, strings.TrimSpace(projection[start:i]))
				start = i + 1
			}
		}
	}
	cols = append(cols, strings.TrimSpace(projection[start:]))
	return cols
}

func TestCostDeltaSQLParity(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		kind      limits.OwnerKind
		storage   storage
		withTotal bool
	}{
		{name: "key", kind: limits.OwnerKey, storage: keyWindows, withTotal: true},
		{name: "group", kind: limits.OwnerGroup, storage: groupWindows, withTotal: true},
		{name: "end_user", kind: limits.OwnerEndUser, storage: endUserWindows, withTotal: true},
		{name: "aggregate", kind: limits.OwnerAggregate, storage: aggregateWindows, withTotal: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			query, ok := deltaSQL[tc.kind]
			if !ok {
				t.Fatalf("missing deltaSQL entry for %s", tc.kind)
			}

			wantPlaceholders := []int{1, 2, 3, 4, 5, 6}
			if got := sqlPlaceholders(query); !slices.Equal(got, wantPlaceholders) {
				t.Errorf("placeholders = %v, want %v", got, wantPlaceholders)
			}

			for _, want := range []string{
				"WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($6::timestamptz)),",
				fmt.Sprintf("INSERT INTO %s (%s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)", tc.storage.table, tc.storage.column),
				fmt.Sprintf("ON CONFLICT (%s,window_kind,window_id) DO UPDATE SET", tc.storage.column),
				fmt.Sprintf("accrued=%s.accrued+EXCLUDED.accrued,", tc.storage.table),
				fmt.Sprintf("RETURNING %s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts", tc.storage.column),
				fmt.Sprintf("FROM applied GROUP BY %s", tc.storage.column),
			} {
				if !strings.Contains(query, want) {
					t.Errorf("query missing expected fragment %q", want)
				}
			}

			cols := finalSelectColumns(t, query)
			if tc.withTotal {
				if len(cols) != 24 {
					t.Fatalf("SELECT column count = %d, want 24", len(cols))
				}
				if cols[23] != "NULL::timestamptz" {
					t.Errorf("column 24 = %q, want NULL::timestamptz", cols[23])
				}
				for _, want := range []string{
					"total_meta AS MATERIALIZED (",
					"CASE WHEN before_reset THEN 0 ELSE accrued END,",
					"FROM deltas CROSS JOIN total_meta",
					"SELECT 'total'::text,total_id,CASE WHEN $6 >= total_start THEN $2::text::numeric ELSE 0 END",
					"olp.custom_budget_window(",
					"$6::timestamptz",
				} {
					if !strings.Contains(query, want) {
						t.Errorf("total-capable delta query missing %q", want)
					}
				}
				if strings.Contains(query, "statement_timestamp()") {
					t.Error("delta query must not use statement_timestamp()")
				}
			} else {
				if len(cols) != 18 {
					t.Fatalf("SELECT column count = %d, want 18", len(cols))
				}
				for _, forbid := range []string{
					"total_meta",
					"before_reset",
					"window_kind='total'",
					"NULL::timestamptz",
					"statement_timestamp()",
				} {
					if strings.Contains(query, forbid) {
						t.Errorf("standard delta query must not contain %q", forbid)
					}
				}
			}

			if cols[0] != tc.storage.column+"::text" {
				t.Errorf("column 1 = %q, want %q", cols[0], tc.storage.column+"::text")
			}
		})
	}
}

func TestReconcileCostWindowsSQLParity(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		query     string
		storage   storage
		scoped    bool
		withTotal bool
	}{
		{name: "keys_all", query: reconciliationSnapshotsSQL, storage: keyWindows, scoped: false, withTotal: true},
		{name: "keys_scoped", query: reconciliationKeySnapshotSQL, storage: keyWindows, scoped: true, withTotal: true},
		{name: "groups_all", query: reconciliationGroupSnapshotsSQL, storage: groupWindows, scoped: false, withTotal: true},
		{name: "groups_scoped", query: reconciliationGroupSnapshotSQL, storage: groupWindows, scoped: true, withTotal: true},
		{name: "aggregates_scoped", query: aggregateSnapshotsSQL, storage: aggregateWindows, scoped: true, withTotal: true},
		{name: "end_users_scoped", query: endUserSnapshotsSQL, storage: endUserWindows, scoped: true, withTotal: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			wantPlaceholders := []int{1}
			if tc.scoped {
				wantPlaceholders = []int{1, 2}
			}
			if got := sqlPlaceholders(tc.query); !slices.Equal(got, wantPlaceholders) {
				t.Errorf("placeholders = %v, want %v", got, wantPlaceholders)
			}

			for _, want := range []string{
				"WITH budget_calendar AS MATERIALIZED (SELECT * FROM olp.budget_windows($1::timestamptz)),",
				fmt.Sprintf("DELETE FROM %s", tc.storage.table),
				fmt.Sprintf("INSERT INTO %s (%s,window_kind,window_id,accrued,unpriced_attempts,charged,uncharged_attempts)", tc.storage.table, tc.storage.column),
				fmt.Sprintf("ON CONFLICT (%s,window_kind,window_id) DO UPDATE SET", tc.storage.column),
				fmt.Sprintf("accrued=GREATEST(%s.accrued,EXCLUDED.accrued),", tc.storage.table),
				fmt.Sprintf("ORDER BY r.%s", tc.storage.column),
			} {
				if !strings.Contains(tc.query, want) {
					t.Errorf("query missing expected fragment %q", want)
				}
			}

			scopeFragment := fmt.Sprintf("($2::uuid IS NULL OR %s=$2::uuid) AND ", tc.storage.column)
			if tc.scoped != strings.Contains(tc.query, scopeFragment) {
				t.Errorf("scoped=%v mismatch for prune scope fragment %q", tc.scoped, scopeFragment)
			}

			cols := finalSelectColumns(t, tc.query)
			if tc.withTotal {
				if len(cols) != 29 {
					t.Fatalf("SELECT column count = %d, want 29", len(cols))
				}
				if cols[23] != "statement_timestamp()" {
					t.Errorf("column 24 = %q, want statement_timestamp()", cols[23])
				}
				for _, want := range []string{
					"prev_calendar AS MATERIALIZED (",
					"rollover_calc AS (",
					"rollover_saved AS (",
					"pruned_rollovers AS (",
					"GREATEST((SELECT daily_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz))",
					"GREATEST((SELECT monthly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz))",
					"GREATEST((SELECT weekly_start FROM budget_calendar), COALESCE(a.spend_reset_at, '-infinity'::timestamptz))",
					"a.has_total AND u.observed_at >= a.total_start AND u.observed_at < a.total_end",
					"SELECT t.id,'total',t.total_id,",
					"FROM totals t LEFT JOIN rollover_calc rc ON rc.id=t.id WHERE t.has_total",
					fmt.Sprintf("FROM reconciled r JOIN accounts a ON a.id=r.%s LEFT JOIN rollover_calc rc ON rc.id=r.%s GROUP BY r.%s, a.total_start, a.total_end, a.rollover_cfg, rc.daily_credit, rc.monthly_credit, rc.weekly_credit, rc.total_credit ORDER BY r.%s", tc.storage.column, tc.storage.column, tc.storage.column, tc.storage.column),
					"olp.custom_budget_window(",
				} {
					if !strings.Contains(tc.query, want) {
						t.Errorf("total-capable reconciliation query missing %q", want)
					}
				}
				if strings.Contains(tc.query, "NULL::timestamptz") {
					t.Error("reconciliation query must not use NULL::timestamptz for column 24")
				}
			} else {
				if len(cols) != 22 {
					t.Fatalf("SELECT column count = %d, want 22", len(cols))
				}
				for _, forbid := range []string{
					"spend_reset_at",
					"window_kind='total'",
					"statement_timestamp()",
					"total_accrued",
					"total_charged",
				} {
					if strings.Contains(tc.query, forbid) {
						t.Errorf("standard reconciliation query must not contain %q", forbid)
					}
				}
				wantFrom := fmt.Sprintf("FROM reconciled r JOIN accounts a ON a.id=r.%s LEFT JOIN rollover_calc rc ON rc.id=r.%s GROUP BY r.%s, a.rollover_cfg, rc.daily_credit, rc.monthly_credit, rc.weekly_credit ORDER BY r.%s", tc.storage.column, tc.storage.column, tc.storage.column, tc.storage.column)
				if !strings.Contains(tc.query, wantFrom) {
					t.Errorf("standard reconciliation query missing %q", wantFrom)
				}
			}

			if cols[0] != "r."+tc.storage.column+"::text" {
				t.Errorf("column 1 = %q, want %q", cols[0], "r."+tc.storage.column+"::text")
			}
		})
	}
}

func TestReconcileBuilderBranchMatrix(t *testing.T) {
	t.Parallel()

	storages := []struct {
		name    string
		storage storage
	}{
		{"key", keyWindows},
		{"group", groupWindows},
		{"end_user", endUserWindows},
		{"aggregate", aggregateWindows},
	}

	const stubHead = "accounts AS (SELECT NULL::uuid AS id), usage AS (SELECT NULL::uuid AS id, now() AS observed_at, 0::numeric AS cost, 0::numeric AS charge, 0::bigint AS unpriced_attempts, 0::bigint AS uncharged_attempts)"

	for _, st := range storages {
		for _, scoped := range []bool{false, true} {
			for _, withTotal := range []bool{false, true} {
				name := fmt.Sprintf("%s/scoped=%t/withTotal=%t", st.name, scoped, withTotal)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					query := reconcileCostWindowsSQL(st.storage, scoped, withTotal, stubHead)

					wantPlaceholders := []int{1}
					if scoped {
						wantPlaceholders = []int{1, 2}
					}
					if got := sqlPlaceholders(query); !slices.Equal(got, wantPlaceholders) {
						t.Errorf("placeholders = %v, want %v", got, wantPlaceholders)
					}

					cols := finalSelectColumns(t, query)
					wantCols := 22
					if withTotal {
						wantCols = 29
					}
					if len(cols) != wantCols {
						t.Errorf("SELECT column count = %d, want %d", len(cols), wantCols)
					}

					totalPrune := fmt.Sprintf("a.id=%s.%s AND (NOT a.has_total OR %s.window_id < a.total_id)", st.storage.table, st.storage.column, st.storage.table)
					if withTotal != strings.Contains(query, totalPrune) {
						t.Errorf("withTotal=%t mismatch for total prune clause %q", withTotal, totalPrune)
					}
				})
			}
		}
	}
}

func TestCustomWindowLateralHelpers(t *testing.T) {
	t.Parallel()

	keyDelta := keyCustomWindowFromSQL("$6")
	keyReconcile := keyCustomWindowFromSQL("$1")
	if strings.ReplaceAll(keyDelta, "$6", "$1") != keyReconcile {
		t.Fatalf("keyCustomWindowFromSQL differs beyond timestamp placeholder:\ndelta:\n%s\nreconcile:\n%s", keyDelta, keyReconcile)
	}
	if !strings.Contains(keyCostDeltaSQL, keyDelta) {
		t.Error("keyCostDeltaSQL does not embed keyCustomWindowFromSQL($6)")
	}
	if !strings.Contains(reconciliationSnapshotsSQL, keyReconcile) {
		t.Error("reconciliationSnapshotsSQL does not embed keyCustomWindowFromSQL($1)")
	}

	aggDelta := aggregateCustomWindowFromSQL("$6")
	aggReconcile := aggregateCustomWindowFromSQL("$1")
	if strings.ReplaceAll(aggDelta, "$6", "$1") != aggReconcile {
		t.Fatalf("aggregateCustomWindowFromSQL differs beyond timestamp placeholder:\ndelta:\n%s\nreconcile:\n%s", aggDelta, aggReconcile)
	}
	if !strings.Contains(aggregateCostDeltaSQL, aggDelta) {
		t.Error("aggregateCostDeltaSQL does not embed aggregateCustomWindowFromSQL($6)")
	}
	if !strings.Contains(aggregateSnapshotsSQL, aggReconcile) {
		t.Error("aggregateSnapshotsSQL does not embed aggregateCustomWindowFromSQL($1)")
	}
	for _, want := range []string{"olp.installation", "olp.organizations", "olp.projects", "attribution_budgets", "total_anchor_at"} {
		if !strings.Contains(aggReconcile, want) {
			t.Errorf("aggregateCustomWindowFromSQL missing %q", want)
		}
	}

	groupDelta := groupCustomWindowFromSQL("$6")
	groupReconcile := groupCustomWindowFromSQL("$1")
	if strings.ReplaceAll(groupDelta, "$6", "$1") != groupReconcile {
		t.Fatalf("groupCustomWindowFromSQL differs beyond timestamp placeholder:\ndelta:\n%s\nreconcile:\n%s", groupDelta, groupReconcile)
	}
	if !strings.Contains(groupCostDeltaSQL, groupDelta) {
		t.Error("groupCostDeltaSQL does not embed groupCustomWindowFromSQL($6)")
	}
	if !strings.Contains(reconciliationGroupSnapshotsSQL, groupReconcile) {
		t.Error("reconciliationGroupSnapshotsSQL does not embed groupCustomWindowFromSQL($1)")
	}

	euDelta := endUserCustomWindowFromSQL("$6")
	euReconcile := endUserCustomWindowFromSQL("$1")
	if strings.ReplaceAll(euDelta, "$6", "$1") != euReconcile {
		t.Fatalf("endUserCustomWindowFromSQL differs beyond timestamp placeholder:\ndelta:\n%s\nreconcile:\n%s", euDelta, euReconcile)
	}
	if !strings.Contains(endUserCostDeltaSQL, euDelta) {
		t.Error("endUserCostDeltaSQL does not embed endUserCustomWindowFromSQL($6)")
	}
	if !strings.Contains(endUserSnapshotsSQL, euReconcile) {
		t.Error("endUserSnapshotsSQL does not embed endUserCustomWindowFromSQL($1)")
	}
}
