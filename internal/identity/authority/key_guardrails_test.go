package authority

import (
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestKeyGuardrailsPolicyNormalization(t *testing.T) {
	t.Parallel()

	daily := " 10.00 "
	defaultDaily := " 5.50 "
	weekly := "50"
	defaultWeekly := "25"
	monthly := "200"
	defaultMonthly := "100"
	total := "1000"
	defaultTotal := "500"
	rpm := int64(120)
	tpm := int64(50000)
	conc := int64(10)
	maxExpiry := 90
	maxRotation := 30
	pattern := `^svc-[a-z0-9-]+$`

	policy := &KeyGuardrailsPolicy{
		DailyCostLimit:          &daily,
		WeeklyCostLimit:         &weekly,
		MonthlyCostLimit:        &monthly,
		TotalCostLimit:          &total,
		DefaultDailyCostLimit:   &defaultDaily,
		DefaultWeeklyCostLimit:  &defaultWeekly,
		DefaultMonthlyCostLimit: &defaultMonthly,
		DefaultTotalCostLimit:   &defaultTotal,
		MaxRequestsPerMinute:    &rpm,
		MaxTokensPerMinute:      &tpm,
		MaxConcurrency:          &conc,
		MaxExpiryDays:           &maxExpiry,
		RequireExpiry:           true,
		MaxRotationIntervalDays: &maxRotation,
		ForbidAllowAllRoutes:    true,
		RequiredAttributionKeys: []string{"cost_center", "team"},
		NamePattern:             &pattern,
	}

	got, err := policy.Normalized()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *got.DailyCostLimit != "10.00" || *got.DefaultDailyCostLimit != "5.50" {
		t.Fatalf("unexpected daily limits: %+v", got)
	}
	if *got.TotalCostLimit != "1000" || *got.DefaultTotalCostLimit != "500" {
		t.Fatalf("unexpected total limits: %+v", got)
	}
	if *got.MaxRequestsPerMinute != 120 || *got.MaxTokensPerMinute != 50000 || *got.MaxConcurrency != 10 {
		t.Fatalf("unexpected rate ceilings: %+v", got)
	}
	if *got.MaxExpiryDays != 90 || !got.RequireExpiry || *got.MaxRotationIntervalDays != 30 {
		t.Fatalf("unexpected lifecycle rules: %+v", got)
	}
	if !got.ForbidAllowAllRoutes || len(got.RequiredAttributionKeys) != 2 || *got.NamePattern != pattern {
		t.Fatalf("unexpected governance rules: %+v", got)
	}

	var nilPolicy *KeyGuardrailsPolicy
	if out, err := nilPolicy.Normalized(); err != nil || out != nil {
		t.Fatalf("nil policy: got (%v, %v), want (nil, nil)", out, err)
	}
}

func TestKeyGuardrailsPolicyRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	capLow := "10"
	defHigh := "15"
	badMoney := "-5"
	zero64 := int64(0)
	zero := 0
	tooManyDays := 3651
	emptyPattern := ""
	tooLongPattern := strings.Repeat("a", 257)
	invalidRegex := "[unclosed"

	cases := []struct {
		name      string
		policy    KeyGuardrailsPolicy
		wantField string
	}{
		{
			name:      "default exceeds max daily",
			policy:    KeyGuardrailsPolicy{DailyCostLimit: &capLow, DefaultDailyCostLimit: &defHigh},
			wantField: "default_daily_cost_limit",
		},
		{
			name:      "default exceeds max weekly",
			policy:    KeyGuardrailsPolicy{WeeklyCostLimit: &capLow, DefaultWeeklyCostLimit: &defHigh},
			wantField: "default_weekly_cost_limit",
		},
		{
			name:      "default exceeds max monthly",
			policy:    KeyGuardrailsPolicy{MonthlyCostLimit: &capLow, DefaultMonthlyCostLimit: &defHigh},
			wantField: "default_monthly_cost_limit",
		},
		{
			name:      "default exceeds max total",
			policy:    KeyGuardrailsPolicy{TotalCostLimit: &capLow, DefaultTotalCostLimit: &defHigh},
			wantField: "default_total_cost_limit",
		},
		{
			name:      "negative cost ceiling",
			policy:    KeyGuardrailsPolicy{MonthlyCostLimit: &badMoney},
			wantField: "monthly_cost_limit",
		},
		{
			name:      "zero max rpm",
			policy:    KeyGuardrailsPolicy{MaxRequestsPerMinute: &zero64},
			wantField: "max_requests_per_minute",
		},
		{
			name:      "zero max tpm",
			policy:    KeyGuardrailsPolicy{MaxTokensPerMinute: &zero64},
			wantField: "max_tokens_per_minute",
		},
		{
			name:      "zero max concurrency",
			policy:    KeyGuardrailsPolicy{MaxConcurrency: &zero64},
			wantField: "max_concurrency",
		},
		{
			name:      "zero max expiry days",
			policy:    KeyGuardrailsPolicy{MaxExpiryDays: &zero},
			wantField: "max_expiry_days",
		},
		{
			name:      "max expiry days above 3650",
			policy:    KeyGuardrailsPolicy{MaxExpiryDays: &tooManyDays},
			wantField: "max_expiry_days",
		},
		{
			name:      "zero max rotation interval",
			policy:    KeyGuardrailsPolicy{MaxRotationIntervalDays: &zero},
			wantField: "max_rotation_interval_days",
		},
		{
			name:      "duplicate attribution keys",
			policy:    KeyGuardrailsPolicy{RequiredAttributionKeys: []string{"team", "team"}},
			wantField: "required_attribution_keys",
		},
		{
			name:      "too many attribution keys",
			policy:    KeyGuardrailsPolicy{RequiredAttributionKeys: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}},
			wantField: "required_attribution_keys",
		},
		{
			name:      "empty name pattern",
			policy:    KeyGuardrailsPolicy{NamePattern: &emptyPattern},
			wantField: "name_pattern",
		},
		{
			name:      "name pattern exceeds 256 chars",
			policy:    KeyGuardrailsPolicy{NamePattern: &tooLongPattern},
			wantField: "name_pattern",
		},
		{
			name:      "invalid RE2 regex",
			policy:    KeyGuardrailsPolicy{NamePattern: &invalidRegex},
			wantField: "name_pattern",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.policy.Normalized()
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var p *problem.Problem
			if !errors.As(err, &p) || p.Field != tc.wantField {
				t.Fatalf("got error %v, want field %q", err, tc.wantField)
			}
		})
	}
}

