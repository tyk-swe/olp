package reports

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/management"
)

func TestTraceAndSessionOpenAPIContracts(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(management.Document, &doc); err != nil {
		t.Fatalf("unmarshal management.Document: %v", err)
	}

	assertStructMatchesSchema(t, doc.Components.Schemas, "TraceSpanItem", reflect.TypeFor[TraceSpanItem]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "TraceTotals", reflect.TypeFor[TraceTotals]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "TraceListItem", reflect.TypeFor[TraceListItem]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "TraceResponse", reflect.TypeFor[TraceResponse]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "SessionSummaryResponse", reflect.TypeFor[SessionSummary]())
	for _, listSchema := range []string{"TraceListResponse", "RequestSessionListResponse"} {
		if _, ok := doc.Components.Schemas[listSchema]; !ok {
			t.Fatalf("missing schema %s in management.json", listSchema)
		}
	}
}

func TestNormalizeTraceLimits(t *testing.T) {
	req, span := normalizeTraceLimits(0, 0)
	if req != DefaultTraceRequestLimit || span != DefaultTraceSpanLimit {
		t.Fatalf("default limits = (%d, %d), want (%d, %d)", req, span, DefaultTraceRequestLimit, DefaultTraceSpanLimit)
	}
	req, span = normalizeTraceLimits(9999, 9999)
	if req != DefaultTraceRequestLimit || span != DefaultTraceSpanLimit {
		t.Fatalf("capped limits = (%d, %d), want (%d, %d)", req, span, DefaultTraceRequestLimit, DefaultTraceSpanLimit)
	}
	req, span = normalizeTraceLimits(25, 40)
	if req != 25 || span != 40 {
		t.Fatalf("custom limits = (%d, %d), want (25, 40)", req, span)
	}
}

func TestSpanDurationMSAndWallDuration(t *testing.T) {
	if got := spanDurationMS("1700000000100000000", "1700000000350000000"); got != 250 {
		t.Fatalf("spanDurationMS = %d, want 250", got)
	}
	// Clock skew: end before start clamps to 0.
	if got := spanDurationMS("1700000000500000000", "1700000000100000000"); got != 0 {
		t.Fatalf("skewed spanDurationMS = %d, want 0", got)
	}
	if got := spanDurationMS("not-a-number", "100"); got != 0 {
		t.Fatalf("invalid spanDurationMS = %d, want 0", got)
	}

	reqStart := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	reqEnd := reqStart.Add(400 * time.Millisecond)
	spanStart := "1777629599900000000" // 100ms before reqStart
	spanEnd := "1777629600700000000"   // 700ms after reqStart
	wall := computeWallDurationMS(&reqStart, &reqEnd, &spanStart, &spanEnd)
	if wall == nil || *wall != 800 {
		t.Fatalf("computeWallDurationMS = %v, want 800", wall)
	}

	// Skewed timestamps clamp to 0.
	earlyEnd := reqStart.Add(-50 * time.Millisecond)
	skewed := computeWallDurationMS(&reqStart, &earlyEnd, nil, nil)
	if skewed == nil || *skewed != 0 {
		t.Fatalf("skewed wall duration = %v, want 0", skewed)
	}
}

