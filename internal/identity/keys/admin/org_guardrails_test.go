package admin

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func int64Ptr(v int64) *int64 { return &v }

func TestEnforceOrgKeyGuardrailsAppliesDefaultsOnCreate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	projectID := "00000000-0000-4000-8000-000000000010"

	policy := &authority.KeyGuardrailsPolicy{
		DailyCostLimit:          strPtr("50"),
		DefaultDailyCostLimit:   strPtr("10"),
		WeeklyCostLimit:         strPtr("200"),
		MonthlyCostLimit:        strPtr("500"),
		DefaultMonthlyCostLimit: strPtr("100"),
		TotalCostLimit:          strPtr("2000"),
		DefaultTotalCostLimit:   strPtr("1000"),
		MaxRequestsPerMinute:    int64Ptr(60),
		MaxTokensPerMinute:      int64Ptr(100000),
		MaxConcurrency:          int64Ptr(5),
		MaxExpiryDays:           intPtr(90),
		RequireExpiry:           true,
		MaxRotationIntervalDays: intPtr(30),
		ForbidAllowAllRoutes:    true,
		RequiredAttributionKeys: []string{"cost_center"},
		NamePattern:             strPtr(`^svc-[a-z0-9-]+$`),
	}

	input := keyInput{
		Name:      "svc-billing",
		ProjectID: &projectID,
		KeyPolicy: authority.KeyPolicy{
			Scopes:                  []string{"inference"},
			AllowedRoutes:           []string{"chat-fast"},
			RequiredAttributionKeys: []string{"cost_center"},
		},
	}

	got := applyOrgKeyDefaults(input, policy, now)
	if err := enforceOrgKeyGuardrails(t.Context(), nil, &projectID, &got, policy, now); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyCostLimit == nil || *got.DailyCostLimit != "10" {
		t.Fatalf("DailyCostLimit = %v, want 10", got.DailyCostLimit)
	}
	if got.WeeklyCostLimit == nil || *got.WeeklyCostLimit != "200" {
		t.Fatalf("WeeklyCostLimit = %v, want 200 (ceiling fallback)", got.WeeklyCostLimit)
	}
	if got.MonthlyCostLimit == nil || *got.MonthlyCostLimit != "100" {
		t.Fatalf("MonthlyCostLimit = %v, want 100", got.MonthlyCostLimit)
	}
	if got.TotalCostLimit == nil || *got.TotalCostLimit != "1000" {
		t.Fatalf("TotalCostLimit = %v, want 1000", got.TotalCostLimit)
	}
	if got.RequestsPerMinute == nil || *got.RequestsPerMinute != 60 {
		t.Fatalf("RequestsPerMinute = %v, want 60", got.RequestsPerMinute)
	}
	if got.TokensPerMinute == nil || *got.TokensPerMinute != 100000 {
		t.Fatalf("TokensPerMinute = %v, want 100000", got.TokensPerMinute)
	}
	if got.MaxConcurrency == nil || *got.MaxConcurrency != 5 {
		t.Fatalf("MaxConcurrency = %v, want 5", got.MaxConcurrency)
	}
	wantExpiry := now.Add(90 * 24 * time.Hour)
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, wantExpiry)
	}
	if got.RotationIntervalDays == nil || *got.RotationIntervalDays != 30 {
		t.Fatalf("RotationIntervalDays = %v, want 30", got.RotationIntervalDays)
	}
}

