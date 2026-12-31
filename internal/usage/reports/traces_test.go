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

func ptr[T any](v T) *T {
	return &v
}

func TestSummarizeTraceRequestsParity(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	t.Run("empty", func(t *testing.T) {
		got, err := summarizeTraceRequests(nil)
		if err != nil {
			t.Fatalf("summarizeTraceRequests(nil): %v", err)
		}
		if got.count != 0 || got.errors != 0 || got.minStart != nil || got.maxEnd != nil ||
			got.estimatedCost != nil || got.charge != nil || got.currency != nil || got.unpriced {
			t.Fatalf("unexpected non-zero totals for empty requests: %+v", got)
		}
	})

	t.Run("decimals_errors_currency_unpriced_and_completed_fallback", func(t *testing.T) {
		reqs := []RequestListItem{
			{
				StartedAt:      base.Add(100 * time.Millisecond),
				CompletedAt:    ptr(base.Add(350 * time.Millisecond)),
				StatusCode:     ptr(int32(200)),
				TotalLatencyMS: ptr(int64(250)),
				TokenTotals: TokenTotals{
					InputTokens:       ptr(int64(100)),
					OutputTokens:      ptr(int64(50)),
					CachedInputTokens: ptr(int64(10)),
				},
				EstimatedCost: ptr("0.0100"),
				Charge:        ptr("0.0150"),
				Currency:      ptr("EUR"),
				Unpriced:      ptr(false),
			},
			{
				// CompletedAt is nil -> falls back to StartedAt + TotalLatencyMS (600ms -> base+800ms).
				// Both status >= 400 and error_class set -> counted as 1 error.
				StartedAt:      base.Add(200 * time.Millisecond),
				StatusCode:     ptr(int32(502)),
				ErrorClass:     ptr("upstream_error"),
				TotalLatencyMS: ptr(int64(600)),
				TokenTotals: TokenTotals{
					InputTokens:       ptr(int64(200)),
					OutputTokens:      ptr(int64(10)),
					CachedInputTokens: ptr(int64(5)),
				},
				EstimatedCost: ptr("0.02"),
				Charge:        nil, // partial null charge
				Currency:      ptr("USD "),
				Unpriced:      ptr(true),
			},
			{
				// Error via error_class only (status_code nil), no usage facts at all.
				StartedAt:  base,
				ErrorClass: ptr("timeout"),
			},
		}

		got, err := summarizeTraceRequests(reqs)
		if err != nil {
			t.Fatalf("summarizeTraceRequests: %v", err)
		}
		if got.count != 3 {
			t.Fatalf("count = %d, want 3", got.count)
		}
		if got.errors != 2 {
			t.Fatalf("errors = %d, want 2", got.errors)
		}
		if got.minStart == nil || !got.minStart.Equal(base) {
			t.Fatalf("minStart = %v, want %v", got.minStart, base)
		}
		wantMaxEnd := base.Add(800 * time.Millisecond)
		if got.maxEnd == nil || !got.maxEnd.Equal(wantMaxEnd) {
			t.Fatalf("maxEnd = %v, want %v", got.maxEnd, wantMaxEnd)
		}
		if got.inputTokens != 300 || got.outputTokens != 60 || got.cachedInputTokens != 15 {
			t.Fatalf("tokens = (%d, %d, %d), want (300, 60, 15)", got.inputTokens, got.outputTokens, got.cachedInputTokens)
		}
		// Preserves PostgreSQL numeric scale: max(scale(0.0100), scale(0.02)) == 4 -> "0.0300".
		if got.estimatedCost == nil || *got.estimatedCost != "0.0300" {
			t.Fatalf("estimatedCost = %v, want 0.0300", got.estimatedCost)
		}
		if got.charge == nil || *got.charge != "0.0150" {
			t.Fatalf("charge = %v, want 0.0150", got.charge)
		}
		if got.currency == nil || *got.currency != "USD" {
			t.Fatalf("currency = %v, want USD", got.currency)
		}
		if !got.unpriced {
			t.Fatal("unpriced = false, want true")
		}
	})

	t.Run("all_null_costs_return_nil", func(t *testing.T) {
		reqs := []RequestListItem{
			{StartedAt: base, StatusCode: ptr(int32(200))},
			{StartedAt: base.Add(time.Second), StatusCode: ptr(int32(200))},
		}
		got, err := summarizeTraceRequests(reqs)
		if err != nil {
			t.Fatalf("summarizeTraceRequests: %v", err)
		}
		if got.estimatedCost != nil || got.charge != nil || got.currency != nil {
			t.Fatalf("expected nil costs and currency, got cost=%v charge=%v currency=%v", got.estimatedCost, got.charge, got.currency)
		}
	})

	t.Run("clock_skew_clamps_wall_duration_to_zero", func(t *testing.T) {
		reqs := []RequestListItem{
			{
				StartedAt:   base,
				CompletedAt: ptr(base.Add(-200 * time.Millisecond)),
				StatusCode:  ptr(int32(200)),
			},
		}
		got, err := summarizeTraceRequests(reqs)
		if err != nil {
			t.Fatalf("summarizeTraceRequests: %v", err)
		}
		wall := computeWallDurationMS(got.minStart, got.maxEnd, nil, nil)
		if wall == nil || *wall != 0 {
			t.Fatalf("wall duration = %v, want 0", wall)
		}
	})

	t.Run("zero_scale_and_trailing_zero_decimals", func(t *testing.T) {
		reqs := []RequestListItem{
			{StartedAt: base, EstimatedCost: ptr("0.0000"), Charge: ptr("10")},
			{StartedAt: base, EstimatedCost: ptr("0.0000"), Charge: ptr("5")},
		}
		got, err := summarizeTraceRequests(reqs)
		if err != nil {
			t.Fatalf("summarizeTraceRequests: %v", err)
		}
		if got.estimatedCost == nil || *got.estimatedCost != "0.0000" {
			t.Fatalf("estimatedCost = %v, want 0.0000", got.estimatedCost)
		}
		if got.charge == nil || *got.charge != "15" {
			t.Fatalf("charge = %v, want 15", got.charge)
		}
	})
}

