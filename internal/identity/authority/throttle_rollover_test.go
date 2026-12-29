package authority

import (
	"testing"
)

func TestThrottleModeValidation(t *testing.T) {
	t.Parallel()

	t.Run("accepts throttle with base rate limits and throttle_percent", func(t *testing.T) {
		t.Parallel()
		lim, err := (AdmissionLimits{
			RequestsPerMinute: new(int64(100)),
			TokensPerMinute:   new(int64(10000)),
			DailyCostLimit:    new("5.00"),
			EnforcementMode:   "throttle",
			ThrottlePercent:   new(25),
		}).Normalized()
		if err != nil {
			t.Fatalf("expected valid throttle limits, got %v", err)
		}
		if !lim.IsThrottle() || lim.EffectiveEnforcementMode() != "throttle" {
			t.Fatalf("expected throttle mode, got %+v", lim)
		}
		if lim.ThrottlePercent == nil || *lim.ThrottlePercent != 25 {
			t.Fatalf("expected throttle_percent=25, got %v", lim.ThrottlePercent)
		}
	})

	t.Run("accepts throttle with fallback RPM/TPM when base rate limits absent", func(t *testing.T) {
		t.Parallel()
		lim, err := (AdmissionLimits{
			DailyCostLimit:            new("10"),
			EnforcementMode:           "throttle",
			ThrottlePercent:           new(10),
			ThrottleRequestsPerMinute: new(int64(5)),
			ThrottleTokensPerMinute:   new(int64(500)),
		}).Normalized()
		if err != nil {
			t.Fatalf("expected valid fallback throttle limits, got %v", err)
		}
		if lim.ThrottleRequestsPerMinute == nil || *lim.ThrottleRequestsPerMinute != 5 {
			t.Fatalf("unexpected fallback rpm: %v", lim.ThrottleRequestsPerMinute)
		}
		if lim.ThrottleTokensPerMinute == nil || *lim.ThrottleTokensPerMinute != 500 {
			t.Fatalf("unexpected fallback tpm: %v", lim.ThrottleTokensPerMinute)
		}
	})

	t.Run("rejects throttle without throttle_percent", func(t *testing.T) {
		t.Parallel()
		_, err := (AdmissionLimits{
			RequestsPerMinute: new(int64(10)),
			DailyCostLimit:    new("5"),
			EnforcementMode:   "throttle",
		}).Normalized()
		if err == nil {
			t.Fatal("expected error when throttle_percent is missing")
		}
	})

	t.Run("rejects throttle_percent out of 1..99 range", func(t *testing.T) {
		t.Parallel()
		for _, pct := range []int{0, -1, 100, 150} {
			_, err := (AdmissionLimits{
				RequestsPerMinute: new(int64(10)),
				DailyCostLimit:    new("5"),
				EnforcementMode:   "throttle",
				ThrottlePercent:   new(pct),
			}).Normalized()
			if err == nil {
				t.Fatalf("expected error for throttle_percent=%d", pct)
			}
		}
	})

	t.Run("rejects throttle when neither base nor fallback rate limits exist", func(t *testing.T) {
		t.Parallel()
		_, err := (AdmissionLimits{
			DailyCostLimit:  new("5"),
			EnforcementMode: "throttle",
			ThrottlePercent: new(20),
		}).Normalized()
		if err == nil {
			t.Fatal("expected error when throttle boundary has no base or fallback rate limits")
		}
	})

	t.Run("rejects throttle fields on non-throttle enforcement modes", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"", "hard", "soft"} {
			_, err := (AdmissionLimits{
				RequestsPerMinute: new(int64(10)),
				DailyCostLimit:    new("5"),
				EnforcementMode:   mode,
				ThrottlePercent:   new(20),
			}).Normalized()
			if err == nil {
				t.Fatalf("expected error for throttle_percent on mode %q", mode)
			}
			_, err = (AdmissionLimits{
				RequestsPerMinute:         new(int64(10)),
				DailyCostLimit:            new("5"),
				EnforcementMode:           mode,
				ThrottleRequestsPerMinute: new(int64(2)),
			}).Normalized()
			if err == nil {
				t.Fatalf("expected error for throttle_requests_per_minute on mode %q", mode)
			}
		}
	})

	t.Run("aggregate budget requires fallback rate limit for throttle mode", func(t *testing.T) {
		t.Parallel()
		if _, err := (&BudgetPolicy{
			DailyCostLimit:  new("10"),
			EnforcementMode: "throttle",
			ThrottlePercent: new(25),
		}).Normalized(); err == nil {
			t.Fatal("expected error for aggregate budget in throttle mode without fallback RPM/TPM")
		}

		agg, err := (&BudgetPolicy{
			DailyCostLimit:            new("10"),
			EnforcementMode:           "throttle",
			ThrottlePercent:           new(25),
			ThrottleRequestsPerMinute: new(int64(5)),
		}).Normalized()
		if err != nil {
			t.Fatalf("expected valid aggregate throttle budget, got %v", err)
		}
		if !agg.IsThrottle() {
			t.Fatalf("expected IsThrottle() true, got %+v", agg)
		}
	})
}

