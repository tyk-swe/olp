package authority

import (
	"testing"
)

func TestSelfServiceKeysPolicyNormalization(t *testing.T) {
	t.Parallel()

	daily := " 10.00 "
	defaultDaily := " 5.50 "
	weekly := "50"
	monthly := "200"
	maxDays := 30
	maxKeys := 3
	tmpl := "dev-tier"
	groupID := "00000000-0000-4000-8000-000000000099"

	policy := &SelfServiceKeysPolicy{
		Enabled:               true,
		DailyCostLimit:        &daily,
		DefaultDailyCostLimit: &defaultDaily,
		WeeklyCostLimit:       &weekly,
		MonthlyCostLimit:      &monthly,
		AllowedRoutes:         []string{"chat-fast", "embed/*"},
		AllowedRouteGroups:    []string{"team-default"},
		AllowAllRoutes:        false,
		DefaultLimitTemplate:  &tmpl,
		DefaultBudgetGroupID:  &groupID,
		MaxExpiryDays:         &maxDays,
		MaxActiveKeysPerUser:  &maxKeys,
	}

	got, err := policy.Normalized()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !got.Enabled || *got.DailyCostLimit != "10.00" || *got.DefaultDailyCostLimit != "5.50" {
		t.Fatalf("unexpected normalized policy: %+v", got)
	}
	if *got.MaxExpiryDays != 30 || *got.MaxActiveKeysPerUser != 3 {
		t.Fatalf("unexpected bounds: %+v", got)
	}

	disabled, err := (&SelfServiceKeysPolicy{Enabled: false, AllowAllRoutes: false}).Normalized()
	if err != nil {
		t.Fatalf("disabled policy with empty allowlists should normalize: %v", err)
	}
	if disabled.Enabled {
		t.Fatalf("expected disabled policy, got enabled")
	}

	allowAll, err := (&SelfServiceKeysPolicy{Enabled: true, AllowAllRoutes: true}).Normalized()
	if err != nil {
		t.Fatalf("enabled policy with allow_all_routes=true should normalize: %v", err)
	}
	if !allowAll.AllowAllRoutes {
		t.Fatalf("expected allow_all_routes=true")
	}
}

func TestSelfServiceKeysPolicyRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	capLow := "10"
	defHigh := "15"
	badMoney := "-5"
	zero := 0
	tooManyDays := 3651
	tooManyKeys := 1001
	badUUID := "not-a-uuid"

	cases := []struct {
		name   string
		policy SelfServiceKeysPolicy
	}{
		{
			name:   "enabled with allow_all_routes false and empty allowlists",
			policy: SelfServiceKeysPolicy{Enabled: true, AllowAllRoutes: false},
		},
		{
			name:   "default exceeds max daily",
			policy: SelfServiceKeysPolicy{Enabled: true, DailyCostLimit: &capLow, DefaultDailyCostLimit: &defHigh},
		},
		{
			name:   "negative cost limit",
			policy: SelfServiceKeysPolicy{Enabled: true, MonthlyCostLimit: &badMoney},
		},
		{
			name:   "duplicate allowed routes",
			policy: SelfServiceKeysPolicy{Enabled: true, AllowedRoutes: []string{"chat", "chat"}},
		},
		{
			name:   "invalid route slug",
			policy: SelfServiceKeysPolicy{Enabled: true, AllowedRoutes: []string{"*"}},
		},
		{
			name:   "invalid default budget group uuid",
			policy: SelfServiceKeysPolicy{Enabled: true, DefaultBudgetGroupID: &badUUID},
		},
		{
			name:   "zero max expiry days",
			policy: SelfServiceKeysPolicy{Enabled: true, MaxExpiryDays: &zero},
		},
		{
			name:   "max expiry days above 3650",
			policy: SelfServiceKeysPolicy{Enabled: true, MaxExpiryDays: &tooManyDays},
		},
		{
			name:   "zero max active keys",
			policy: SelfServiceKeysPolicy{Enabled: true, MaxActiveKeysPerUser: &zero},
		},
		{
			name:   "max active keys above 1000",
			policy: SelfServiceKeysPolicy{Enabled: true, MaxActiveKeysPerUser: &tooManyKeys},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.policy.Normalized(); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
