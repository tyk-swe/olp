package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/param"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/management"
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

func TestRejectedInputStatusesAreDeclared(t *testing.T) {
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(management.Document, &document); err != nil {
		t.Fatal(err)
	}
	api := &API{}
	for _, tc := range []struct {
		path, param string
		handle      func(*http.Request, authz.Principal) (httpkit.Reply, error)
	}{
		{"/api/v1/requests/{request_id}", "request_id", api.getRequest},
		{"/api/v1/request-exports/{export_id}", "export_id", api.getRequestExport},
		{"/api/v1/usage/comparison", "", api.usageComparison},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.param != "" {
			r.SetPathValue(tc.param, "not-an-id")
		}
		_, err := tc.handle(r, authz.Principal{})
		status := usageProblem(t, err).Status
		var operation struct {
			Responses map[string]json.RawMessage `json:"responses"`
		}
		if err := json.Unmarshal(document.Paths[tc.path]["get"], &operation); err != nil {
			t.Fatal(err)
		}
		if _, declared := operation.Responses[strconv.Itoa(status)]; !declared {
			t.Errorf("GET %s answers %d, which the contract does not declare", tc.path, status)
		}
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

func TestUsageTelemetryBreakdownValidatesDimensionLimitAndProjectAccess(t *testing.T) {
	api := &API{}
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=model&project_id="+projectB, nil)
	_, err := api.usageTelemetryBreakdown(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("unauthorized project_id gave %d %s, want 404 not_found", p.Status, p.Code)
	}

	badDimReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=unknown&project_id="+projectA, nil)
	_, err = api.usageTelemetryBreakdown(badDimReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_dimension" {
		t.Fatalf("bad dimension gave %d %s, want 400 invalid_dimension", p.Status, p.Code)
	}

	missingAttrKeyReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=attribution&project_id="+projectA, nil)
	_, err = api.usageTelemetryBreakdown(missingAttrKeyReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("attribution without key gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	badLimitReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/telemetry/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=provider&limit=0&project_id="+projectA, nil)
	_, err = api.usageTelemetryBreakdown(badLimitReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_limit" {
		t.Fatalf("limit=0 gave %d %s, want 400 invalid_limit", p.Status, p.Code)
	}
}

func TestUsageFeedbackValidatesGranularityAndProjectAccess(t *testing.T) {
	api := &API{}
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectB, nil)
	_, err := api.usageFeedback(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("unauthorized project_id gave %d %s, want 404 not_found", p.Status, p.Code)
	}

	badGranularityReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectA+"&granularity=week", nil)
	_, err = api.usageFeedback(badGranularityReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_granularity" {
		t.Fatalf("bad granularity gave %d %s, want 400 invalid_granularity", p.Status, p.Code)
	}

	longRangeReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback?start=2025-01-01T00:00:00Z&end=2026-06-01T00:00:00Z&project_id="+projectA, nil)
	_, err = api.usageFeedback(longRangeReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_range" {
		t.Fatalf("overlong range gave %d %s, want 400 invalid_range", p.Status, p.Code)
	}
}

func TestUsageFeedbackBreakdownValidatesDimensionLimitAndProjectAccess(t *testing.T) {
	api := &API{}
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=model&project_id="+projectB, nil)
	_, err := api.usageFeedbackBreakdown(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("unauthorized project_id gave %d %s, want 404 not_found", p.Status, p.Code)
	}

	badDimReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=unknown&project_id="+projectA, nil)
	_, err = api.usageFeedbackBreakdown(badDimReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_dimension" {
		t.Fatalf("bad dimension gave %d %s, want 400 invalid_dimension", p.Status, p.Code)
	}

	missingAttrKeyReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=attribution&project_id="+projectA, nil)
	_, err = api.usageFeedbackBreakdown(missingAttrKeyReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("attribution without key gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	badLimitReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/feedback/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=provider&limit=0&project_id="+projectA, nil)
	_, err = api.usageFeedbackBreakdown(badLimitReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_limit" {
		t.Fatalf("limit=0 gave %d %s, want 400 invalid_limit", p.Status, p.Code)
	}
}

func TestRequestAndUsageFiltersParseMultiTagAttributionAndSession(t *testing.T) {
	api := &API{}
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/requests?session_id=sess-42&attribution=team=core&attribution=env=prod&attribution=tier&attribution_match=any",
		nil,
	)
	rf, err := api.requestFilters(req, authz.Principal{AllProjects: true})
	if err != nil {
		t.Fatalf("requestFilters multi-tag + session_id: %v", err)
	}
	if rf.SessionID == nil || *rf.SessionID != "sess-42" {
		t.Fatalf("SessionID = %v, want sess-42", rf.SessionID)
	}
	if rf.AttributionMatch != "any" {
		t.Fatalf("AttributionMatch = %q, want any", rf.AttributionMatch)
	}
	if len(rf.Attributions) != 3 {
		t.Fatalf("len(Attributions) = %d, want 3", len(rf.Attributions))
	}
	if rf.Attributions[0].Key != "team" || rf.Attributions[0].Value == nil || *rf.Attributions[0].Value != "core" {
		t.Fatalf("Attributions[0] = %+v", rf.Attributions[0])
	}
	if rf.Attributions[2].Key != "tier" || rf.Attributions[2].Value != nil {
		t.Fatalf("Attributions[2] = %+v, want key-only tier", rf.Attributions[2])
	}

	// Usage filters also support session_id + legacy attribution_key/value + repeated attribution
	uReq := usageRequest(t, "start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&session_id=sess-42&attribution_key=team&attribution_value=core&attribution=env=prod")
	uf, err := usageFilters(uReq, authz.Principal{AllProjects: true})
	if err != nil {
		t.Fatalf("usageFilters multi-tag + session_id: %v", err)
	}
	if uf.SessionID == nil || *uf.SessionID != "sess-42" {
		t.Fatalf("usage SessionID = %v, want sess-42", uf.SessionID)
	}
	if len(uf.Attributions) != 2 {
		t.Fatalf("len(usage Attributions) = %d, want 2", len(uf.Attributions))
	}

	// Conflicting explicit session attribution value still returns 422
	conflictReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests?session_id=sess-1&attribution=session=sess-2", nil)
	_, err = api.requestFilters(conflictReq, authz.Principal{AllProjects: true})
	if p := usageProblem(t, err); p.Status != 422 || p.Code != "invalid_filter" {
		t.Fatalf("conflicting session gave %d %s, want 422 invalid_filter", p.Status, p.Code)
	}

	// Empty value after '=' is rejected as 400 invalid_filter
	badValReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests?attribution=team=", nil)
	_, err = api.requestFilters(badValReq, authz.Principal{AllProjects: true})
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("empty attribution value gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
}

func TestRequestFiltersParseSearchAndHasPayload(t *testing.T) {
	api := &API{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/requests?search=guardrail+blocked&has_payload=true", nil)
	for _, denied := range []authz.Principal{
		{AllProjects: true, Role: authz.RoleViewer},
		(authz.Principal{Kind: "machine", AllProjects: true}).Delegated([]authz.Operation{authz.Usage}, authz.RoleOwner),
	} {
		_, err := api.requestFilters(req, denied)
		if p := usageProblem(t, err); p.Status != http.StatusForbidden {
			t.Fatalf("search without read_payloads gave %d, want 403", p.Status)
		}
		metadata := httptest.NewRequest(http.MethodGet, "/api/v1/requests?has_payload=true", nil)
		if _, err := api.requestFilters(metadata, denied); err != nil {
			t.Fatalf("metadata-only filter: %v", err)
		}
	}
	reader := authz.Principal{AllProjects: true, Role: authz.RoleDeveloper}
	rf, err := api.requestFilters(req, reader)
	if err != nil {
		t.Fatalf("requestFilters search + has_payload: %v", err)
	}
	if rf.Search == nil || *rf.Search != "guardrail blocked" {
		t.Fatalf("Search = %v, want guardrail blocked", rf.Search)
	}
	if rf.HasPayload == nil || !*rf.HasPayload {
		t.Fatalf("HasPayload = %v, want true", rf.HasPayload)
	}

	badBoolReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests?has_payload=maybe", nil)
	_, err = api.requestFilters(badBoolReq, reader)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("bad has_payload gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	conflictReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests?search=refund&has_payload=false", nil)
	_, err = api.requestFilters(conflictReq, reader)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("search + has_payload=false gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
}

func TestParseBreakdownQuery(t *testing.T) {
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=model&limit=25&project_id="+projectA, nil)
	filters, dim, limit, err := parseBreakdownQuery(req, principal)
	if err != nil {
		t.Fatalf("parseBreakdownQuery: %v", err)
	}
	if dim != reports.DimensionModel {
		t.Fatalf("dimension = %q, want %q", dim, reports.DimensionModel)
	}
	if limit != 25 {
		t.Fatalf("limit = %d, want 25", limit)
	}
	if filters.Start.Format(time.RFC3339) != "2026-01-01T00:00:00Z" {
		t.Fatalf("start = %s, want 2026-01-01T00:00:00Z", filters.Start.Format(time.RFC3339))
	}

	// Default limit when omitted.
	defaultLimitReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=provider&project_id="+projectA, nil)
	_, dim, limit, err = parseBreakdownQuery(defaultLimitReq, principal)
	if err != nil {
		t.Fatalf("parseBreakdownQuery default limit: %v", err)
	}
	if dim != reports.DimensionProvider || limit != 50 {
		t.Fatalf("dim=%q limit=%d, want provider/50", dim, limit)
	}

	// Raw dimension value is forwarded without trimming.
	paddedDimReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=+model+&project_id="+projectA, nil)
	_, _, _, err = parseBreakdownQuery(paddedDimReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_dimension" {
		t.Fatalf("padded dimension gave %d %s, want 400 invalid_dimension", p.Status, p.Code)
	}

	// Invalid limit is rejected with 400 invalid_limit.
	badLimitReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=model&limit=0&project_id="+projectA, nil)
	_, _, _, err = parseBreakdownQuery(badLimitReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_limit" {
		t.Fatalf("bad limit gave %d %s, want 400 invalid_limit", p.Status, p.Code)
	}

	// Unauthorized project is rejected with 404 not_found.
	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&dimension=model&project_id="+projectB, nil)
	_, _, _, err = parseBreakdownQuery(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("unauthorized project gave %d %s, want 404 not_found", p.Status, p.Code)
	}
}

func TestParseGranularityQuery(t *testing.T) {
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	// Omitted or whitespace-only granularity defaults to hour.
	for _, query := range []string{
		"start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id=" + projectA,
		"start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&granularity=+++&project_id=" + projectA,
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/usage/time-series?"+query, nil)
		_, granularity, err := parseGranularityQuery(req, principal)
		if err != nil {
			t.Fatalf("parseGranularityQuery(%q): %v", query, err)
		}
		if granularity != reports.GranularityHour {
			t.Fatalf("granularity = %q, want %q", granularity, reports.GranularityHour)
		}
	}

	// Whitespace around a valid granularity is trimmed.
	dayReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/time-series?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&granularity=+day+&project_id="+projectA, nil)
	_, granularity, err := parseGranularityQuery(dayReq, principal)
	if err != nil {
		t.Fatalf("parseGranularityQuery day: %v", err)
	}
	if granularity != reports.GranularityDay {
		t.Fatalf("granularity = %q, want %q", granularity, reports.GranularityDay)
	}

	// Invalid granularity is rejected with 400 invalid_granularity.
	badReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/time-series?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&granularity=week&project_id="+projectA, nil)
	_, _, err = parseGranularityQuery(badReq, principal)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_granularity" {
		t.Fatalf("bad granularity gave %d %s, want 400 invalid_granularity", p.Status, p.Code)
	}

	// Unauthorized project is rejected with 404 not_found.
	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/time-series?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectB, nil)
	_, _, err = parseGranularityQuery(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("unauthorized project gave %d %s, want 404 not_found", p.Status, p.Code)
	}
}

type fakeKeyProjectRow struct {
	project *string
	err     error
}

func (r fakeKeyProjectRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if ptr, ok := dest[0].(**string); ok {
		*ptr = r.project
	}
	return nil
}

type fakeKeyProjectQueryer struct {
	row fakeKeyProjectRow
}

func (q fakeKeyProjectQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return q.row
}

func (q fakeKeyProjectQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query call")
}

func TestAuthorizeRequestProject(t *testing.T) {
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	keyID := "11111111-2222-7333-8444-555555555555"

	allProjects := authz.Principal{AllProjects: true, Role: authz.RoleViewer}
	scopedA := authz.Principal{Projects: map[string]string{projectA: authz.RoleViewer}}

	// Keyless request is allowed for AllProjects without querying DB.
	got, err := authorizeRequestProject(context.Background(), nil, allProjects, nil, "The request does not exist.")
	if err != nil || got != nil {
		t.Fatalf("keyless all-projects = (%v, %v), want (nil, nil)", got, err)
	}

	// Keyless request is rejected for scoped principal with caller's message.
	_, err = authorizeRequestProject(context.Background(), nil, scopedA, nil, "The request payload is not available.")
	if p := usageProblem(t, err); p.Status != http.StatusNotFound || p.Code != "not_found" || p.Detail != "The request payload is not available." {
		t.Fatalf("keyless scoped = %d %s %q, want 404 not_found payload message", p.Status, p.Code, p.Detail)
	}

	// Keyed request belonging to authorized project succeeds and returns keyProject.
	qA := fakeKeyProjectQueryer{row: fakeKeyProjectRow{project: &projectA}}
	got, err = authorizeRequestProject(context.Background(), qA, scopedA, &keyID, "The request does not exist.")
	if err != nil || got == nil || *got != projectA {
		t.Fatalf("authorized keyed request = (%v, %v), want (%s, nil)", got, err, projectA)
	}

	// Keyed request belonging to another project is rejected with 404 and caller's message.
	qB := fakeKeyProjectQueryer{row: fakeKeyProjectRow{project: &projectB}}
	_, err = authorizeRequestProject(context.Background(), qB, scopedA, &keyID, "The request payload is not available.")
	if p := usageProblem(t, err); p.Status != http.StatusNotFound || p.Code != "not_found" || p.Detail != "The request payload is not available." {
		t.Fatalf("unauthorized keyed request = %d %s %q, want 404 not_found payload message", p.Status, p.Code, p.Detail)
	}

	// Database errors from ReadKeyProject are propagated unchanged.
	dbErr := errors.New("db unavailable")
	qErr := fakeKeyProjectQueryer{row: fakeKeyProjectRow{err: dbErr}}
	_, err = authorizeRequestProject(context.Background(), qErr, allProjects, &keyID, "The request does not exist.")
	if !errors.Is(err, dbErr) {
		t.Fatalf("db error = %v, want %v", err, dbErr)
	}
}

func TestUsageGuardrailAnalyticsValidationAndProjectAccess(t *testing.T) {
	api := &API{}
	projectA := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	projectB := "bbbbbbbb-cccc-7ddd-8eee-ffffffffffff"
	principal := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}

	unauthReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/guardrails?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectB, nil)
	_, err := api.usageGuardrailAnalytics(unauthReq, principal)
	if p := usageProblem(t, err); p.Status != http.StatusNotFound || p.Code != "not_found" {
		t.Fatalf("unauthorized project_id gave %d %s, want 404 not_found", p.Status, p.Code)
	}

	for _, rawQuery := range []string{
		"guardrail_id=invalid%20id!",
		"outcome=unknown_outcome",
		"phase=invalid_phase",
		"action=invalid_action",
	} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/usage/guardrails?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectA+"&"+rawQuery, nil)
		_, err = api.usageGuardrailAnalytics(req, principal)
		if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_filter" {
			t.Fatalf("%s gave %d %s, want 400 invalid_filter", rawQuery, p.Status, p.Code)
		}
	}

	badGranularityReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/guardrails?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectA+"&granularity=week", nil)
	_, err = api.usageGuardrailAnalytics(badGranularityReq, principal)
	if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_granularity" {
		t.Fatalf("bad granularity gave %d %s, want 400 invalid_granularity", p.Status, p.Code)
	}

	badDimReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/guardrails/breakdown?start=2026-01-01T00:00:00Z&end=2026-01-02T00:00:00Z&project_id="+projectA+"&dimension=bogus", nil)
	_, err = api.usageGuardrailAnalyticsBreakdown(badDimReq, principal)
	if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_dimension" {
		t.Fatalf("bad dimension gave %d %s, want 400 invalid_dimension", p.Status, p.Code)
	}
}

