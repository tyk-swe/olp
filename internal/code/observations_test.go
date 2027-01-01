package code_test

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
)

var allowanceObserved = time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)

func TestMergePreservesUnitEvidenceAndValues(t *testing.T) {
	later := allowanceObserved.Add(time.Hour)
	current := code.Allowance{
		Windows:    []code.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: code.AllowanceUnitPercent, Evidence: code.AllowanceEvidencePassive, UsedPercent: 20, RemainingPercent: 80, ObservedAt: allowanceObserved}},
		ObservedAt: allowanceObserved,
	}
	incoming := code.Allowance{
		Windows: []code.AllowanceWindow{
			{LimitID: "codex", Window: "primary", Unit: "percent", Evidence: "active", UsedPercent: 30, RemainingPercent: 70, ObservedAt: later},
			{LimitID: "plan", Window: "monthly", Unit: "cents", Evidence: "active", UsedValue: new(float64(120)), RemainingValue: new(float64(880)), ObservedAt: later},
		},
		ObservedAt: later,
	}
	merged := current.Merge(incoming)
	if err := merged.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(merged.Windows) != 3 {
		t.Fatalf("windows = %+v", merged.Windows)
	}
	passive, percent, cents := merged.Windows[0], merged.Windows[1], merged.Windows[2]
	if passive.Evidence != "passive" || passive.RemainingPercent != 80 {
		t.Fatalf("passive window lost: %+v", passive)
	}
	if percent.LimitID != "codex" || percent.Unit != "percent" || percent.Evidence != "active" || percent.RemainingPercent != 70 {
		t.Fatalf("newer percent window not kept: %+v", percent)
	}
	if cents.Unit != "cents" || cents.Evidence != "active" || cents.UsedValue == nil || *cents.UsedValue != 120 || cents.RemainingValue == nil || *cents.RemainingValue != 880 {
		t.Fatalf("vendor values lost in merge: %+v", cents)
	}
}

func TestHealthObservationValidationDeactivated(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	retry := now.Add(time.Minute)
	if err := (code.HealthObservation{Status: "deactivated", ObservedAt: now}).Validate(); err != nil {
		t.Fatalf("Validate(deactivated) = %v, want nil", err)
	}
	if err := (code.HealthObservation{Status: "deactivated", ObservedAt: now, RetryAt: &retry}).Validate(); err == nil {
		t.Fatal("Validate(deactivated with RetryAt) = nil, want error")
	}
}
