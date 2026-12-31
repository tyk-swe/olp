package authority_test

import (
	"fmt"
	"maps"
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

func TestScopedProjectEndUsersAndEqualForDigest(t *testing.T) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"

	// Inactive scoped registry returns nil.
	if got := authority.NewScopedProjectEndUsers(false, "", nil); got != nil {
		t.Fatalf("inactive scoped registry = %v, want nil", got)
	}

	// Active scoped registry with no matching entry preserves HasEndUserPolicy and EndUserRequired.
	activeEmpty := authority.NewScopedProjectEndUsers(true, "", nil)
	if activeEmpty == nil || !activeEmpty.Active() || activeEmpty.Len() != 0 {
		t.Fatalf("activeEmpty = %+v, want active with len 0", activeEmpty)
	}
	authActiveEmpty := authority.Authority{
		ID:              "key-1",
		LookupID:        "lookup-1",
		ProjectID:       &projectID,
		ProjectEndUsers: activeEmpty,
		ProjectEndUserPolicy: &authority.EndUserPolicy{
			Defaults: authority.AdmissionLimits{RequestsPerMinute: new(int64(30))},
		},
	}
	if !authActiveEmpty.HasEndUserPolicy() {
		t.Fatal("HasEndUserPolicy() = false for active empty scoped registry, want true")
	}
	activeEmptyLimits := authActiveEmpty.LimitsFor("chat")
	if got := activeEmptyLimits.EndUser(); got != authority.EndUserRequired {
		t.Fatalf("unidentified status = %v, want EndUserRequired", got)
	}
	if authActiveEmpty.AllowsEndUser("") {
		t.Fatal("AllowsEndUser(\"\") = true when scoped registry is active, want false")
	}
	unregisteredDigest := secrets.DigestEndUser(authKey, &projectID, "unregistered_user")
	unregisteredAuth := authActiveEmpty.WithRequestContext(nil, unregisteredDigest)
	if !unregisteredAuth.AllowsEndUser(unregisteredDigest) {
		t.Fatal("AllowsEndUser(unregistered) = false, want true")
	}
	unregisteredLimits := unregisteredAuth.LimitsFor("chat")
	if got := unregisteredLimits.Policy(authority.ProjectUser).RequestsPerMinute; got == nil || *got != 30 {
		t.Fatalf("unregistered fallback rpm = %v, want 30", got)
	}

	// Build a 5,000-entry cached registry and compare against a single-entry scoped registry.
	templates := authority.LimitTemplates{
		"pro": {RequestsPerMinute: new(int64(120)), MonthlyCostLimit: new("250.00")},
	}
	proTier := "pro"
	proEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, false)
	if err != nil {
		t.Fatalf("compile pro entry: %v", err)
	}
	customEntry, err := authority.CompileProjectEndUserEntry(templates, nil, authority.AdmissionLimits{RequestsPerMinute: new(int64(45))}, false)
	if err != nil {
		t.Fatalf("compile custom entry: %v", err)
	}
	blockedEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, true)
	if err != nil {
		t.Fatalf("compile blocked entry: %v", err)
	}

	entries := make(map[string]authority.ProjectEndUserEntry, 5000)
	var targetDigest, otherDigest string
	for i := range 5000 {
		digest := secrets.DigestEndUser(authKey, &projectID, fmt.Sprintf("user_%05d", i))
		entries[digest] = proEntry
		if i == 42 {
			targetDigest = digest
		}
		if i == 99 {
			otherDigest = digest
		}
	}
	cachedFull := authority.NewProjectEndUsers(entries)
	scopedMatch := authority.NewScopedProjectEndUsers(true, targetDigest, &proEntry)

	// Full Equal still detects map size difference (preserves existing behavior outside Code Mode).
	if cachedFull.Equal(scopedMatch) {
		t.Fatal("Equal() = true for 5000-entry vs 1-entry registry, want false")
	}
	// EqualForDigest matches in O(1) time.
	if !cachedFull.EqualForDigest(scopedMatch, targetDigest) {
		t.Fatal("EqualForDigest(matching) = false, want true")
	}
	// Unregistered digest against active empty scoped registry matches.
	if !cachedFull.EqualForDigest(activeEmpty, unregisteredDigest) {
		t.Fatal("EqualForDigest(unregistered) = false, want true")
	}
	// Unrelated end-user change does not invalidate targetDigest.
	entriesModifiedOther := maps.Clone(entries)
	entriesModifiedOther[otherDigest] = blockedEntry
	cachedOtherChanged := authority.NewProjectEndUsers(entriesModifiedOther)
	if !cachedOtherChanged.EqualForDigest(scopedMatch, targetDigest) {
		t.Fatal("EqualForDigest should ignore unrelated end-user changes")
	}
	// Active digest block or limit change is detected.
	scopedBlocked := authority.NewScopedProjectEndUsers(true, targetDigest, &blockedEntry)
	if cachedFull.EqualForDigest(scopedBlocked, targetDigest) {
		t.Fatal("EqualForDigest should detect active digest block change")
	}
	scopedCustom := authority.NewScopedProjectEndUsers(true, targetDigest, &customEntry)
	if cachedFull.EqualForDigest(scopedCustom, targetDigest) {
		t.Fatal("EqualForDigest should detect active digest limit change")
	}
	// Removal of active digest while registry stays active is detected.
	if cachedFull.EqualForDigest(activeEmpty, targetDigest) {
		t.Fatal("EqualForDigest should detect removal of active digest")
	}
	// Activity transition (nil -> active empty) is detected even for empty digest.
	var inactive *authority.ProjectEndUsers
	if inactive.EqualForDigest(activeEmpty, "") {
		t.Fatal("EqualForDigest should detect inactive -> active transition for empty digest")
	}
	if !inactive.EqualForDigest(nil, "") {
		t.Fatal("EqualForDigest(nil, nil) = false, want true")
	}
	// Scoped blocked entry blocks the target digest.
	blockedAuth := authority.Authority{
		ID:              "key-1",
		LookupID:        "lookup-1",
		ProjectID:       &projectID,
		ProjectEndUsers: scopedBlocked,
	}.WithRequestContext(nil, targetDigest)
	blockedLimits := blockedAuth.LimitsFor("chat")
	if blockedAuth.AllowsEndUser(targetDigest) || blockedLimits.EndUser() != authority.EndUserBlocked {
		t.Fatal("scoped blocked entry must block target digest")
	}
}