func TestRequestFiltersGuardrailValidation(t *testing.T) {
	api := &API{}
	principal := authz.Principal{AllProjects: true}

	for _, outcome := range []string{"passed", "blocked", "redacted", "masked", "annotated", "monitored", "failed_open", "failed_closed", "skipped"} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/v1/requests?guardrail_id=pii-check&guardrail_outcome="+outcome, nil)
		rf, err := api.requestFilters(req, principal)
		if err != nil {
			t.Fatalf("valid guardrail_outcome=%q returned error: %v", outcome, err)
		}
		if rf.GuardrailID == nil || *rf.GuardrailID != "pii-check" {
			t.Fatalf("GuardrailID = %v, want pii-check", rf.GuardrailID)
		}
		if rf.GuardrailOutcome == nil || *rf.GuardrailOutcome != outcome {
			t.Fatalf("GuardrailOutcome = %v, want %s", rf.GuardrailOutcome, outcome)
		}
	}

	for _, rawQuery := range []string{
		"guardrail_id=bad%20check!",
		"guardrail_outcome=not_a_real_outcome",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/requests?"+rawQuery, nil)
		_, err := api.requestFilters(req, principal)
		if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_filter" {
			t.Fatalf("%s gave %d %s, want 400 invalid_filter", rawQuery, p.Status, p.Code)
		}
	}
}

