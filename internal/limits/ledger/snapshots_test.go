package ledger

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/limits"
)

type stubRow struct {
	values []any
	err    error
}

func (r stubRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("expected %d scan destinations, got %d", len(r.values), len(dest))
	}
	for i, d := range dest {
		v := r.values[i]
		switch target := d.(type) {
		case *string:
			*target = v.(string)
		case *int64:
			*target = v.(int64)
		case *time.Time:
			*target = v.(time.Time)
		case **int64:
			if v == nil {
				*target = nil
			} else {
				n := v.(int64)
				*target = &n
			}
		case **string:
			if v == nil {
				*target = nil
			} else {
				s := v.(string)
				*target = &s
			}
		case **time.Time:
			if v == nil {
				*target = nil
			} else {
				tm := v.(time.Time)
				*target = &tm
			}
		default:
			return fmt.Errorf("unsupported destination type %T at index %d", d, i)
		}
	}
	return nil
}

func testBaseRowValues(ownerID string) ([]any, limits.Windows) {
	base := time.Date(2026, time.May, 10, 0, 0, 0, 0, time.UTC)
	w := limits.Windows{
		DailyID:      101,
		DailyStart:   base,
		DailyEnd:     base.Add(24 * time.Hour),
		WeeklyID:     202,
		WeeklyStart:  base.Add(-48 * time.Hour),
		WeeklyEnd:    base.Add(5 * 24 * time.Hour),
		MonthlyID:    303,
		MonthlyStart: time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC),
		MonthlyEnd:   time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC),
	}
	vals := []any{
		ownerID, w.DailyID, "1.25", "2.50", w.MonthlyID, "10.75", "20.50",
		int64(3), int64(4), w.WeeklyID, "5.125", "7.625",
		w.DailyStart, w.DailyEnd, w.MonthlyStart, w.MonthlyEnd, w.WeeklyStart, w.WeeklyEnd,
		nil, nil, nil, nil, nil, nil,
	}
	return vals, w
}