func BenchmarkProjectEndUsersReconcile(b *testing.B) {
	authKey := secrets.NewAuthKey([]byte("0123456789abcdef0123456789abcdef"), "inst-1")
	projectID := "11111111-2222-3333-4444-555555555555"
	templates := authority.LimitTemplates{
		"pro": {RequestsPerMinute: new(int64(120)), MonthlyCostLimit: new("250.00")},
	}
	proTier := "pro"
	proEntry, err := authority.CompileProjectEndUserEntry(templates, &proTier, authority.AdmissionLimits{}, false)
	if err != nil {
		b.Fatal(err)
	}

	for _, count := range []int{10, 500, 5000} {
		entriesA := make(map[string]authority.ProjectEndUserEntry, count)
		entriesB := make(map[string]authority.ProjectEndUserEntry, count)
		var targetDigest string
		for i := range count {
			digest := secrets.DigestEndUser(authKey, &projectID, fmt.Sprintf("bench_user_%05d", i))
			entriesA[digest] = proEntry
			entriesB[digest] = proEntry
			if i == count/2 {
				targetDigest = digest
			}
		}
		cached := authority.NewProjectEndUsers(entriesA)
		freshFull := authority.NewProjectEndUsers(entriesB)
		freshScoped := authority.NewScopedProjectEndUsers(true, targetDigest, &proEntry)

		b.Run(fmt.Sprintf("FullEqual/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if !cached.Equal(freshFull) {
					b.Fatal("expected equal")
				}
			}
		})
		b.Run(fmt.Sprintf("EqualForDigest/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if !cached.EqualForDigest(freshScoped, targetDigest) {
					b.Fatal("expected equal")
				}
			}
		})
	}
}
