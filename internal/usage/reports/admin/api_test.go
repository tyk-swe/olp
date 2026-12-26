package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/param"
)

func usageRequest(t *testing.T, query string) *http.Request {
	t.Helper()
	return httptest.NewRequest(http.MethodGet, "/api/v1/usage/summary?"+query, nil)
}

func TestUsageQueryRequiresABoundedRange(t *testing.T) {
	filters, err := usageFilters(usageRequest(t,
		"start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00%2B02:00&route=+primary+&model="), authz.Principal{})
	if err != nil {
		t.Fatalf("usage filters: %v", err)
	}
	if filters.Start.Location() != time.UTC || filters.End.Location() != time.UTC {
		t.Fatalf("range %v..%v is not pinned to UTC", filters.Start, filters.End)
	}
	if filters.End.Format(time.RFC3339) != "2026-01-01T22:00:00Z" {
		t.Fatalf("end = %s, want the offset converted to UTC", filters.End.Format(time.RFC3339))
	}
	if filters.Route == nil || *filters.Route != "primary" {
		t.Fatalf("route = %v, want the trimmed value", filters.Route)
	}
	if filters.Model != nil {
		t.Fatalf("model = %v, want a cleared filter to be absent", *filters.Model)
	}
	for _, query := range []string{
		"end=2026-01-02T00:00:00Z",
		"start=2026-01-01T00:00:00Z",
		"start=yesterday&end=2026-01-02T00:00:00Z",
		"start=2026-01-01&end=2026-01-02T00:00:00Z",
	} {
		_, err = usageFilters(usageRequest(t, query), authz.Principal{})
		if problem := usageProblem(t, err); problem.Status != 400 || problem.Code != "invalid_range" {
			t.Fatalf("query %q gave %d %s, want 400 invalid_range", query, problem.Status, problem.Code)
		}
	}
	_, err = usageFilters(usageRequest(t,
		"start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&provider_id=nope"), authz.Principal{})
	if problem := usageProblem(t, err); problem.Status != 400 || problem.Code != "invalid_filter" {
		t.Fatalf("problem = %d %s, want 400 invalid_filter", problem.Status, problem.Code)
	}
}

func TestUsagePagingParametersAreBounded(t *testing.T) {
	empty := url.Values{}
	limit, err := param.Limit(empty)
	if err != nil || limit != 50 {
		t.Fatalf("default limit = %d, %v; want 50", limit, err)
	}
	for _, valid := range []string{"1", "200"} {
		if _, err = param.Limit(url.Values{"limit": {valid}}); err != nil {
			t.Fatalf("limit %q was rejected: %v", valid, err)
		}
	}
	for _, invalid := range []string{"0", "201", "-1", "many", "1.5"} {
		_, err = param.Limit(url.Values{"limit": {invalid}})
		if problem := usageProblem(t, err); problem.Status != 400 || problem.Code != "invalid_limit" {
			t.Fatalf("limit %q gave %d %s, want 400 invalid_limit", invalid, problem.Status, problem.Code)
		}
	}
	cursor, err := param.Cursor(empty)
	if err != nil || cursor != nil {
		t.Fatalf("absent cursor = %v, %v", cursor, err)
	}
	at := time.Date(2026, 2, 3, 4, 5, 6, 7, time.UTC)
	id := "0199aaaa-bbbb-7ccc-8ddd-eeeeffff0000"
	cursor, err = param.Cursor(url.Values{"cursor": {usage.EncodeCursor(at, id)}})
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	if !cursor.At.Equal(at) || cursor.ID != id {
		t.Fatalf("cursor = %+v, want %v/%s", cursor, at, id)
	}
	_, err = param.Cursor(url.Values{"cursor": {"not-a-cursor"}})
	if problem := usageProblem(t, err); problem.Status != 400 || problem.Code != "invalid_cursor" {
		t.Fatalf("problem = %d %s, want 400 invalid_cursor", problem.Status, problem.Code)
	}
}

func usageProblem(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var mapped *problem.Problem
	if !errors.As(err, &mapped) {
		t.Fatalf("error %v is not a management problem", err)
	}
	return mapped
}

func TestRequestFiltersParseStatusClassTraceAndRequestID(t *testing.T) {
	api := &API{}
	traceHex := "0123456789abcdef0123456789abcdef"
	reqID := "123e4567-e89b-12d3-a456-426614174000"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/requests?status_class=5xx&trace_id="+traceHex+"&request_id="+reqID, nil)
	filters, err := api.requestFilters(req, authz.Principal{AllProjects: true})
	if err != nil {
		t.Fatalf("requestFilters: %v", err)
	}
	if filters.StatusClass == nil || *filters.StatusClass != "5xx" {
		t.Fatalf("status_class = %v, want 5xx", filters.StatusClass)
	}
	if len(filters.TraceID) != 16 || filters.TraceID[0] != 0x01 || filters.TraceID[15] != 0xef {
		t.Fatalf("trace_id = %x, want 16 decoded bytes", filters.TraceID)
	}
	if filters.RequestID == nil || *filters.RequestID != reqID {
		t.Fatalf("request_id = %v, want %s", filters.RequestID, reqID)
	}

	for _, badQuery := range []string{
		"status_class=errors&status_code=500",
		"status_class=unknown",
		"trace_id=not-hex",
		"request_id=not-a-uuid",
	} {
		badReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests?"+badQuery, nil)
		_, err := api.requestFilters(badReq, authz.Principal{AllProjects: true})
		if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("query %q gave %d %s, want 400 invalid_filter", badQuery, p.Status, p.Code)
		}
	}
}

func TestRequestFiltersParseCacheResult(t *testing.T) {
	api := &API{}
	for _, valid := range []string{"hit", "semantic-hit", "miss", "bypass", "any_hit", "HIT"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/requests?cache_result="+valid, nil)
		filters, err := api.requestFilters(req, authz.Principal{AllProjects: true})
		if err != nil {
			t.Fatalf("cache_result=%q rejected: %v", valid, err)
		}
		want := valid
		if valid == "HIT" {
			want = "hit"
		}
		if filters.CacheResult == nil || *filters.CacheResult != want {
			t.Fatalf("cache_result=%q parsed as %v, want %q", valid, filters.CacheResult, want)
		}
	}

	for _, bad := range []string{"unknown", "semantic", "cached"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/requests?cache_result="+bad, nil)
		_, err := api.requestFilters(req, authz.Principal{AllProjects: true})
		if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("cache_result=%q gave %d %s, want 400 invalid_filter", bad, p.Status, p.Code)
		}
	}
}

func TestUsageTelemetryValidatesGranularityAndProjectAccess(t *testing.T) {
	api := &API{}
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	// Unauthorized project_id is rejected before touching the database.
	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectB, nil)
	_, err := api.usageTelemetry(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("unauthorized project_id gave %d %s, want 404 not_found", p.Status, p.Code)
	}

	// Invalid granularity is rejected with 400 invalid_granularity.
	badGranularityReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectA+"&granularity=week", nil)
	_, err = api.usageTelemetry(badGranularityReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_granularity" {
		t.Fatalf("bad granularity gave %d %s, want 400 invalid_granularity", p.Status, p.Code)
	}

	// Range longer than 366 days is rejected with 400 invalid_range.
	longRangeReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry?start=2025-01-01T00:00:00Z&end=2026-06-01T00:00:00Z&project_id="+projectA, nil)
	_, err = api.usageTelemetry(longRangeReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_range" {
		t.Fatalf("overlong range gave %d %s, want 400 invalid_range", p.Status, p.Code)
	}
}