func TestScanPairWithTotalNullableTotals(t *testing.T) {
	t.Parallel()

	const ownerID = "11111111-1111-1111-1111-111111111111"
	totalStart := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	totalEnd := time.Date(2026, time.December, 31, 0, 0, 0, 0, time.UTC)
	reconciledAt := time.Date(2026, time.May, 10, 12, 30, 0, 0, time.UTC)

	t.Run("no total window when nullable totals are nil", func(t *testing.T) {
		t.Parallel()

		vals, wantWindows := testBaseRowValues(ownerID)
		snaps, err := scanPairWithTotal(stubRow{values: vals})
		if err != nil {
			t.Fatalf("scanPairWithTotal() unexpected error: %v", err)
		}
		if len(snaps) != 2 {
			t.Fatalf("len(snaps) = %d, want 2", len(snaps))
		}

		wantCost := limits.Snapshot{
			OwnerID:          ownerID,
			Basis:            limits.BasisCost,
			Windows:          wantWindows,
			DailyAccrued:     "1.25",
			WeeklyAccrued:    "5.125",
			MonthlyAccrued:   "10.75",
			UnpricedAttempts: 3,
		}
		wantCharge := limits.Snapshot{
			OwnerID:          ownerID,
			Basis:            limits.BasisCharge,
			Windows:          wantWindows,
			DailyAccrued:     "2.50",
			WeeklyAccrued:    "7.625",
			MonthlyAccrued:   "20.50",
			UnpricedAttempts: 4,
		}
		if snaps[0] != wantCost {
			t.Fatalf("cost snapshot = %+v, want %+v", snaps[0], wantCost)
		}
		if snaps[1] != wantCharge {
			t.Fatalf("charge snapshot = %+v, want %+v", snaps[1], wantCharge)
		}
	})

	t.Run("populated total window with non-nil total fields", func(t *testing.T) {
		t.Parallel()

		vals, wantWindows := testBaseRowValues(ownerID)
		vals[18] = int64(404)
		vals[19] = "100.50"
		vals[20] = "200.75"
		vals[21] = totalStart
		vals[22] = totalEnd
		vals[23] = reconciledAt

		wantWindows.HasTotal = true
		wantWindows.TotalID = 404
		wantWindows.TotalStart = totalStart
		wantWindows.TotalEnd = totalEnd
		wantWindows.TotalReconciledAt = reconciledAt

		snaps, err := scanPairWithTotal(stubRow{values: vals})
		if err != nil {
			t.Fatalf("scanPairWithTotal() unexpected error: %v", err)
		}
		if snaps[0].Windows != wantWindows || snaps[1].Windows != wantWindows {
			t.Fatalf("windows mismatch: cost=%+v charge=%+v want=%+v", snaps[0].Windows, snaps[1].Windows, wantWindows)
		}
		if snaps[0].TotalAccrued != "100.50" || snaps[1].TotalAccrued != "200.75" {
			t.Fatalf("total accrued = (%q, %q), want (%q, %q)", snaps[0].TotalAccrued, snaps[1].TotalAccrued, "100.50", "200.75")
		}
	})

	t.Run("total window with nil total amounts and reconciledAt defaults amounts to zero", func(t *testing.T) {
		t.Parallel()

		vals, wantWindows := testBaseRowValues(ownerID)
		vals[18] = int64(505)
		vals[21] = totalStart
		vals[22] = totalEnd

		wantWindows.HasTotal = true
		wantWindows.TotalID = 505
		wantWindows.TotalStart = totalStart
		wantWindows.TotalEnd = totalEnd

		snaps, err := scanPairWithTotal(stubRow{values: vals})
		if err != nil {
			t.Fatalf("scanPairWithTotal() unexpected error: %v", err)
		}
		if snaps[0].Windows != wantWindows || snaps[1].Windows != wantWindows {
			t.Fatalf("windows mismatch: cost=%+v charge=%+v want=%+v", snaps[0].Windows, snaps[1].Windows, wantWindows)
		}
		if snaps[0].TotalAccrued != "0" || snaps[1].TotalAccrued != "0" {
			t.Fatalf("total accrued = (%q, %q), want (\"0\", \"0\")", snaps[0].TotalAccrued, snaps[1].TotalAccrued)
		}
	})
}

