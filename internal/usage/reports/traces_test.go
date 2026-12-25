package reports

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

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
	assertStructMatchesSchema(t, doc.Components.Schemas, "TraceResponse", reflect.TypeFor[TraceResponse]())
	assertStructMatchesSchema(t, doc.Components.Schemas, "SessionSummaryResponse", reflect.TypeFor[SessionSummary]())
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
