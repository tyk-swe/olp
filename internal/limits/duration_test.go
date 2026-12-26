package limits

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestParseBudgetDuration(t *testing.T) {
	t.Parallel()

	valid := []struct {
		raw  string
		want time.Duration
	}{
		{"1m", time.Minute},
		{"30m", 30 * time.Minute},
		{"1h", time.Hour},
		{"24h", 24 * time.Hour},
		{"10d", 10 * 24 * time.Hour},
		{"30d", 30 * 24 * time.Hour},
		{"2w", 14 * 24 * time.Hour},
		{"3650d", 3650 * 24 * time.Hour},
		{" 1h ", time.Hour},
	}
	for _, tc := range valid {
		got, ok := ParseBudgetDuration(tc.raw)
		if !ok || got != tc.want {
			t.Errorf("ParseBudgetDuration(%q) = (%v, %v), want (%v, true)", tc.raw, got, ok, tc.want)
		}
		if !ValidBudgetDuration(tc.raw) {
			t.Errorf("ValidBudgetDuration(%q) = false, want true", tc.raw)
		}
	}

	invalid := []string{
		"",
		"   ",
		"0h",
		"01d",
		"-5d",
		"+1h",
		"+01d",
		"1s",
		"1y",
		"10",
		"d",
		"3651d",
		"999999w",
	}
	for _, raw := range invalid {
		if d, ok := ParseBudgetDuration(raw); ok {
			t.Errorf("ParseBudgetDuration(%q) = (%v, true), want false", raw, d)
		}
	}
}

func TestCustomWindow(t *testing.T) {
	t.Parallel()

	anchor := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("lifetime", func(t *testing.T) {
		now := anchor.Add(400 * 24 * time.Hour)
		id, start, end := CustomWindow(anchor, 0, now)
		if id != anchor.Unix() {
			t.Fatalf("id = %d, want %d", id, anchor.Unix())
		}
		if !start.Equal(anchor) {
			t.Fatalf("start = %v, want %v", start, anchor)
		}
		if !end.Equal(LifetimeWindowEnd) {
			t.Fatalf("end = %v, want %v", end, LifetimeWindowEnd)
		}
	})

	t.Run("custom duration rolls by period", func(t *testing.T) {
		dur := 10 * 24 * time.Hour
		now := anchor.Add(25 * 24 * time.Hour)
		id, start, end := CustomWindow(anchor, dur, now)
		wantStart := anchor.Add(20 * 24 * time.Hour)
		wantEnd := anchor.Add(30 * 24 * time.Hour)
		if !start.Equal(wantStart) || !end.Equal(wantEnd) || id != wantStart.Unix() {
			t.Fatalf("got (%d, %v, %v), want (%d, %v, %v)", id, start, end, wantStart.Unix(), wantStart, wantEnd)
		}
	})
}

func TestBudgetWithTotal(t *testing.T) {
	t.Parallel()

	owner := Owner{Kind: OwnerKey, ID: uuid.NewString(), Basis: BasisCost}
	total := "50.00"
	dur := "10d"
	badDur := "0d"

	b := BudgetWithTotal(owner, nil, nil, nil, &total, &dur, "")
	if b == nil {
		t.Fatalf("expected non-nil CostBudget")
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if b.Total == nil || *b.Total != total || b.BudgetDuration == nil || *b.BudgetDuration != dur {
		t.Fatalf("unexpected total/duration: %+v", b)
	}

	invalid := BudgetWithTotal(owner, nil, nil, nil, &total, &badDur, "")
	if err := invalid.Validate(); err == nil {
		t.Fatalf("expected Validate() error for invalid budget duration %q", badDur)
	}
}