func TestScanReconciledPairWithTotalCostBasis(t *testing.T) {
	t.Parallel()

	const ownerID = "22222222-2222-2222-2222-222222222222"

	tests := []struct {
		name            string
		costBasis       string
		wantCostDaily   string
		wantCostWeekly  string
		wantCostMonthly string
		wantCostTotal   string
		wantChgDaily    string
		wantChgWeekly   string
		wantChgMonthly  string
		wantChgTotal    string
	}{
		{
			name:            "cost basis assigns credits to cost snapshot and clears charge daily credit",
			costBasis:       string(limits.BasisCost),
			wantCostDaily:   "1.11",
			wantCostWeekly:  "3.33",
			wantCostMonthly: "2.22",
			wantCostTotal:   "4.44",
			wantChgDaily:    "0",
			wantChgWeekly:   "",
			wantChgMonthly:  "",
			wantChgTotal:    "",
		},
		{
			name:            "charge basis assigns credits to charge snapshot and clears cost daily credit",
			costBasis:       string(limits.BasisCharge),
			wantCostDaily:   "0",
			wantCostWeekly:  "",
			wantCostMonthly: "",
			wantCostTotal:   "",
			wantChgDaily:    "1.11",
			wantChgWeekly:   "3.33",
			wantChgMonthly:  "2.22",
			wantChgTotal:    "4.44",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			vals, wantWindows := testBaseRowValues(ownerID)
			// Trailing reconciled columns: dailyCredit, monthCredit, weeklyCredit, totalCredit, costBasis.
			vals = append(vals, "1.11", "2.22", "3.33", "4.44", tc.costBasis)

			snaps, err := scanReconciledPairWithTotal(stubRow{values: vals})
			if err != nil {
				t.Fatalf("scanReconciledPairWithTotal() unexpected error: %v", err)
			}
			if len(snaps) != 2 {
				t.Fatalf("len(snaps) = %d, want 2", len(snaps))
			}

			wantCost := limits.Snapshot{
				OwnerID:               ownerID,
				Basis:                 limits.BasisCost,
				Windows:               wantWindows,
				DailyAccrued:          "1.25",
				WeeklyAccrued:         "5.125",
				MonthlyAccrued:        "10.75",
				DailyRolloverCredit:   tc.wantCostDaily,
				WeeklyRolloverCredit:  tc.wantCostWeekly,
				MonthlyRolloverCredit: tc.wantCostMonthly,
				TotalRolloverCredit:   tc.wantCostTotal,
				UnpricedAttempts:      3,
			}
			wantCharge := limits.Snapshot{
				OwnerID:               ownerID,
				Basis:                 limits.BasisCharge,
				Windows:               wantWindows,
				DailyAccrued:          "2.50",
				WeeklyAccrued:         "7.625",
				MonthlyAccrued:        "20.50",
				DailyRolloverCredit:   tc.wantChgDaily,
				WeeklyRolloverCredit:  tc.wantChgWeekly,
				MonthlyRolloverCredit: tc.wantChgMonthly,
				TotalRolloverCredit:   tc.wantChgTotal,
				UnpricedAttempts:      4,
			}
			if snaps[0] != wantCost {
				t.Fatalf("cost snapshot = %+v, want %+v", snaps[0], wantCost)
			}
			if snaps[1] != wantCharge {
				t.Fatalf("charge snapshot = %+v, want %+v", snaps[1], wantCharge)
			}
		})
	}
}

func TestScanPairPropagatesErrNoRows(t *testing.T) {
	t.Parallel()

	scanners := []struct {
		name string
		scan func(pgx.Row) ([]limits.Snapshot, error)
	}{
		{name: "scanPairWithTotal", scan: scanPairWithTotal},
		{name: "scanReconciledPairWithTotal", scan: scanReconciledPairWithTotal},
	}

	for _, tc := range scanners {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			snaps, err := tc.scan(stubRow{err: pgx.ErrNoRows})
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("%s() error = %v, want pgx.ErrNoRows", tc.name, err)
			}
			if err != pgx.ErrNoRows {
				t.Fatalf("%s() wrapped pgx.ErrNoRows: %v", tc.name, err)
			}
			if snaps != nil {
				t.Fatalf("%s() snaps = %+v, want nil", tc.name, snaps)
			}
		})
	}
}

func TestScanPairValidationErrors(t *testing.T) {
	t.Parallel()

	t.Run("scanPairWithTotal rejects invalid owner UUID", func(t *testing.T) {
		t.Parallel()

		vals, _ := testBaseRowValues("not-a-uuid")
		snaps, err := scanPairWithTotal(stubRow{values: vals})
		if err == nil {
			t.Fatal("scanPairWithTotal() error = nil, want validation error")
		}
		if snaps != nil {
			t.Fatalf("scanPairWithTotal() snaps = %+v, want nil", snaps)
		}
	})

	t.Run("scanReconciledPairWithTotal rejects invalid rollover credit", func(t *testing.T) {
		t.Parallel()

		vals, _ := testBaseRowValues("33333333-3333-3333-3333-333333333333")
		vals = append(vals, "-1.00", "0", "0", "0", string(limits.BasisCost))
		snaps, err := scanReconciledPairWithTotal(stubRow{values: vals})
		if err == nil {
			t.Fatal("scanReconciledPairWithTotal() error = nil, want validation error")
		}
		if snaps != nil {
			t.Fatalf("scanReconciledPairWithTotal() snaps = %+v, want nil", snaps)
		}
	})
}
