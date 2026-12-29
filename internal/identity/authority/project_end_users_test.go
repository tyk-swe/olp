package authority_test

import (
	"fmt"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func TestProjectEndUsersRegistryScaleAndTiers(t *testing.T) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"

	templates := authority.LimitTemplates{
		"free": {
			RequestsPerMinute: new(int64(10)),
			MonthlyCostLimit:  new("5.00"),
		},
		"pro": {
			RequestsPerMinute: new(int64(120)),
			MonthlyCostLimit:  new("250.00"),
		},
	}

	// Provision 400 end users (well above the legacy 256-entry JSONB cap).
	entries := make(map[string]authority.ProjectEndUserEntry, 400)
	for i := range 400 {
		rawID := fmt.Sprintf("customer_%04d", i)
		digest := secrets.DigestEndUser(authKey, &projectID, rawID)
		tier := "free"
		blocked := false
		if i%2 == 0 {
			tier = "pro"
		}
		if i >= 300 {
			blocked = true
		}
		compiled, err := authority.CompileProjectEndUserEntry(templates, &tier, authority.AdmissionLimits{}, blocked)
		if err != nil {
			t.Fatalf("compile entry %d: %v", i, err)
		}
		entries[digest] = compiled
	}

	registry := authority.NewProjectEndUsers(entries)
	if registry.Len() != 400 {
		t.Fatalf("registry.Len() = %d, want 400", registry.Len())
	}
	if !registry.Active() || !registry.HasLimitedEntries() {
		t.Fatal("expected registry to be active and have limited entries")
	}

	baseAuth := authority.Authority{
		ID:              "key-1",
		LookupID:        "lookup-1",
		ProjectID:       &projectID,
		ProjectEndUsers: registry,
		Policy: authority.KeyPolicy{
			EndUserPolicy: &authority.EndUserPolicy{
				Defaults: authority.AdmissionLimits{
					RequestsPerMinute: new(int64(60)),
				},
			},
		},
	}

	// Unidentified caller is required when registry is active.
	unidentifiedLimits := baseAuth.LimitsFor("chat")
	if got := unidentifiedLimits.EndUser(); got != authority.EndUserRequired {
		t.Fatalf("unidentified status = %v, want EndUserRequired", got)
	}

	// Pro customer receives pro tier on ProjectUser boundary and independent KeyUser limits.
	proDigest := secrets.DigestEndUser(authKey, &projectID, "customer_0002")
	proAuth := baseAuth.WithRequestContext(nil, proDigest)
	proLimits := proAuth.LimitsFor("chat")
	if proLimits.EndUser() != authority.EndUserAllowed {
		t.Fatalf("pro user status = %v, want EndUserAllowed", proLimits.EndUser())
	}
	if got := proLimits.Policy(authority.ProjectUser).MonthlyCostLimit; got == nil || *got != "250.00" {
		t.Fatalf("ProjectUser monthly_cost_limit = %v, want 250.00", got)
	}
	if got := proLimits.Policy(authority.ProjectUser).RequestsPerMinute; got == nil || *got != 120 {
		t.Fatalf("ProjectUser rpm = %v, want 120", got)
	}
	if got := proLimits.Policy(authority.KeyUser).RequestsPerMinute; got == nil || *got != 60 {
		t.Fatalf("KeyUser rpm = %v, want 60 (independent boundary)", got)
	}

	// Blocked customer #350 is rejected with EndUserBlocked even though they have a tier.
	blockedDigest := secrets.DigestEndUser(authKey, &projectID, "customer_0350")
	blockedAuth := baseAuth.WithRequestContext(nil, blockedDigest)
	blockedLimits := blockedAuth.LimitsFor("chat")
	if got := blockedLimits.EndUser(); got != authority.EndUserBlocked {
		t.Fatalf("blocked user status = %v, want EndUserBlocked", got)
	}
	if blockedAuth.AllowsEndUser(blockedDigest) {
		t.Fatal("AllowsEndUser returned true for blocked digest")
	}

	// Updating the pro template updates effective limits upon recompilation (authority refresh).
	templates["pro"] = authority.AdmissionLimits{
		RequestsPerMinute: new(int64(240)),
		MonthlyCostLimit:  new("500.00"),
	}
	proTier := "pro"
	updatedEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, false)
	if err != nil {
		t.Fatalf("recompile pro entry: %v", err)
	}
	updatedRegistry := authority.NewProjectEndUsers(map[string]authority.ProjectEndUserEntry{
		proDigest: updatedEntry,
	})
	refreshedAuth := baseAuth
	refreshedAuth.ProjectEndUsers = updatedRegistry
	refreshedAuth = refreshedAuth.WithRequestContext(nil, proDigest)
	refreshedLimits := refreshedAuth.LimitsFor("chat")
	if got := refreshedLimits.Policy(authority.ProjectUser).MonthlyCostLimit; got == nil || *got != "500.00" {
		t.Fatalf("after template update, monthly_cost_limit = %v, want 500.00", got)
	}
}