func TestTraceSpanPreservesIntegerAttributes(t *testing.T) {
	t.Parallel()
	var span TraceSpanItem
	err := span.decodeAttributes([]byte(`{"gen_ai.usage.input_tokens":9007199254740993,"gen_ai.usage.output_tokens":9223372036854775807,"http.response.status_code":200}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(span.Attributes)
	if err != nil {
		t.Fatal(err)
	}
	if span.InputTokens == nil || *span.InputTokens != 9007199254740993 ||
		span.OutputTokens == nil || *span.OutputTokens != 9223372036854775807 ||
		span.HTTPStatus == nil || *span.HTTPStatus != 200 ||
		!strings.Contains(string(got), "9007199254740993") || !strings.Contains(string(got), "9223372036854775807") {
		t.Fatalf("trace span lost integer precision: %s", got)
	}
}

func TestBuildTraceSpanFilterScopesProjects(t *testing.T) {
	traceID := make([]byte, 16)
	projA := "11111111-1111-1111-1111-111111111111"
	projB := "22222222-2222-2222-2222-222222222222"

	var allQ filterQuery
	buildTraceSpanFilter(&allQ, traceID, AllProjects(), nil)
	if strings.Contains(allQ.sql(), "project_id") {
		t.Fatalf("AllProjects unexpectedly filtered project_id: %s", allQ.sql())
	}

	var scopedQ filterQuery
	buildTraceSpanFilter(&scopedQ, traceID, OnlyProjects(projA, projB), &projA)
	if !strings.Contains(scopedQ.sql(), "s.project_id = ANY(") || !strings.Contains(scopedQ.sql(), "s.project_id = $3::uuid") {
		t.Fatalf("scoped SQL missing project predicates: %s", scopedQ.sql())
	}
	if len(scopedQ.args) != 3 {
		t.Fatalf("scoped args len = %d, want 3", len(scopedQ.args))
	}
}

func TestReadTraceAndSessionValidation(t *testing.T) {
	if _, err := ReadTrace(t.Context(), nil, []byte("short"), TraceQueryOptions{}); err == nil {
		t.Fatal("expected error for short trace ID")
	} else {
		p := usageProblem(t, err)
		if p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("problem = %d %s, want 400 invalid_filter", p.Status, p.Code)
		}
	}

	if _, err := ReadSessionSummary(t.Context(), nil, "   ", RequestFilters{}); err == nil {
		t.Fatal("expected error for blank session ID")
	} else {
		p := usageProblem(t, err)
		if p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("problem = %d %s, want 400 invalid_filter", p.Status, p.Code)
		}
	}
}

func TestBoundedCollectionFiltersDefaultsWindow(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)

	unbounded := boundedCollectionFilters(RequestFilters{}, now)
	if unbounded.StartedAfter == nil || !unbounded.StartedAfter.Equal(now.Add(-DefaultCollectionWindow)) {
		t.Fatalf("default StartedAfter = %v, want %v", unbounded.StartedAfter, now.Add(-DefaultCollectionWindow))
	}

	before := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	beforeOnly := boundedCollectionFilters(RequestFilters{StartedBefore: &before}, now)
	if beforeOnly.StartedAfter == nil || !beforeOnly.StartedAfter.Equal(before.Add(-DefaultCollectionWindow)) {
		t.Fatalf("before-anchored StartedAfter = %v, want %v", beforeOnly.StartedAfter, before.Add(-DefaultCollectionWindow))
	}

	explicitAfter := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	explicit := boundedCollectionFilters(RequestFilters{StartedAfter: &explicitAfter}, now)
	if explicit.StartedAfter == nil || !explicit.StartedAfter.Equal(explicitAfter) {
		t.Fatalf("explicit StartedAfter = %v, want %v", explicit.StartedAfter, explicitAfter)
	}
}

func TestBuildListTracesQueryScopingAndJoins(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	projA := "11111111-1111-1111-1111-111111111111"
	errorsClass := "errors"
	route := "support-agent"
	cursorAt := now.Add(-5 * time.Minute)
	cursor := &usage.Cursor{At: cursorAt, ID: "0123456789abcdef0123456789abcdef"}

	// Errors-only filter uses FULL OUTER JOIN and filters combined error_count > 0.
	errQ := buildListTracesQuery(RequestFilters{
		Projects:    OnlyProjects(projA),
		ProjectID:   &projA,
		StatusClass: &errorsClass,
	}, cursor, 25, now)
	errSQL := errQ.sql()
	if !strings.Contains(errSQL, "FULL OUTER JOIN span_agg") {
		t.Fatalf("expected FULL OUTER JOIN for errors-only query: %s", errSQL)
	}
	if !strings.Contains(errSQL, "AND error_count > 0") {
		t.Fatalf("expected error_count > 0 predicate: %s", errSQL)
	}
	if !strings.Contains(errSQL, "s.project_id = ANY(") || !strings.Contains(errSQL, "r.api_key_id IN (SELECT id FROM olp.api_keys") {
		t.Fatalf("expected project scope on both requests and spans: %s", errSQL)
	}
	if !strings.Contains(errSQL, "(latest_activity_at, trace_id_hex) < (") {
		t.Fatalf("expected cursor predicate: %s", errSQL)
	}

	// Route filter is request-only and switches to LEFT JOIN with correlated span_agg.
	routeQ := buildListTracesQuery(RequestFilters{
		Projects: AllProjects(),
		Route:    &route,
	}, nil, 50, now)
	routeSQL := routeQ.sql()
	if !strings.Contains(routeSQL, "LEFT JOIN span_agg") {
		t.Fatalf("expected LEFT JOIN for route-filtered query: %s", routeSQL)
	}
	if !strings.Contains(routeSQL, "s.trace_id IN (SELECT trace_id FROM req_agg)") {
		t.Fatalf("expected correlated span filter for route-filtered query: %s", routeSQL)
	}
}

func TestBuildListSessionsQueryScopingAndCursor(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	projA := "11111111-1111-1111-1111-111111111111"
	cursor := &usage.Cursor{At: now.Add(-10 * time.Minute), ID: "chat-sess-99"}

	q := buildListSessionsQuery(RequestFilters{
		Projects:  OnlyProjects(projA),
		ProjectID: &projA,
	}, cursor, 20, now)
	sql := q.sql()
	for _, want := range []string{
		"r.attribution ? 'session'",
		"NULLIF(r.attribution->>'session', '') IS NOT NULL",
		"GROUP BY r.attribution->>'session'",
		"(last_completed_at, session_id) < (",
		"ORDER BY last_completed_at DESC, session_id DESC",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("ListSessions SQL missing %q:\n%s", want, sql)
		}
	}
}

func TestListTracesAndSessionsRejectInvalidRanges(t *testing.T) {
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	after := now
	before := now.Add(-time.Hour)
	bad := RequestFilters{StartedAfter: &after, StartedBefore: &before}

	if _, _, err := ListTraces(t.Context(), nil, bad, nil, 50, now); err == nil {
		t.Fatal("expected invalid_range error from ListTraces")
	} else if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_range" {
		t.Fatalf("ListTraces problem = %d %s, want 400 invalid_range", p.Status, p.Code)
	}

	if _, _, err := ListSessions(t.Context(), nil, bad, nil, 50, now); err == nil {
		t.Fatal("expected invalid_range error from ListSessions")
	} else if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_range" {
		t.Fatalf("ListSessions problem = %d %s, want 400 invalid_range", p.Status, p.Code)
	}
}