func TestSummarizeTraceSpansParity(t *testing.T) {
	t.Parallel()

	makeSpan := func(start, end string, status int16, rawAttrs string) TraceSpanItem {
		span := TraceSpanItem{
			StartedNanos: start,
			EndedNanos:   end,
			Status:       status,
		}
		if err := span.decodeAttributes([]byte(rawAttrs)); err != nil {
			t.Fatalf("decodeAttributes(%s): %v", rawAttrs, err)
		}
		return span
	}

	spans := []TraceSpanItem{
		// Numeric JSON values + shorter digit string to verify numeric (not lexicographic) min/max.
		makeSpan("900000000", "1200000000", 1, `{"gen_ai.usage.input_tokens":120,"gen_ai.usage.output_tokens":45}`),
		// Digit-only string attributes (must match PG regex ^[0-9]+$).
		makeSpan("1000000000", "1800000000", 2, `{"gen_ai.usage.input_tokens":"80","gen_ai.usage.output_tokens":"25"}`),
		// Invalid values: negative, float, non-digit string, padded string -> all ignored as 0.
		makeSpan("1100000000", "1500000000", 0, `{"gen_ai.usage.input_tokens":-10,"gen_ai.usage.output_tokens":"12.5"}`),
		makeSpan("1200000000", "1600000000", 2, `{"gen_ai.usage.input_tokens":" 50 ","gen_ai.usage.output_tokens":"abc"}`),
	}

	otlpOnly := summarizeTraceSpans(spans, true)
	if otlpOnly.count != 4 {
		t.Fatalf("count = %d, want 4", otlpOnly.count)
	}
	if otlpOnly.errors != 2 {
		t.Fatalf("errors = %d, want 2", otlpOnly.errors)
	}
	if otlpOnly.minNanos == nil || *otlpOnly.minNanos != "900000000" {
		t.Fatalf("minNanos = %v, want 900000000", otlpOnly.minNanos)
	}
	if otlpOnly.maxNanos == nil || *otlpOnly.maxNanos != "1800000000" {
		t.Fatalf("maxNanos = %v, want 1800000000", otlpOnly.maxNanos)
	}
	if otlpOnly.inputTokens != 200 || otlpOnly.outputTokens != 70 {
		t.Fatalf("OTLP-only tokens = (%d, %d), want (200, 70)", otlpOnly.inputTokens, otlpOnly.outputTokens)
	}

	withRequests := summarizeTraceSpans(spans, false)
	if withRequests.count != 4 || withRequests.errors != 2 {
		t.Fatalf("withRequests count/errors = (%d, %d), want (4, 2)", withRequests.count, withRequests.errors)
	}
	if withRequests.inputTokens != 0 || withRequests.outputTokens != 0 {
		t.Fatalf("withRequests tokens = (%d, %d), want (0, 0)", withRequests.inputTokens, withRequests.outputTokens)
	}
}

func TestBuildTraceSpanTotalsQueryGatesRegexParsing(t *testing.T) {
	t.Parallel()
	traceID := make([]byte, 16)

	withTokens := buildTraceSpanTotalsQuery(traceID, AllProjects(), nil, true)
	if !strings.Contains(withTokens.sql(), "gen_ai.usage.input_tokens") || !strings.Contains(withTokens.sql(), "gen_ai.usage.output_tokens") {
		t.Fatalf("expected token regex expressions when includeTokens=true: %s", withTokens.sql())
	}

	withoutTokens := buildTraceSpanTotalsQuery(traceID, AllProjects(), nil, false)
	if strings.Contains(withoutTokens.sql(), "gen_ai.usage.input_tokens") || strings.Contains(withoutTokens.sql(), "gen_ai.usage.output_tokens") {
		t.Fatalf("unexpected token regex expressions when includeTokens=false: %s", withoutTokens.sql())
	}
}
