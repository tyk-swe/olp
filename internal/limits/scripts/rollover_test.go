package scripts

import (
	"slices"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
)

func TestReconcileCostSnapshotPassesRolloverCredits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	snap := limits.Snapshot{
		OwnerID: owner,
		Basis:   limits.BasisCost,
		Windows: limits.Windows{
			DailyID:      20619,
			WeeklyID:     2945,
			MonthlyID:    202606,
			DailyStart:   now.Truncate(24 * time.Hour),
			DailyEnd:     now.Truncate(24 * time.Hour).Add(24 * time.Hour),
			WeeklyStart:  now.Truncate(24 * time.Hour),
			WeeklyEnd:    now.Truncate(24 * time.Hour).Add(7 * 24 * time.Hour),
			MonthlyStart: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			MonthlyEnd:   time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
			HasTotal:     true,
			TotalID:      3,
			TotalStart:   now.Add(-24 * time.Hour),
			TotalEnd:     now.Add(6 * 24 * time.Hour),
		},
		DailyAccrued:          "1.25",
		WeeklyAccrued:         "4.50",
		MonthlyAccrued:        "12.00",
		TotalAccrued:          "2.00",
		DailyRolloverCredit:   "0.75",
		WeeklyRolloverCredit:  "1.50",
		MonthlyRolloverCredit: "5.00",
		TotalRolloverCredit:   "0.25",
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("expected valid snapshot, got %v", err)
	}

	client := &scripted{answer: func([]string) (any, error) { return []any{int64(1), int64(1), "ok", int64(1), int64(1)}, nil }}
	runner, err := NewRunner(client, "olp:test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.InstallSnapshot(t.Context(), snap, nil); err != nil {
		t.Fatalf("InstallSnapshot failed: %v", err)
	}
	cmds := client.commands()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 command, got %d", len(cmds))
	}
	// Verify rollover credits (daily, monthly, weekly, total) are appended at the tail of ARGV.
	gotTail := cmds[0][len(cmds[0])-4:]
	wantTail := []string{"0.75", "5.00", "1.50", "0.25"}
	if !slices.Equal(gotTail, wantTail) {
		t.Fatalf("reconcile_cost ARGV tail = %v, want %v", gotTail, wantTail)
	}
}

func TestSnapshotRejectsNegativeRolloverCredit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	snap := limits.Snapshot{
		OwnerID: owner,
		Basis:   limits.BasisCost,
		Windows: limits.Windows{
			DailyID:      1,
			WeeklyID:     1,
			MonthlyID:    1,
			DailyStart:   now,
			DailyEnd:     now.Add(24 * time.Hour),
			WeeklyStart:  now,
			WeeklyEnd:    now.Add(7 * 24 * time.Hour),
			MonthlyStart: now,
			MonthlyEnd:   now.Add(30 * 24 * time.Hour),
		},
		DailyAccrued:        "0",
		WeeklyAccrued:       "0",
		MonthlyAccrued:      "0",
		DailyRolloverCredit: "-0.01",
	}
	if err := snap.Validate(); err == nil {
		t.Fatal("expected error for negative rollover credit")
	}
}