func TestListTracesAndRequestSessionsValidation(t *testing.T) {
	api := &API{}
	projectA := "11111111-1111-1111-1111-111111111111"
	projectB := "22222222-2222-2222-2222-222222222222"
	scoped := authz.Principal{
		Projects: map[string]string{projectA: authz.RoleViewer},
	}
	global := authz.Principal{AllProjects: true}

	// Unauthorized project_id returns 404.
	for _, tc := range []struct {
		name string
		fn   func(*http.Request, authz.Principal) (any, error)
		path string
	}{
		{"traces", func(r *http.Request, p authz.Principal) (any, error) { return api.listTraces(r, p) }, "/api/v1/traces?project_id=" + projectB},
		{"sessions", func(r *http.Request, p authz.Principal) (any, error) { return api.listRequestSessions(r, p) }, "/api/v1/requests/sessions?project_id=" + projectB},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		_, err := tc.fn(req, scoped)
		if p := usageProblem(t, err); p.Status != http.StatusNotFound {
			t.Fatalf("%s unauthorized project_id gave %d %s, want 404", tc.name, p.Status, p.Code)
		}
	}

	// Malformed cursor returns 400 invalid_cursor.
	badTraceCursorReq := httptest.NewRequest(http.MethodGet, "/api/v1/traces?cursor=not-a-cursor", nil)
	if _, err := api.listTraces(badTraceCursorReq, global); err == nil {
		t.Fatal("expected error for malformed trace cursor")
	} else if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_cursor" {
		t.Fatalf("bad trace cursor gave %d %s, want 400 invalid_cursor", p.Status, p.Code)
	}

	// Non-hex trace cursor ID returns 400 invalid_cursor.
	nonHexCursor := usage.EncodeStringCursor(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), "not-a-32-char-hex-trace-id")
	badHexCursorReq := httptest.NewRequest(http.MethodGet, "/api/v1/traces?cursor="+url.QueryEscape(nonHexCursor), nil)
	if _, err := api.listTraces(badHexCursorReq, global); err == nil {
		t.Fatal("expected error for non-hex trace cursor")
	} else if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_cursor" {
		t.Fatalf("non-hex trace cursor gave %d %s, want 400 invalid_cursor", p.Status, p.Code)
	}

	badSessionCursorReq := httptest.NewRequest(http.MethodGet, "/api/v1/requests/sessions?cursor=not-a-cursor", nil)
	if _, err := api.listRequestSessions(badSessionCursorReq, global); err == nil {
		t.Fatal("expected error for malformed session cursor")
	} else if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_cursor" {
		t.Fatalf("bad session cursor gave %d %s, want 400 invalid_cursor", p.Status, p.Code)
	}

	// Invalid time range returns 400 invalid_range.
	badRange := "started_after=2026-05-02T00:00:00Z&started_before=2026-05-01T00:00:00Z"
	if _, err := api.listTraces(httptest.NewRequest(http.MethodGet, "/api/v1/traces?"+badRange, nil), global); err == nil {
		t.Fatal("expected error for invalid trace range")
	} else if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_range" {
		t.Fatalf("bad trace range gave %d %s, want 400 invalid_range", p.Status, p.Code)
	}
	if _, err := api.listRequestSessions(httptest.NewRequest(http.MethodGet, "/api/v1/requests/sessions?"+badRange, nil), global); err == nil {
		t.Fatal("expected error for invalid session range")
	} else if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_range" {
		t.Fatalf("bad session range gave %d %s, want 400 invalid_range", p.Status, p.Code)
	}

	// Valid string and trace cursors round-trip.
	at := time.Date(2026, 5, 1, 12, 30, 0, 123456000, time.UTC)
	traceHex := "0123456789abcdef0123456789abcdef"
	tc, err := param.TraceCursor(url.Values{"cursor": {usage.EncodeStringCursor(at, traceHex)}})
	if err != nil || tc == nil || !tc.At.Equal(at) || tc.ID != traceHex {
		t.Fatalf("TraceCursor = %+v, %v", tc, err)
	}
	sc, err := param.StringCursor(url.Values{"cursor": {usage.EncodeStringCursor(at, "chat-session-42")}})
	if err != nil || sc == nil || !sc.At.Equal(at) || sc.ID != "chat-session-42" {
		t.Fatalf("StringCursor = %+v, %v", sc, err)
	}
}