func TestKeyGuardrailsPolicyValidateSelfServicePolicy(t *testing.T) {
	t.Parallel()

	orgDaily := "20"
	orgMonthly := "100"
	orgExpiry := 30
	org := &KeyGuardrailsPolicy{
		DailyCostLimit:       &orgDaily,
		MonthlyCostLimit:     &orgMonthly,
		MaxExpiryDays:        &orgExpiry,
		ForbidAllowAllRoutes: true,
	}

	okDaily := "10"
	okMonthly := "100"
	okExpiry := 14
	valid := &SelfServiceKeysPolicy{
		Enabled:          true,
		DailyCostLimit:   &okDaily,
		MonthlyCostLimit: &okMonthly,
		MaxExpiryDays:    &okExpiry,
		AllowedRoutes:    []string{"chat"},
	}
	if err := org.ValidateSelfServicePolicy(valid); err != nil {
		t.Fatalf("expected valid self-service policy, got %v", err)
	}

	tooHighMonthly := "150"
	tooLongExpiry := 60
	cases := []struct {
		name      string
		ss        *SelfServiceKeysPolicy
		wantField string
	}{
		{
			name:      "missing daily cost cap when org caps daily",
			ss:        &SelfServiceKeysPolicy{MonthlyCostLimit: &okMonthly, MaxExpiryDays: &okExpiry},
			wantField: "daily_cost_limit",
		},
		{
			name:      "monthly exceeds org cap",
			ss:        &SelfServiceKeysPolicy{DailyCostLimit: &okDaily, MonthlyCostLimit: &tooHighMonthly, MaxExpiryDays: &okExpiry},
			wantField: "monthly_cost_limit",
		},
		{
			name:      "missing max expiry when org caps expiry",
			ss:        &SelfServiceKeysPolicy{DailyCostLimit: &okDaily, MonthlyCostLimit: &okMonthly},
			wantField: "max_expiry_days",
		},
		{
			name:      "max expiry exceeds org cap",
			ss:        &SelfServiceKeysPolicy{DailyCostLimit: &okDaily, MonthlyCostLimit: &okMonthly, MaxExpiryDays: &tooLongExpiry},
			wantField: "max_expiry_days",
		},
		{
			name:      "allow all routes forbidden by org",
			ss:        &SelfServiceKeysPolicy{DailyCostLimit: &okDaily, MonthlyCostLimit: &okMonthly, MaxExpiryDays: &okExpiry, AllowAllRoutes: true},
			wantField: "allow_all_routes",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := org.ValidateSelfServicePolicy(tc.ss)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var p *problem.Problem
			if !errors.As(err, &p) || p.Field != tc.wantField {
				t.Fatalf("got error %v, want field %q", err, tc.wantField)
			}
		})
	}
}
