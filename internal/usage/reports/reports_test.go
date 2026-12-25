package reports

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func usageFilterRange(t *testing.T, start, end string) Filters {
	t.Helper()
	from, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		t.Fatalf("parse %q: %v", start, err)
	}
	to, err := time.Parse(time.RFC3339Nano, end)
	if err != nil {
		t.Fatalf("parse %q: %v", end, err)
	}
	return Filters{Start: from.UTC(), End: to.UTC(), Projects: AllProjects()}
}

func TestUsageReportsRejectUnknownGroupings(t *testing.T) {
	filters := usageFilterRange(t, "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z")
	key := "team"
	_, unknownDimension := ParseDimension("sideways", filters)
	_, unkeyedAttribution := ParseDimension(string(DimensionAttribution), filters)
	_, unknownGranularity := ParseGranularity("fortnight")
	cases := []struct {
		name, code, detail string
		err                error
	}{
		{"unknown dimension", "invalid_dimension", "Dimension must be", unknownDimension},
		{"attribution without its key", "invalid_filter", "The attribution breakdown requires the attribution_key filter.", unkeyedAttribution},
		{"unknown granularity", "invalid_granularity", "Granularity must be hour or day.", unknownGranularity},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := usageProblem(t, test.err)
			if got.Status != 400 || got.Code != test.code || !strings.HasPrefix(got.Detail, test.detail) {
				t.Fatalf("problem = %d %s %q, want 400 %s %q", got.Status, got.Code, got.Detail, test.code, test.detail)
			}
		})
	}
	filters.AttributionKey = &key
	if dimension, err := ParseDimension(string(DimensionAttribution), filters); err != nil || dimension != DimensionAttribution {
		t.Fatalf("attribution with its key = %q, %v", dimension, err)
	}
}

func TestUsageBreakdownDefaultsToRoute(t *testing.T) {
	dimension, err := ParseDimension("", Filters{})
	if err != nil || dimension != DimensionRoute {
		t.Fatalf("omitted dimension = %q, %v; want route", dimension, err)
	}
}

func TestOversizedExportIsUnprocessable(t *testing.T) {
	_, err := RequestCSV(make([]RequestSummary, 10001))
	got := usageProblem(t, err)
	if got.Status != 422 || got.Code != "export_too_large" {
		t.Fatalf("problem = %d %s, want 422 export_too_large", got.Status, got.Code)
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

func TestRequestFiltersApplyAttribution(t *testing.T) {
	key, value, bad := "team", "billing", "not a key!"
	if problem := usageProblem(t, RequestFilters{AttributionValue: &value}.Validate()); problem.Status != 400 || problem.Code != "invalid_filter" {
		t.Fatalf("value without key gave %d %s, want 400 invalid_filter", problem.Status, problem.Code)
	}
	if problem := usageProblem(t, RequestFilters{AttributionKey: &bad}.Validate()); problem.Status != 400 || problem.Code != "invalid_filter" {
		t.Fatalf("invalid key gave %d %s, want 400 invalid_filter", problem.Status, problem.Code)
	}
	filters := RequestFilters{AttributionKey: &key, AttributionValue: &value, Projects: AllProjects()}
	if err := filters.Validate(); err != nil {
		t.Fatalf("a valid attribution filter was rejected: %v", err)
	}
	var q filterQuery
	filters.push(&q)
	if got, want := q.sql(), " AND r.attribution ? $1 AND r.attribution->>$2 = $3"; got != want {
		t.Fatalf("sql = %q, want %q", got, want)
	}
	if len(q.args) != 3 || q.args[0] != key || q.args[1] != key || q.args[2] != value {
		t.Fatalf("args = %v", q.args)
	}
}

func TestRequestFiltersStatusClassAndIDs(t *testing.T) {
	statusCode := 502
	errorsClass := "errors"
	badClass := "3xx"
	if p := usageProblem(t, RequestFilters{StatusClass: &badClass}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("bad status_class gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
	if p := usageProblem(t, RequestFilters{StatusClass: &errorsClass, StatusCode: &statusCode}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("conflicting status filters gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
	if p := usageProblem(t, RequestFilters{TraceID: []byte{1, 2, 3}}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("short trace_id gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	reqID := "123e4567-e89b-12d3-a456-426614174000"
	traceBytes := make([]byte, 16)
	traceBytes[0] = 0xab
	traceBytes[15] = 0xcd
	projectID := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"

	for class, wantClause := range map[string]string{
		"2xx":    " AND r.status_code >= 200 AND r.status_code < 300",
		"4xx":    " AND r.status_code >= 400 AND r.status_code < 500",
		"5xx":    " AND r.status_code >= 500 AND r.status_code < 600",
		"errors": " AND (r.status_code >= 400 OR r.error_class IS NOT NULL)",
	} {
		c := class
		filters := RequestFilters{
			StatusClass: &c,
			TraceID:     traceBytes,
			RequestID:   &reqID,
			Projects:    OnlyProjects(projectID),
		}
		if err := filters.Validate(); err != nil {
			t.Fatalf("class %q validation failed: %v", class, err)
		}
		var q filterQuery
		filters.push(&q)
		sql := q.sql()
		if !strings.Contains(sql, "r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY($1::uuid[]))") {
			t.Fatalf("missing project scope in sql: %s", sql)
		}
		if !strings.Contains(sql, " AND r.id = $2::uuid") {
			t.Fatalf("missing request_id clause in sql: %s", sql)
		}
		if !strings.Contains(sql, " AND r.trace_id = $3") {
			t.Fatalf("missing trace_id clause in sql: %s", sql)
		}
		if !strings.Contains(sql, wantClause) {
			t.Fatalf("class %q sql = %q, want substring %q", class, sql, wantClause)
		}
		if len(q.args) != 3 {
			t.Fatalf("args len = %d, want 3", len(q.args))
		}
	}
}

func TestRequestFiltersCacheResult(t *testing.T) {
	bad := "cached"
	if p := usageProblem(t, RequestFilters{CacheResult: &bad}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("bad cache_result gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	anyHit := "any_hit"
	fAny := RequestFilters{CacheResult: &anyHit, Projects: AllProjects()}
	if err := fAny.Validate(); err != nil {
		t.Fatalf("any_hit validation failed: %v", err)
	}
	var qAny filterQuery
	fAny.push(&qAny)
	if got, want := qAny.sql(), " AND r.cache_result IN ('hit', 'semantic-hit')"; got != want {
		t.Fatalf("any_hit sql = %q, want %q", got, want)
	}
	if len(qAny.args) != 0 {
		t.Fatalf("any_hit args = %v, want empty", qAny.args)
	}

	for _, exact := range []string{"hit", "semantic-hit", "miss", "bypass"} {
		v := exact
		f := RequestFilters{CacheResult: &v, Projects: AllProjects()}
		if err := f.Validate(); err != nil {
			t.Fatalf("cache_result=%q validation failed: %v", exact, err)
		}
		var q filterQuery
		f.push(&q)
		if got, want := q.sql(), " AND r.cache_result = $1"; got != want {
			t.Fatalf("cache_result=%q sql = %q, want %q", exact, got, want)
		}
		if len(q.args) != 1 || q.args[0] != exact {
			t.Fatalf("cache_result=%q args = %v, want [%s]", exact, q.args, exact)
		}
	}
}