func TestIncludeJSONLPayloadsAuthorization(t *testing.T) {
	projectID := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	cases := []struct {
		name      string
		principal authz.Principal
		want      bool
	}{
		{
			name:      "viewer session denied",
			principal: authz.Principal{Kind: "user", AllProjects: true, Role: authz.RoleViewer},
			want:      false,
		},
		{
			name:      "project-scoped viewer session denied",
			principal: authz.Principal{Kind: "user", Role: authz.RoleViewer, Projects: map[string]string{projectID: authz.RoleViewer}},
			want:      false,
		},
		{
			name:      "usage-only management token denied",
			principal: (authz.Principal{Kind: "machine", AllProjects: true}).Delegated([]authz.Operation{authz.Usage}, authz.RoleOwner),
			want:      false,
		},
		{
			name:      "developer session allowed",
			principal: authz.Principal{Kind: "user", AllProjects: true, Role: authz.RoleDeveloper},
			want:      true,
		},
		{
			name:      "operator session allowed",
			principal: authz.Principal{Kind: "user", AllProjects: true, Role: authz.RoleOperator},
			want:      true,
		},
		{
			name:      "owner session allowed",
			principal: authz.Principal{Kind: "user", AllProjects: true, Role: authz.RoleOwner},
			want:      true,
		},
		{
			name:      "usage and read_payloads management token allowed",
			principal: (authz.Principal{Kind: "machine", AllProjects: true}).Delegated([]authz.Operation{authz.Usage, authz.ReadPayloads}, authz.RoleDeveloper),
			want:      true,
		},
		{
			name:      "viewer-created token with read_payloads scope denied",
			principal: (authz.Principal{Kind: "machine", AllProjects: true}).Delegated([]authz.Operation{authz.Usage, authz.ReadPayloads}, authz.RoleViewer),
			want:      false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := includeJSONLPayloads(tc.principal); got != tc.want {
				t.Fatalf("includeJSONLPayloads() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPayloadReadAuditItems(t *testing.T) {
	if got := payloadReadAuditItems(nil); len(got) != 0 {
		t.Fatalf("payloadReadAuditItems(nil) = %+v, want empty", got)
	}
	projectID := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	items := payloadReadAuditItems([]reports.JSONLExportPayloadRef{
		{RequestID: "req-1", ProjectID: &projectID},
		{RequestID: "req-2", ProjectID: nil},
	})
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].Action != "request.payload.read" || items[0].Resource != "request" || items[0].ID != "req-1" || items[0].Outcome != "success" || items[0].ProjectID == nil || *items[0].ProjectID != projectID {
		t.Fatalf("items[0] = %+v", items[0])
	}
	if items[1].Action != "request.payload.read" || items[1].Resource != "request" || items[1].ID != "req-2" || items[1].Outcome != "success" || items[1].ProjectID != nil {
		t.Fatalf("items[1] = %+v", items[1])
	}
}
