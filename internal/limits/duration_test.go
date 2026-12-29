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
