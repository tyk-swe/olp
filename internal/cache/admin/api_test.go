package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

func requireProblem(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var mapped *problem.Problem
	if !errors.As(err, &mapped) {
		t.Fatalf("error %v is not a management problem", err)
	}
	return mapped
}

func TestParseStatisticsFiltersDefaultsTo30Days(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/cache/statistics", nil)
	filters, err := parseStatisticsFilters(req, authz.Principal{AllProjects: true}, now)
	if err != nil {
		t.Fatalf("parseStatisticsFilters: %v", err)
	}
	wantStart := now.Add(-30 * 24 * time.Hour)
	if filters.Start == nil || !filters.Start.Equal(wantStart) {
		t.Fatalf("start = %v, want %v", filters.Start, wantStart)
	}
	if filters.End != nil {
		t.Fatalf("end = %v, want nil when omitted", filters.End)
	}
	if filters.Route != nil || filters.ProjectID != nil || filters.APIKeyID != nil || filters.Model != nil || filters.Operation != nil {
		t.Fatalf("unexpected scoped filters: %+v", filters)
	}
}

func TestParseStatisticsFiltersAcceptsScopedParameters(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	projectID := "123e4567-e89b-12d3-a456-426614174000"
	keyID := "223e4567-e89b-12d3-a456-426614174000"
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/cache/statistics?start=2026-06-01T00:00:00Z&end=2026-06-08T00:00:00Z&project_id="+projectID+"&route=support-chat&api_key_id="+keyID+"&model=gpt-4o&operation=generation",
		nil,
	)
	principal := authz.Principal{
		Projects: map[string]string{projectID: "viewer"},
	}
	filters, err := parseStatisticsFilters(req, principal, now)
	if err != nil {
		t.Fatalf("parseStatisticsFilters: %v", err)
	}
	if filters.Start == nil || filters.Start.Format(time.RFC3339) != "2026-06-01T00:00:00Z" {
		t.Fatalf("start = %v", filters.Start)
	}
	if filters.End == nil || filters.End.Format(time.RFC3339) != "2026-06-08T00:00:00Z" {
		t.Fatalf("end = %v", filters.End)
	}
	if filters.ProjectID == nil || *filters.ProjectID != projectID {
		t.Fatalf("project_id = %v", filters.ProjectID)
	}
	if filters.Route == nil || *filters.Route != "support-chat" {
		t.Fatalf("route = %v", filters.Route)
	}
	if filters.APIKeyID == nil || *filters.APIKeyID != keyID {
		t.Fatalf("api_key_id = %v", filters.APIKeyID)
	}
	if filters.Model == nil || *filters.Model != "gpt-4o" {
		t.Fatalf("model = %v", filters.Model)
	}
	if filters.Operation == nil || *filters.Operation != "generation" {
		t.Fatalf("operation = %v", filters.Operation)
	}

	countsSQL, countsArgs, costsSQL, costsArgs := buildStatisticsQueries(filters, principal)
	for _, fragment := range []string{
		"r.cache_result='hit'",
		"r.cache_result='semantic-hit'",
		"r.started_at>=",
		"r.started_at<",
		"k.project_id=",
		"r.route_slug=",
		"r.api_key_id=",
		"r.operation=",
		"olp.attempts a",
		"a.upstream_model=",
	} {
		if !strings.Contains(countsSQL, fragment) {
			t.Fatalf("countsSQL missing %q:\n%s", fragment, countsSQL)
		}
	}
	if len(countsArgs) != 9 {
		t.Fatalf("countsArgs length = %d, want 9", len(countsArgs))
	}
	for _, fragment := range []string{
		"f.response_cache",
		"r.started_at>=",
		"r.started_at<",
		"k.project_id=",
		"r.route_slug=",
		"r.api_key_id=",
		"r.operation=",
		"f.upstream_model=",
	} {
		if !strings.Contains(costsSQL, fragment) {
			t.Fatalf("costsSQL missing %q:\n%s", fragment, costsSQL)
		}
	}
	if len(costsArgs) != 9 {
		t.Fatalf("costsArgs length = %d, want 9", len(costsArgs))
	}
}

func TestParseStatisticsFiltersEnforcesProjectAuthorization(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	allowedProject := "123e4567-e89b-12d3-a456-426614174000"
	otherProject := "999e4567-e89b-12d3-a456-426614174000"
	principal := authz.Principal{
		Projects: map[string]string{allowedProject: "viewer"},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/cache/statistics?project_id="+otherProject, nil)
	_, err := parseStatisticsFilters(req, principal, now)
	p := requireProblem(t, err)
	if p.Status != http.StatusNotFound || p.Code != "not_found" {
		t.Fatalf("unauthorized project_id gave status %d (%s), want 404 not_found", p.Status, p.Code)
	}
}

func TestParseStatisticsFiltersRejectsInvalidParameters(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	principal := authz.Principal{AllProjects: true}
	cases := []struct {
		query      string
		wantStatus int
		wantCode   string
	}{
		{"start=not-a-date", http.StatusBadRequest, "invalid_range"},
		{"end=2026-06-01", http.StatusBadRequest, "invalid_range"},
		{"start=2026-06-08T00:00:00Z&end=2026-06-08T00:00:00Z", http.StatusBadRequest, "invalid_range"},
		{"start=2026-06-09T00:00:00Z&end=2026-06-08T00:00:00Z", http.StatusBadRequest, "invalid_range"},
		{"project_id=not-a-uuid", http.StatusBadRequest, "invalid_filter"},
		{"api_key_id=not-a-uuid", http.StatusBadRequest, "invalid_filter"},
		{"operation=unknown_op", http.StatusBadRequest, "invalid_operation"},
		{"route=BAD%20SLUG!", http.StatusUnprocessableEntity, "validation_failed"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cache/statistics?"+tc.query, nil)
		_, err := parseStatisticsFilters(req, principal, now)
		p := requireProblem(t, err)
		if p.Status != tc.wantStatus || p.Code != tc.wantCode {
			t.Fatalf("query %q gave %d %s, want %d %s", tc.query, p.Status, p.Code, tc.wantStatus, tc.wantCode)
		}
	}
}

func TestComputeHitRate(t *testing.T) {
	if got := computeHitRate(0, 0); got != 0 {
		t.Fatalf("computeHitRate(0, 0) = %v, want 0", got)
	}
	if got := computeHitRate(10, 4); got != 0.4 {
		t.Fatalf("computeHitRate(10, 4) = %v, want 0.4", got)
	}
}
