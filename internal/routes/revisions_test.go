package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestEscapeLikePattern(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"support-chat", "%support-chat%"},
		{`100%_test\route`, `%100\%\_test\\route%`},
		{"gpt_4o", `%gpt\_4o%`},
	}
	for _, tc := range cases {
		if got := escapeLikePattern(tc.in); got != tc.want {
			t.Errorf("escapeLikePattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseRouteListFilter(t *testing.T) {
	t.Parallel()
	validUUID := uuid.NewString()

	t.Run("empty query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/routes", nil)
		filter, err := parseRouteListFilter(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if filter.searchPattern != nil || filter.status != "" || filter.projectFilter != nil || filter.installationOnly {
			t.Fatalf("expected empty filter, got %+v", filter)
		}
	})

	t.Run("valid combined filters", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/routes?q=prod_100%25&status=active&project_id="+validUUID, nil)
		filter, err := parseRouteListFilter(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if filter.searchPattern != `%prod\_100\%%` {
			t.Errorf("searchPattern = %v, want %%prod\\_100\\%%%%", filter.searchPattern)
		}
		if filter.status != "active" {
			t.Errorf("status = %q, want active", filter.status)
		}
		if filter.projectFilter != validUUID || filter.installationOnly {
			t.Errorf("projectFilter = %v (installationOnly=%v), want %s", filter.projectFilter, filter.installationOnly, validUUID)
		}
	})

	t.Run("retired status and installation sentinel", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/routes?status=retired&project_id=INSTALLATION", nil)
		filter, err := parseRouteListFilter(req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if filter.status != "retired" {
			t.Errorf("status = %q, want retired", filter.status)
		}
		if !filter.installationOnly || filter.projectFilter != nil {
			t.Fatalf("expected installationOnly=true and nil projectFilter, got %+v", filter)
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		invalidURLs := []string{
			"/api/v1/routes?status=unknown",
			"/api/v1/routes?status=draft",
			"/api/v1/routes?project_id=not-a-uuid",
			"/api/v1/routes?q=" + strings.Repeat("a", maxRouteSearchLength+1),
		}
		for _, url := range invalidURLs {
			req := httptest.NewRequest(http.MethodGet, url, nil)
			if _, err := parseRouteListFilter(req); err == nil {
				t.Errorf("expected error for %s", url)
			}
		}
	})
}
