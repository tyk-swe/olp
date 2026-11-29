package authz

import (
	"slices"
	"testing"
)

func TestOrganizationIDsReturnsSortedSlice(t *testing.T) {
	t.Parallel()
	principal := Principal{
		Organizations: map[string]string{
			"org-e": "member",
			"org-b": "manager",
			"org-d": "member",
			"org-a": "manager",
			"org-c": "member",
		},
	}
	want := []string{"org-a", "org-b", "org-c", "org-d", "org-e"}
	for range 20 {
		got := principal.OrganizationIDs()
		if !slices.Equal(got, want) {
			t.Fatalf("OrganizationIDs() = %v, want %v", got, want)
		}
	}
}