func TestEnforceOrgKeyGuardrailsRejectsViolations(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	validExpiry := now.Add(14 * 24 * time.Hour)
	tooFarExpiry := now.Add(120 * 24 * time.Hour)
	projectID := "00000000-0000-4000-8000-000000000010"

	policy := &authority.KeyGuardrailsPolicy{
		DailyCostLimit:          strPtr("50"),
		MonthlyCostLimit:        strPtr("500"),
		TotalCostLimit:          strPtr("2000"),
		MaxRequestsPerMinute:    int64Ptr(60),
		MaxTokensPerMinute:      int64Ptr(100000),
		MaxConcurrency:          int64Ptr(5),
		MaxExpiryDays:           intPtr(90),
		RequireExpiry:           true,
		MaxRotationIntervalDays: intPtr(30),
		ForbidAllowAllRoutes:    true,
		RequiredAttributionKeys: []string{"cost_center"},
		NamePattern:             strPtr(`^svc-`),
	}

	validBase := func() keyInput {
		return keyInput{
			Name:      "svc-api",
			ProjectID: &projectID,
			KeyPolicy: authority.KeyPolicy{
				Scopes:                  []string{"inference"},
				AllowedRoutes:           []string{"chat"},
				RequiredAttributionKeys: []string{"cost_center"},
				DailyCostLimit:          strPtr("20"),
				MonthlyCostLimit:        strPtr("200"),
				TotalCostLimit:          strPtr("1000"),
				RequestsPerMinute:       int64Ptr(30),
				TokensPerMinute:         int64Ptr(50000),
				MaxConcurrency:          int64Ptr(2),
				ExpiresAt:               &validExpiry,
				RotationIntervalDays:    intPtr(15),
			},
		}
	}

	cases := []struct {
		name      string
		policy    *authority.KeyGuardrailsPolicy
		mutate    func(*keyInput)
		wantField string
	}{
		{
			name:      "name pattern mismatch",
			policy:    policy,
			mutate:    func(in *keyInput) { in.Name = "prod-api" },
			wantField: "name",
		},
		{
			name:      "forbid allow all routes on create",
			policy:    policy,
			mutate:    func(in *keyInput) { in.AllowAllRoutes = true; in.AllowedRoutes = []string{} },
			wantField: "allow_all_routes",
		},
		{
			name:      "forbid empty routes",
			policy:    policy,
			mutate:    func(in *keyInput) { in.AllowAllRoutes = false; in.AllowedRoutes = []string{} },
			wantField: "allow_all_routes",
		},
		{
			name:      "missing required attribution key",
			policy:    policy,
			mutate:    func(in *keyInput) { in.RequiredAttributionKeys = []string{"team"} },
			wantField: "required_attribution_keys",
		},
		{
			name:      "expiry exceeds max expiry days",
			policy:    policy,
			mutate:    func(in *keyInput) { in.ExpiresAt = &tooFarExpiry },
			wantField: "expires_at",
		},
		{
			name:      "clearing expiry on update rejected",
			policy:    policy,
			mutate:    func(in *keyInput) { in.ExpiresAt = nil },
			wantField: "expires_at",
		},
		{
			name:      "require expiry without max_expiry_days on create",
			policy:    &authority.KeyGuardrailsPolicy{RequireExpiry: true},
			mutate:    func(in *keyInput) { in.ExpiresAt = nil },
			wantField: "expires_at",
		},
		{
			name:      "rotation interval exceeds max",
			policy:    policy,
			mutate:    func(in *keyInput) { in.RotationIntervalDays = intPtr(60) },
			wantField: "rotation_interval_days",
		},
		{
			name:      "clearing rotation interval on update rejected",
			policy:    policy,
			mutate:    func(in *keyInput) { in.RotationIntervalDays = nil },
			wantField: "rotation_interval_days",
		},
		{
			name:      "monthly cost exceeds cap",
			policy:    policy,
			mutate:    func(in *keyInput) { in.MonthlyCostLimit = strPtr("600") },
			wantField: "monthly_cost_limit",
		},
		{
			name:      "clearing daily cost on update rejected",
			policy:    policy,
			mutate:    func(in *keyInput) { in.DailyCostLimit = nil },
			wantField: "daily_cost_limit",
		},
		{
			name:      "rpm exceeds cap",
			policy:    policy,
			mutate:    func(in *keyInput) { in.RequestsPerMinute = int64Ptr(120) },
			wantField: "requests_per_minute",
		},
		{
			name:      "tpm exceeds cap",
			policy:    policy,
			mutate:    func(in *keyInput) { in.TokensPerMinute = int64Ptr(200000) },
			wantField: "tokens_per_minute",
		},
		{
			name:      "concurrency exceeds cap",
			policy:    policy,
			mutate:    func(in *keyInput) { in.MaxConcurrency = int64Ptr(10) },
			wantField: "max_concurrency",
		},
		{
			name:      "soft enforcement under a cost ceiling",
			policy:    policy,
			mutate:    func(in *keyInput) { in.EnforcementMode = "soft" },
			wantField: "enforcement_mode",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := validBase()
			tc.mutate(&in)
			err := enforceOrgKeyGuardrails(t.Context(), nil, &projectID, &in, tc.policy, now)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var p *problem.Problem
			if !errors.As(err, &p) || p.Status != 422 || p.Field != tc.wantField {
				t.Fatalf("got error %v, want 422 on field %q", err, tc.wantField)
			}
		})
	}
}

func TestEnforceOrgRotationGuardrails(t *testing.T) {
	t.Parallel()
	org := &authority.KeyGuardrailsPolicy{
		MonthlyCostLimit: strPtr("100"),
	}

	rotate := func(policy authority.KeyPolicy, field, value string) error {
		return enforceOrgRotationGuardrails(t.Context(), nil, nil, &policy, org, map[string]json.RawMessage{field: json.RawMessage(value)})
	}

	// Rotating without budget fields is allowed even if legacy key has no monthly cap.
	if err := rotate(authority.KeyPolicy{}, "overlap_seconds", `60`); err != nil {
		t.Fatalf("overlap-only rotation should succeed, got %v", err)
	}

	// Raising monthly cost above org cap fails with 422 on monthly_cost_limit.
	err := rotate(authority.KeyPolicy{MonthlyCostLimit: strPtr("150")}, "monthly_cost_limit", `"150"`)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != 422 || p.Field != "monthly_cost_limit" {
		t.Fatalf("got %v, want 422 on monthly_cost_limit", err)
	}

	// Clearing monthly cost when org caps it fails with 422.
	err = rotate(authority.KeyPolicy{}, "monthly_cost_limit", `null`)
	if !errors.As(err, &p) || p.Status != 422 || p.Field != "monthly_cost_limit" {
		t.Fatalf("got %v, want 422 on monthly_cost_limit", err)
	}

	// Switching to soft enforcement cannot lift the cap.
	err = rotate(authority.KeyPolicy{MonthlyCostLimit: strPtr("75"), EnforcementMode: "soft"}, "enforcement_mode", `"soft"`)
	if !errors.As(err, &p) || p.Status != 422 || p.Field != "enforcement_mode" {
		t.Fatalf("got %v, want 422 on enforcement_mode", err)
	}

	// Carryover would lift the next window above the cap.
	err = rotate(authority.KeyPolicy{MonthlyCostLimit: strPtr("75"), RolloverUnusedCap: strPtr("50")}, "rollover_unused_cap", `"50"`)
	if !errors.As(err, &p) || p.Status != 422 || p.Field != "rollover_unused_cap" {
		t.Fatalf("got %v, want 422 on rollover_unused_cap", err)
	}

	// Within cap succeeds.
	if err := rotate(authority.KeyPolicy{MonthlyCostLimit: strPtr("75")}, "monthly_cost_limit", `"75"`); err != nil {
		t.Fatalf("within-cap rotation should succeed, got %v", err)
	}
}
