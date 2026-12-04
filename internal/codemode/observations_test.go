package codemode_test

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
)

var allowanceObserved = time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)

func floatPtr(value float64) *float64 { return &value }

func TestWidenedWindowNamesAndNonPercentValuesValidate(t *testing.T) {
	for _, name := range []string{"primary", "secondary", "five_hour", "weekly", "monthly"} {
		window := codemode.AllowanceWindow{LimitID: "plan", Window: name, Unit: "count", Evidence: "active", UsedValue: floatPtr(40), RemainingValue: floatPtr(60), ObservedAt: allowanceObserved}
		if err := window.Validate(); err != nil {
			t.Fatalf("window %s rejected: %v", name, err)
		}
	}
	unknown := codemode.AllowanceWindow{LimitID: "plan", Window: "monthly", Unit: codemode.AllowanceUnitCents, Evidence: codemode.AllowanceEvidenceActive, ObservedAt: allowanceObserved}
	if err := unknown.Validate(); err != nil {
		t.Fatalf("value-less non-percent window rejected: %v", err)
	}
}

func TestAllowanceWindowRejectsMissingOrUnknownUnitEvidenceNameAndMixedValues(t *testing.T) {
	base := codemode.AllowanceWindow{LimitID: "codex", Window: "primary", Unit: "percent", Evidence: "passive", UsedPercent: 10, RemainingPercent: 90, ObservedAt: allowanceObserved}
	cases := map[string]codemode.AllowanceWindow{
		"missing unit":             {LimitID: base.LimitID, Window: base.Window, Evidence: base.Evidence, UsedPercent: 10, RemainingPercent: 90, ObservedAt: base.ObservedAt},
		"missing evidence":         {LimitID: base.LimitID, Window: base.Window, Unit: base.Unit, UsedPercent: 10, RemainingPercent: 90, ObservedAt: base.ObservedAt},
		"unknown unit":             {LimitID: base.LimitID, Window: base.Window, Unit: "tokens", Evidence: base.Evidence, UsedPercent: 10, RemainingPercent: 90, ObservedAt: base.ObservedAt},
		"unknown evidence":         {LimitID: base.LimitID, Window: base.Window, Unit: base.Unit, Evidence: "guessed", UsedPercent: 10, RemainingPercent: 90, ObservedAt: base.ObservedAt},
		"unknown window":           {LimitID: base.LimitID, Window: "daily", Unit: base.Unit, Evidence: base.Evidence, UsedPercent: 10, RemainingPercent: 90, ObservedAt: base.ObservedAt},
		"percent with value":       {LimitID: base.LimitID, Window: base.Window, Unit: base.Unit, Evidence: base.Evidence, UsedPercent: 10, RemainingPercent: 90, RemainingValue: floatPtr(9), ObservedAt: base.ObservedAt},
		"negative remaining":       {LimitID: base.LimitID, Window: "monthly", Unit: "cents", Evidence: "active", RemainingValue: floatPtr(-1), ObservedAt: base.ObservedAt},
		"broken percent pair":      {LimitID: base.LimitID, Window: base.Window, Unit: base.Unit, Evidence: base.Evidence, UsedPercent: 10, RemainingPercent: 50, ObservedAt: base.ObservedAt},
		"non-percent with percent": {LimitID: base.LimitID, Window: "monthly", Unit: "count", Evidence: "active", UsedPercent: 10, RemainingPercent: 90, RemainingValue: floatPtr(9), ObservedAt: base.ObservedAt},
	}
	for name, window := range cases {
		if err := window.Validate(); err == nil {
			t.Fatalf("%s accepted: %+v", name, window)
		}
	}
}

func TestMergePreservesUnitEvidenceAndValues(t *testing.T) {
	later := allowanceObserved.Add(time.Hour)
	current := codemode.Allowance{
		Windows:    []codemode.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: codemode.AllowanceUnitPercent, Evidence: codemode.AllowanceEvidencePassive, UsedPercent: 20, RemainingPercent: 80, ObservedAt: allowanceObserved}},
		ObservedAt: allowanceObserved,
	}
	incoming := codemode.Allowance{
		Windows: []codemode.AllowanceWindow{
			{LimitID: "codex", Window: "primary", Unit: "percent", Evidence: "active", UsedPercent: 30, RemainingPercent: 70, ObservedAt: later},
			{LimitID: "plan", Window: "monthly", Unit: "cents", Evidence: "active", UsedValue: floatPtr(120), RemainingValue: floatPtr(880), ObservedAt: later},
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

func TestStaleIncomingWindowDoesNotReplaceNewerEvidence(t *testing.T) {
	current := codemode.Allowance{
		Windows:    []codemode.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: "percent", Evidence: "active", UsedPercent: 30, RemainingPercent: 70, ObservedAt: allowanceObserved}},
		ObservedAt: allowanceObserved,
	}
	stale := codemode.Allowance{
		Windows:    []codemode.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: "percent", Evidence: "active", UsedPercent: 90, RemainingPercent: 10, ObservedAt: allowanceObserved.Add(-time.Hour)}},
		ObservedAt: allowanceObserved.Add(-time.Hour),
	}
	merged := current.Merge(stale)
	window := merged.Windows[0]
	if window.RemainingPercent != 70 || window.Evidence != "active" {
		t.Fatalf("stale observation won: %+v", window)
	}
}

func TestMergeKeepsPassiveEvidenceWhenAnActiveReadUpdatesTheSameWindow(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	passive := codemode.Allowance{ObservedAt: now, Windows: []codemode.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: codemode.AllowanceUnitPercent, Evidence: codemode.AllowanceEvidencePassive, UsedPercent: 20, RemainingPercent: 80, ObservedAt: now, ResetsAt: &reset}}}
	active := codemode.Allowance{ObservedAt: now.Add(time.Minute), Windows: []codemode.AllowanceWindow{{LimitID: "codex", Window: "primary", Unit: codemode.AllowanceUnitPercent, Evidence: codemode.AllowanceEvidenceActive, UsedPercent: 100, RemainingPercent: 0, ObservedAt: now.Add(time.Minute), ResetsAt: &reset}}}
	merged := passive.Merge(active)
	if err := merged.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(merged.Windows) != 2 || merged.Windows[0].RemainingPercent != 80 {
		t.Fatalf("active read overwrote passive evidence: %+v", merged)
	}
}