func TestLedgerRolloverValidation(t *testing.T) {
	t.Parallel()

	t.Run("accepts rollover on recurring daily/weekly/monthly/custom-duration budgets", func(t *testing.T) {
		t.Parallel()
		cases := []AdmissionLimits{
			{DailyCostLimit: new("10"), RolloverOverspend: true, RolloverUnusedCap: new("2.5")},
			{WeeklyCostLimit: new("50"), RolloverOverspend: true},
			{MonthlyCostLimit: new("200"), RolloverUnusedCap: new("0")},
			{TotalCostLimit: new("25"), BudgetDuration: new("7d"), RolloverOverspend: true, RolloverUnusedCap: new("5")},
		}
		for i, tc := range cases {
			got, err := tc.Normalized()
			if err != nil {
				t.Fatalf("case %d: unexpected error: %v", i, err)
			}
			if !got.RolloverOverspend && got.RolloverUnusedCap == nil {
				t.Fatalf("case %d: expected rollover fields preserved", i)
			}
		}
	})

	t.Run("rejects rollover on lifetime-only budgets without budget_duration", func(t *testing.T) {
		t.Parallel()
		if _, err := (AdmissionLimits{
			TotalCostLimit:    new("100"),
			RolloverOverspend: true,
		}).Normalized(); err == nil {
			t.Fatal("expected error for rollover_overspend on lifetime-only budget")
		}
		if _, err := (AdmissionLimits{
			TotalCostLimit:    new("100"),
			RolloverUnusedCap: new("10"),
		}).Normalized(); err == nil {
			t.Fatal("expected error for rollover_unused_cap on lifetime-only budget")
		}
	})

	t.Run("rejects negative rollover_unused_cap", func(t *testing.T) {
		t.Parallel()
		if _, err := (AdmissionLimits{
			DailyCostLimit:    new("10"),
			RolloverUnusedCap: new("-1"),
		}).Normalized(); err == nil {
			t.Fatal("expected error for negative rollover_unused_cap")
		}
	})

	t.Run("aggregate budget supports rollover fields", func(t *testing.T) {
		t.Parallel()
		agg, err := (&BudgetPolicy{
			MonthlyCostLimit:  new("100"),
			RolloverOverspend: true,
			RolloverUnusedCap: new("15.25"),
		}).Normalized()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !agg.RolloverOverspend || agg.RolloverUnusedCap == nil || *agg.RolloverUnusedCap != "15.25" {
			t.Fatalf("unexpected aggregate rollover fields: %+v", agg)
		}
	})

	t.Run("existing policies without new fields default to hard mode and no rollover", func(t *testing.T) {
		t.Parallel()
		lim, err := (AdmissionLimits{DailyCostLimit: new("10")}).Normalized()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lim.EffectiveEnforcementMode() != "hard" || lim.IsThrottle() || lim.IsSoft() {
			t.Fatalf("expected hard default, got %+v", lim)
		}
		if lim.RolloverOverspend || lim.RolloverUnusedCap != nil {
			t.Fatalf("expected zero-reset default, got %+v", lim)
		}
	})
}

func TestThrottleTemplateBindingAndBoundaryPropagation(t *testing.T) {
	t.Parallel()
	templates := LimitTemplates{
		"throttled-tier": {
			RequestsPerMinute:         new(int64(100)),
			TokensPerMinute:           new(int64(20000)),
			DailyCostLimit:            new("10"),
			EnforcementMode:           "throttle",
			ThrottlePercent:           new(20),
			ThrottleRequestsPerMinute: new(int64(5)),
			RolloverOverspend:         true,
			RolloverUnusedCap:         new("3"),
		},
	}
	a := Authority{
		ID:        "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607",
		LookupID:  "key_lookup",
		ProjectID: new("0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608"),
		Policy: KeyPolicy{
			LimitTemplate: new("throttled-tier"),
		},
	}
	if err := a.BindLimitTemplates(templates); err != nil {
		t.Fatalf("BindLimitTemplates failed: %v", err)
	}
	if !a.Policy.AdmissionLimits().IsThrottle() || a.Policy.ThrottlePercent == nil || *a.Policy.ThrottlePercent != 20 {
		t.Fatalf("template throttle policy not bound: %+v", a.Policy)
	}
	if !a.Policy.RolloverOverspend || a.Policy.RolloverUnusedCap == nil || *a.Policy.RolloverUnusedCap != "3" {
		t.Fatalf("template rollover policy not bound: %+v", a.Policy)
	}
	dims := a.LimitsFor("")
	b := dims.Boundary(Key)
	if b.EnforcementMode != "throttle" || b.ThrottlePercent != 20 || b.ThrottleRequestsPerMinute == nil || *b.ThrottleRequestsPerMinute != 5 {
		t.Fatalf("boundary missing throttle fields: %+v", b)
	}
}

func TestTemplateModeAndResetCannotLeakAcrossOverrides(t *testing.T) {
	t.Parallel()
	template := LimitTemplates{"tier": {TotalCostLimit: new("20"), BudgetDuration: new("1w"), EnforcementMode: "throttle", ThrottlePercent: new(20), ThrottleRequestsPerMinute: new(int64(5))}}
	for _, mode := range []string{"hard", "soft"} {
		actual, err := template.Resolve(new("tier"), AdmissionLimits{TotalCostLimit: new("10"), EnforcementMode: mode})
		if err != nil || actual.EnforcementMode != mode || actual.BudgetDuration != nil || actual.ThrottlePercent != nil || actual.ThrottleRequestsPerMinute != nil {
			t.Fatalf("unexpected effective policy for %s: %+v, %v", mode, actual, err)
		}
		if _, err := actual.Normalized(); err != nil {
			t.Fatal(err)
		}
	}
}