func TestProjectEndUsersBackwardCompatibilityWithLegacyPolicy(t *testing.T) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"

	legacyOverrideDigest := secrets.DigestEndUser(authKey, &projectID, "legacy_vip")
	legacyBlockedDigest := secrets.DigestEndUser(authKey, &projectID, "legacy_bad")
	tieredDigest := secrets.DigestEndUser(authKey, &projectID, "new_pro")
	unregisteredDigest := secrets.DigestEndUser(authKey, &projectID, "normal_user")

	templates := authority.LimitTemplates{
		"pro": {MonthlyCostLimit: new("300.00")},
	}
	proTier := "pro"
	proEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, false)
	if err != nil {
		t.Fatalf("compile pro: %v", err)
	}

	a := authority.Authority{
		ID:        "key-1",
		LookupID:  "lookup-1",
		ProjectID: &projectID,
		ProjectEndUserPolicy: &authority.EndUserPolicy{
			Defaults: authority.AdmissionLimits{MonthlyCostLimit: new("10.00")},
			Overrides: map[string]authority.AdmissionLimits{
				legacyOverrideDigest: {MonthlyCostLimit: new("75.00")},
			},
			Blocked: []string{legacyBlockedDigest},
		},
		ProjectEndUsers: authority.NewProjectEndUsers(map[string]authority.ProjectEndUserEntry{
			tieredDigest: proEntry,
		}),
	}

	// Unregistered user falls back to legacy project defaults ($10).
	unregisteredAuth := a.WithRequestContext(nil, unregisteredDigest)
	unregisteredLimits := unregisteredAuth.LimitsFor("chat")
	if got := unregisteredLimits.Policy(authority.ProjectUser).MonthlyCostLimit; got == nil || *got != "10.00" {
		t.Fatalf("unregistered monthly = %v, want 10.00", got)
	}
	// Legacy override still applies ($75).
	legacyOverrideAuth := a.WithRequestContext(nil, legacyOverrideDigest)
	legacyOverrideLimits := legacyOverrideAuth.LimitsFor("chat")
	if got := legacyOverrideLimits.Policy(authority.ProjectUser).MonthlyCostLimit; got == nil || *got != "75.00" {
		t.Fatalf("legacy override monthly = %v, want 75.00", got)
	}
	// Legacy block still blocks.
	legacyBlockedAuth := a.WithRequestContext(nil, legacyBlockedDigest)
	legacyBlockedLimits := legacyBlockedAuth.LimitsFor("chat")
	if got := legacyBlockedLimits.EndUser(); got != authority.EndUserBlocked {
		t.Fatalf("legacy blocked status = %v, want EndUserBlocked", got)
	}
	// Registry tier overrides project default ($300, not intersected down to $10).
	tieredAuth := a.WithRequestContext(nil, tieredDigest)
	tieredLimits := tieredAuth.LimitsFor("chat")
	if got := tieredLimits.Policy(authority.ProjectUser).MonthlyCostLimit; got == nil || *got != "300.00" {
		t.Fatalf("tiered monthly = %v, want 300.00", got)
	}
}

func TestProjectEndUsersSupportTotalCostLimit(t *testing.T) {
	entry, err := authority.CompileProjectEndUserEntry(nil, nil, authority.AdmissionLimits{
		TotalCostLimit: new("100.00"), BudgetDuration: new("24h"),
	}, false)
	if err != nil || !entry.HasLimits || entry.Limits.TotalCostLimit == nil || entry.Limits.BudgetDuration == nil {
		t.Fatalf("custom end-user budget: %+v, %v", entry, err)
	}
}
