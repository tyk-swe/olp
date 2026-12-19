package identity

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
)

func TestValidManagementTokenBoundaries(t *testing.T) {
	t.Parallel()
	now := time.Unix(1750000000, 0).UTC()
	delegable := authz.TokenScopes()
	validScope := delegable[0].String()
	validExpiry := now.Add(time.Hour)

	allProjectsIDs, err := validManagementTokenAt(managementTokenInput{
		Name:      "global-token",
		Scopes:    []string{validScope},
		ExpiresAt: &validExpiry,
	}, now)
	if err != nil {
		t.Fatalf("nil ProjectIDs rejected: %v", err)
	}
	if allProjectsIDs == nil || len(allProjectsIDs) != 0 {
		t.Fatalf("nil ProjectIDs returned %#v, want non-nil empty slice", allProjectsIDs)
	}

	if _, err := validManagementTokenAt(managementTokenInput{Name: "default", Scopes: []string{validScope}}, now); err != nil {
		t.Fatal(err)
	}
	maxExpiry := now.Add(1825 * 24 * time.Hour)
	if _, err := validManagementTokenAt(managementTokenInput{
		Name:      "max-expiry",
		Scopes:    []string{validScope},
		ExpiresAt: &maxExpiry,
	}, now); err != nil {
		t.Fatalf("exact 1825-day expiry rejected: %v", err)
	}

	hundredProjects := make([]string, 100)
	for i := range hundredProjects {
		hundredProjects[i] = fmt.Sprintf("01900000-0000-7000-8000-%012x", i+1)
	}
	if got, err := validManagementTokenAt(managementTokenInput{
		Name:       "hundred-projects",
		Scopes:     []string{validScope},
		ExpiresAt:  &validExpiry,
		ProjectIDs: &hundredProjects,
	}, now); err != nil || len(got) != 100 {
		t.Fatalf("100 projects: len=%d err=%v, want 100 nil", len(got), err)
	}

	tooManyProjects := append(slices.Clone(hundredProjects), "01900000-0000-7000-8000-00000000ffff")
	emptyProjects := []string{}
	duplicateCaseProjects := []string{
		"01900000-0000-7000-8000-00000000000A",
		"01900000-0000-7000-8000-00000000000a",
	}
	invalidUUIDProjects := []string{"not-a-uuid"}
	pastExpiry := now.Add(-time.Second)
	exactNow := now
	overMaxExpiry := now.Add(1825*24*time.Hour + time.Second)

	cases := []struct {
		name  string
		input managementTokenInput
	}{
		{"blank name", managementTokenInput{Name: "   ", Scopes: []string{validScope}, ExpiresAt: &validExpiry}},
		{"long name", managementTokenInput{Name: strings.Repeat("a", 101), Scopes: []string{validScope}, ExpiresAt: &validExpiry}},
		{"empty scopes", managementTokenInput{Name: "t", Scopes: []string{}, ExpiresAt: &validExpiry}},
		{"duplicate scopes", managementTokenInput{Name: "t", Scopes: []string{validScope, validScope}, ExpiresAt: &validExpiry}},
		{"unknown scope", managementTokenInput{Name: "t", Scopes: []string{"nonexistent"}, ExpiresAt: &validExpiry}},
		{"non-delegable scope", managementTokenInput{Name: "t", Scopes: []string{authz.ManageSessions.String()}, ExpiresAt: &validExpiry}},
		{"empty project_ids", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &validExpiry, ProjectIDs: &emptyProjects}},
		{"too many projects", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &validExpiry, ProjectIDs: &tooManyProjects}},
		{"duplicate project UUIDs ignoring case", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &validExpiry, ProjectIDs: &duplicateCaseProjects}},
		{"invalid project UUID", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &validExpiry, ProjectIDs: &invalidUUIDProjects}},
		{"past expiry", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &pastExpiry}},
		{"expiry equal to now", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &exactNow}},
		{"expiry beyond 1825 days", managementTokenInput{Name: "t", Scopes: []string{validScope}, ExpiresAt: &overMaxExpiry}},
	}
	for _, tc := range cases {
		if _, err := validManagementTokenAt(tc.input, now); err == nil {
			t.Errorf("%s: accepted invalid input", tc.name)
		}
	}
}
