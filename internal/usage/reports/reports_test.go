package reports

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
	_, err := RequestCSV(make([]RequestExportRow, 10001))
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

func TestMultiTagAttributionFiltersSQLAndValidation(t *testing.T) {
	core, prod, sess := "core", "prod", "sess-9"
	// AND mode (default) with session_id
	andFilters := RequestFilters{
		Attributions: []AttributionFilter{
			{Key: "team", Value: &core},
			{Key: "env", Value: &prod},
		},
		AttributionMatch: AttributionMatchAll,
		SessionID:        &sess,
		Projects:         AllProjects(),
	}
	if err := andFilters.Validate(); err != nil {
		t.Fatalf("valid AND multi-tag filter rejected: %v", err)
	}
	var qAnd filterQuery
	andFilters.push(&qAnd)
	wantAnd := " AND r.attribution ? $1 AND r.attribution->>$2 = $3 AND r.attribution ? $4 AND r.attribution->>$5 = $6 AND r.attribution ? 'session' AND r.attribution->>'session' = $7"
	if qAnd.sql() != wantAnd {
		t.Fatalf("AND sql = %q, want %q", qAnd.sql(), wantAnd)
	}
	if len(qAnd.args) != 7 || qAnd.args[0] != "team" || qAnd.args[2] != "core" || qAnd.args[3] != "env" || qAnd.args[5] != "prod" || qAnd.args[6] != "sess-9" {
		t.Fatalf("AND args = %v", qAnd.args)
	}

	// OR mode with key-only tag + value tag + session_id (session_id stays ANDed)
	orFilters := RequestFilters{
		Attributions: []AttributionFilter{
			{Key: "team", Value: &core},
			{Key: "tier"},
		},
		AttributionMatch: AttributionMatchAny,
		SessionID:        &sess,
		Projects:         AllProjects(),
	}
	if err := orFilters.Validate(); err != nil {
		t.Fatalf("valid OR multi-tag filter rejected: %v", err)
	}
	var qOr filterQuery
	orFilters.push(&qOr)
	wantOr := " AND ((r.attribution ? $1 AND r.attribution->>$2 = $3) OR r.attribution ? $4) AND r.attribution ? 'session' AND r.attribution->>'session' = $5"
	if qOr.sql() != wantOr {
		t.Fatalf("OR sql = %q, want %q", qOr.sql(), wantOr)
	}
	if len(qOr.args) != 5 || qOr.args[0] != "team" || qOr.args[2] != "core" || qOr.args[3] != "tier" || qOr.args[4] != "sess-9" {
		t.Fatalf("OR args = %v", qOr.args)
	}

	// Reject invalid match mode
	if p := usageProblem(t, RequestFilters{AttributionMatch: "xor"}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("invalid match gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
	// Reject more than MaxAttributionFilters
	tooMany := make([]AttributionFilter, MaxAttributionFilters+1)
	for i := range tooMany {
		tooMany[i] = AttributionFilter{Key: "team"}
	}
	if p := usageProblem(t, RequestFilters{Attributions: tooMany}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("too many attributions gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
	// Reject invalid key or empty value
	empty := ""
	if p := usageProblem(t, RequestFilters{Attributions: []AttributionFilter{{Key: "team", Value: &empty}}}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("empty value gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}
}

func TestRequestFiltersSessionPredicateUsesIndexLiteral(t *testing.T) {
	sessionKey, sessionVal := "session", "sess-42"
	teamKey, teamVal := "team", "billing"

	cases := []struct {
		name     string
		filters  RequestFilters
		wantSQL  string
		wantArgs []any
	}{
		{
			name:     "session_id filter",
			filters:  RequestFilters{SessionID: &sessionVal, Projects: AllProjects()},
			wantSQL:  " AND r.attribution ? 'session' AND r.attribution->>'session' = $1",
			wantArgs: []any{"sess-42"},
		},
		{
			name:     "attribution_key session with value",
			filters:  RequestFilters{AttributionKey: &sessionKey, AttributionValue: &sessionVal, Projects: AllProjects()},
			wantSQL:  " AND r.attribution ? 'session' AND r.attribution->>'session' = $1",
			wantArgs: []any{"sess-42"},
		},
		{
			name:     "attribution_key session key-only",
			filters:  RequestFilters{AttributionKey: &sessionKey, Projects: AllProjects()},
			wantSQL:  " AND r.attribution ? 'session'",
			wantArgs: nil,
		},
		{
			name: "multi-tag OR with session and non-session",
			filters: RequestFilters{
				Attributions: []AttributionFilter{
					{Key: "session", Value: &sessionVal},
					{Key: teamKey, Value: &teamVal},
				},
				AttributionMatch: AttributionMatchAny,
				Projects:         AllProjects(),
			},
			wantSQL:  " AND ((r.attribution ? 'session' AND r.attribution->>'session' = $1) OR (r.attribution ? $2 AND r.attribution->>$3 = $4))",
			wantArgs: []any{"sess-42", "team", "team", "billing"},
		},
		{
			name:     "non-session attribution remains parameterized",
			filters:  RequestFilters{AttributionKey: &teamKey, AttributionValue: &teamVal, Projects: AllProjects()},
			wantSQL:  " AND r.attribution ? $1 AND r.attribution->>$2 = $3",
			wantArgs: []any{"team", "team", "billing"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.filters.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			var q filterQuery
			tc.filters.push(&q)
			if got := q.sql(); got != tc.wantSQL {
				t.Fatalf("sql = %q, want %q", got, tc.wantSQL)
			}
			if len(q.args) != len(tc.wantArgs) {
				t.Fatalf("args = %v (len %d), want %v (len %d)", q.args, len(q.args), tc.wantArgs, len(tc.wantArgs))
			}
			for i := range tc.wantArgs {
				if q.args[i] != tc.wantArgs[i] {
					t.Fatalf("args[%d] = %v, want %v (all args=%v)", i, q.args[i], tc.wantArgs[i], q.args)
				}
			}
		})
	}
}

func TestAttributionBreakdownDeterminismWithMultiTagFilters(t *testing.T) {
	base := usageFilterRange(t, "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z")
	core, prod := "core", "prod"

	// Single attribution tag without explicit attribution_key works
	single := base
	single.Attributions = []AttributionFilter{{Key: "team", Value: &core}}
	if dim, err := ParseDimension(string(DimensionAttribution), single); err != nil || dim != DimensionAttribution {
		t.Fatalf("single attribution tag breakdown = %q, %v", dim, err)
	}

	// Multiple attribution tags without explicit attribution_key is rejected
	multi := base
	multi.Attributions = []AttributionFilter{{Key: "team", Value: &core}, {Key: "env", Value: &prod}}
	_, err := ParseDimension(string(DimensionAttribution), multi)
	if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("multi attribution without attribution_key gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	// Multiple attribution tags WITH explicit attribution_key succeeds
	key := "team"
	multi.AttributionKey = &key
	if dim, err := ParseDimension(string(DimensionAttribution), multi); err != nil || dim != DimensionAttribution {
		t.Fatalf("multi attribution with explicit attribution_key = %q, %v", dim, err)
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

type recordingQueryer struct {
	queries []string
}

func (r *recordingQueryer) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	r.queries = append(r.queries, sql)
	return emptyRows{}, nil
}

func (r *recordingQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	r.queries = append(r.queries, sql)
	return errRow{err: pgx.ErrNoRows}
}

type emptyRows struct {
	pgx.Rows
}

func (emptyRows) Close()     {}
func (emptyRows) Err() error { return nil }
func (emptyRows) Next() bool { return false }

type errRow struct{ err error }

func (e errRow) Scan(_ ...any) error { return e.err }

func TestListRequestsProjectionOmitsHeavyJSONB(t *testing.T) {
	key, val := "session", "sess-123"
	rec := &recordingQueryer{}
	items, next, err := ListRequests(t.Context(), rec, RequestFilters{
		AttributionKey:   &key,
		AttributionValue: &val,
		Projects:         AllProjects(),
	}, nil, 50)
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if len(items) != 0 || next != nil {
		t.Fatalf("unexpected items=%d next=%v", len(items), next)
	}
	if len(rec.queries) != 1 {
		t.Fatalf("recorded %d queries, want 1", len(rec.queries))
	}
	selectFrom, whereClause, ok := strings.Cut(rec.queries[0], " WHERE true")
	if !ok {
		t.Fatalf("missing WHERE true clause in SQL: %s", rec.queries[0])
	}
	for _, forbidden := range []string{"guardrail_decisions", "r.attribution,", "container_sessions", "jsonb_array_elements"} {
		if strings.Contains(selectFrom, forbidden) {
			t.Errorf("ListRequests SELECT/FROM unexpectedly contains %q:\n%s", forbidden, selectFrom)
		}
	}
	if !strings.Contains(selectFrom, "NULLIF(r.attribution->>'session', '')") {
		t.Errorf("ListRequests SELECT/FROM missing scalar session_id projection:\n%s", selectFrom)
	}
	if !strings.Contains(whereClause, "r.attribution ?") || !strings.Contains(whereClause, "r.attribution->>") {
		t.Errorf("ListRequests WHERE clause lost attribution filtering:\n%s", whereClause)
	}
}

func TestReadRequestExportProjectionOmitsGuardrailDecisions(t *testing.T) {
	rec := &recordingQueryer{}
	items, err := ReadRequestExport(t.Context(), rec, RequestFilters{Projects: AllProjects()})
	if err != nil {
		t.Fatalf("ReadRequestExport: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("unexpected items=%d", len(items))
	}
	if len(rec.queries) != 1 {
		t.Fatalf("recorded %d queries, want 1", len(rec.queries))
	}
	sql := rec.queries[0]
	if strings.Contains(sql, "guardrail_decisions") {
		t.Errorf("ReadRequestExport unexpectedly selects guardrail_decisions:\n%s", sql)
	}
	if !strings.Contains(sql, "NULLIF(r.attribution->>'session', '')") {
		t.Errorf("ReadRequestExport missing session projection:\n%s", sql)
	}
	if !strings.Contains(sql, "u.container_sessions") {
		t.Errorf("ReadRequestExport missing container_sessions projection:\n%s", sql)
	}
	if strings.Contains(sql, "r.attribution,") {
		t.Errorf("ReadRequestExport should not select full r.attribution map:\n%s", sql)
	}
}

func TestRequestPageQueriesUseSetBasedCTEs(t *testing.T) {
	t.Run("ListRequests unfiltered uses matched_requests and set-based CTEs", func(t *testing.T) {
		rec := &recordingQueryer{}
		if _, _, err := ListRequests(t.Context(), rec, RequestFilters{Projects: AllProjects()}, nil, 50); err != nil {
			t.Fatalf("ListRequests: %v", err)
		}
		sql := rec.queries[0]
		for _, required := range []string{
			"WITH matched_requests AS MATERIALIZED",
			"usage_totals AS MATERIALIZED",
			"GROUP BY f.request_id, f.request_started_at",
			"feedback_totals AS MATERIALIZED",
			"GROUP BY rf.request_id, rf.request_started_at",
			"ORDER BY r.started_at DESC, r.id DESC",
		} {
			if !strings.Contains(sql, required) {
				t.Errorf("ListRequests missing %q:\n%s", required, sql)
			}
		}
		for _, forbidden := range []string{"LEFT JOIN LATERAL", "container_sessions", "jsonb_agg("} {
			if strings.Contains(sql, forbidden) {
				t.Errorf("ListRequests unexpectedly contains %q:\n%s", forbidden, sql)
			}
		}
	})

	t.Run("ListRequests feedback range filters scan request_feedback once via feedback_agg", func(t *testing.T) {
		rec := &recordingQueryer{}
		minScore, maxScore := 1.0, 5.0
		if _, _, err := ListRequests(t.Context(), rec, RequestFilters{
			Projects:    AllProjects(),
			FeedbackMin: &minScore,
			FeedbackMax: &maxScore,
		}, nil, 50); err != nil {
			t.Fatalf("ListRequests: %v", err)
		}
		sql := rec.queries[0]
		if !strings.Contains(sql, "WITH feedback_agg AS (") || !strings.Contains(sql, "matched_requests AS MATERIALIZED") {
			t.Errorf("expected feedback_agg + matched_requests CTEs:\n%s", sql)
		}
		if got := strings.Count(sql, "olp.request_feedback"); got != 1 {
			t.Errorf("expected 1 reference to olp.request_feedback, got %d:\n%s", got, sql)
		}
		if strings.Contains(sql, "LEFT JOIN LATERAL") || strings.Contains(sql, "feedback_totals") {
			t.Errorf("unexpected lateral or duplicate feedback_totals CTE:\n%s", sql)
		}
	})

	t.Run("ListRequests has_feedback=false scans request_feedback once via feedback_agg", func(t *testing.T) {
		rec := &recordingQueryer{}
		no := false
		if _, _, err := ListRequests(t.Context(), rec, RequestFilters{
			Projects:    AllProjects(),
			HasFeedback: &no,
		}, nil, 50); err != nil {
			t.Fatalf("ListRequests: %v", err)
		}
		sql := rec.queries[0]
		if got := strings.Count(sql, "olp.request_feedback"); got != 1 {
			t.Errorf("expected 1 reference to olp.request_feedback, got %d:\n%s", got, sql)
		}
		if !strings.Contains(sql, "AND fb.request_id IS NULL") {
			t.Errorf("expected anti-join predicate on feedback_agg:\n%s", sql)
		}
	})

	t.Run("ReadRequestExport computes container_sessions via set-based CTE without lateral join", func(t *testing.T) {
		rec := &recordingQueryer{}
		if _, err := ReadRequestExport(t.Context(), rec, RequestFilters{Projects: AllProjects()}); err != nil {
			t.Fatalf("ReadRequestExport: %v", err)
		}
		sql := rec.queries[0]
		if strings.Contains(sql, "LEFT JOIN LATERAL") {
			t.Errorf("ReadRequestExport unexpectedly contains LEFT JOIN LATERAL:\n%s", sql)
		}
		for _, required := range []string{"WITH matched_requests AS MATERIALIZED", "usage_totals AS MATERIALIZED", "u.container_sessions"} {
			if !strings.Contains(sql, required) {
				t.Errorf("ReadRequestExport missing %q:\n%s", required, sql)
			}
		}
	})
}

func TestGetRequestProjectionIncludesDetailFields(t *testing.T) {
	rec := &recordingQueryer{}
	_, err := GetRequest(t.Context(), rec, "123e4567-e89b-12d3-a456-426614174000")
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetRequest err = %v, want pgx.ErrNoRows", err)
	}
	if len(rec.queries) != 1 {
		t.Fatalf("recorded %d queries, want 1", len(rec.queries))
	}
	sql := rec.queries[0]
	for _, required := range []string{"r.attribution", "r.guardrail_decisions", "u.container_sessions"} {
		if !strings.Contains(sql, required) {
			t.Errorf("GetRequest missing %q:\n%s", required, sql)
		}
	}
}

func TestRequestListItemJSONOmitsDetailOnlyFields(t *testing.T) {
	tokens := int64(42)
	storage := "100"
	cache := "200"
	sessionID := "sess_9f2a4c81"
	item := RequestListItem{
		ID:                  "123e4567-e89b-12d3-a456-426614174000",
		SessionID:           &sessionID,
		RuntimeGenerationID: "223e4567-e89b-12d3-a456-426614174000",
		Route:               "chat-prod",
		Operation:           "chat.completions",
		Surface:             "openai",
		Origin:              "caller",
		StartedAt:           time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		RetainedCounters: RetainedCounters{
			TrainingTokens:     &tokens,
			StorageByteSeconds: &storage,
			CacheTokenSeconds:  &cache,
		},
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal RequestListItem: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal RequestListItem: %v", err)
	}
	for _, omitted := range []string{"attribution", "guardrail_decisions", "container_sessions"} {
		if _, exists := decoded[omitted]; exists {
			t.Errorf("RequestListItem JSON unexpectedly contains %q", omitted)
		}
	}
	for _, present := range []string{"id", "session_id", "route", "training_tokens", "storage_byte_seconds", "cache_token_seconds"} {
		if _, exists := decoded[present]; !exists {
			t.Errorf("RequestListItem JSON missing %q", present)
		}
	}
	if decoded["session_id"] != sessionID {
		t.Errorf("RequestListItem session_id = %v, want %q", decoded["session_id"], sessionID)
	}
}

func TestRequestCSVFormatAndColumns(t *testing.T) {
	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	completed := started.Add(150 * time.Millisecond)
	apiKey := "aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee"
	status := int32(200)
	latency := int64(150)
	ttft := int64(40)
	inTok := int64(100)
	outTok := int64(50)
	cost := "0.0012"
	currency := "USD"
	unpriced := false
	complete := true
	sessionID := "sess-42"
	rows := []RequestExportRow{
		{
			RequestListItem: RequestListItem{
				ID:                  "11111111-1111-7111-8111-111111111111",
				SessionID:           &sessionID,
				RuntimeGenerationID: "22222222-2222-7222-8222-222222222222",
				APIKeyID:            &apiKey,
				Origin:              "caller",
				Route:               "chat-prod",
				Operation:           "chat.completions",
				Surface:             "openai",
				StartedAt:           started,
				CompletedAt:         &completed,
				StatusCode:          &status,
				TotalLatencyMS:      &latency,
				FirstByteMS:         &ttft,
				AttemptCount:        1,
				TokenTotals:         TokenTotals{InputTokens: &inTok, OutputTokens: &outTok},
				EstimatedCost:       &cost,
				Charge:              &cost,
				Currency:            &currency,
				Unpriced:            &unpriced,
				UsageComplete:       &complete,
				EndUserDigest:       "abcd",
				PayloadCaptured:     true,
			},
			ContainerSessions: map[string]int64{"small": 2},
		},
		{
			RequestListItem: RequestListItem{
				ID:                  "33333333-3333-7333-8333-333333333333",
				RuntimeGenerationID: "22222222-2222-7222-8222-222222222222",
				Origin:              "caller",
				Route:               "chat-prod",
				Operation:           "chat.completions",
				Surface:             "openai",
				StartedAt:           started,
			},
		},
	}
	got, err := RequestCSV(rows)
	if err != nil {
		t.Fatalf("RequestCSV: %v", err)
	}
	want := strings.Join([]string{
		"request_id,runtime_generation_id,api_key_id,origin,parent_request_id,route,operation,surface,started_at,completed_at,status_code,error_class,total_latency_ms,first_byte_ms,attempt_count,input_tokens,output_tokens,cached_input_tokens,cache_write_input_tokens,cache_write_5m_input_tokens,cache_write_1h_input_tokens,audio_input_tokens,cached_audio_input_tokens,audio_output_tokens,image_input_tokens,cached_image_input_tokens,image_output_tokens,training_tokens,storage_byte_seconds,cache_token_seconds,container_sessions,estimated_cost,charge,currency,unpriced,usage_complete,end_user_digest,session_id,payload_captured",
		`11111111-1111-7111-8111-111111111111,22222222-2222-7222-8222-222222222222,aaaaaaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee,caller,,chat-prod,chat.completions,openai,2026-06-01T12:00:00Z,2026-06-01T12:00:00.15Z,200,,150,40,1,100,50,,,,,,,,,,,,,,"{""small"":2}",0.0012,0.0012,USD,false,true,abcd,sess-42,true`,
		`33333333-3333-7333-8333-333333333333,22222222-2222-7222-8222-222222222222,,caller,,chat-prod,chat.completions,openai,2026-06-01T12:00:00Z,,,,,,0,,,,,,,,,,,,,,,,,,,,,,,,false`,
		"",
	}, "\r\n")
	if string(got) != want {
		t.Fatalf("RequestCSV mismatch:\ngot:\n%s\nwant:\n%s", string(got), want)
	}
}

func TestRequestFiltersPayloadSearchAndHasPayload(t *testing.T) {
	term := "billing refund"
	tooLong := strings.Repeat("a", MaxPayloadSearchLength+1)
	if p := usageProblem(t, RequestFilters{Search: &tooLong}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("overlong search gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	noPayload := false
	if p := usageProblem(t, RequestFilters{Search: &term, HasPayload: &noPayload}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("search + has_payload=false gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	statusClass := "errors"
	if p := usageProblem(t, RequestFilters{Search: &term, StatusClass: &statusClass}.Validate()); p.Status != 400 || p.Code != "invalid_filter" {
		t.Fatalf("search + broad filter without bounded window gave %d %s, want 400 invalid_filter", p.Status, p.Code)
	}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tooWideEnd := start.Add(32 * 24 * time.Hour)
	if p := usageProblem(t, RequestFilters{Search: &term, StartedAfter: &start, StartedBefore: &tooWideEnd}.Validate()); p.Status != 400 || p.Code != "invalid_range" {
		t.Fatalf("search with >31d window gave %d %s, want 400 invalid_range", p.Status, p.Code)
	}

	okEnd := start.Add(7 * 24 * time.Hour)
	if err := (RequestFilters{Search: &term, StatusClass: &statusClass, StartedAfter: &start, StartedBefore: &okEnd, Projects: AllProjects()}).Validate(); err != nil {
		t.Fatalf("search + broad filter with bounded window rejected: %v", err)
	}

	route := "support-chat"
	if err := (RequestFilters{Search: &term, StatusClass: &statusClass, Route: &route, Projects: AllProjects()}).Validate(); err != nil {
		t.Fatalf("search + broad filter with selective route rejected: %v", err)
	}

	var plain filterQuery
	(RequestFilters{Route: &route, Projects: AllProjects()}).push(&plain)
	if strings.Contains(plain.sql(), "request_captured_payloads") {
		t.Fatalf("metadata-only query should not touch request_captured_payloads: %s", plain.sql())
	}

	var searchQ filterQuery
	(RequestFilters{Search: &term, Projects: AllProjects()}).push(&searchQ)
	if !strings.Contains(searchQ.sql(), "olp.request_captured_payloads filter_cp") ||
		!strings.Contains(searchQ.sql(), "filter_cp.expires_at > now()") ||
		!strings.Contains(searchQ.sql(), "websearch_to_tsquery('english', $1)") {
		t.Fatalf("unexpected search SQL: %s", searchQ.sql())
	}
	if len(searchQ.args) != 1 || searchQ.args[0] != term {
		t.Fatalf("search args = %v, want [%q]", searchQ.args, term)
	}

	hasPayload := true
	var hasQ filterQuery
	(RequestFilters{HasPayload: &hasPayload, Projects: AllProjects()}).push(&hasQ)
	if !strings.Contains(hasQ.sql(), "EXISTS (SELECT 1 FROM olp.request_captured_payloads filter_cp WHERE filter_cp.request_id = r.id AND filter_cp.expires_at > now())") {
		t.Fatalf("unexpected has_payload=true SQL: %s", hasQ.sql())
	}

	var noQ filterQuery
	(RequestFilters{HasPayload: &noPayload, Projects: AllProjects()}).push(&noQ)
	if !strings.Contains(noQ.sql(), "NOT EXISTS (SELECT 1 FROM olp.request_captured_payloads filter_cp WHERE filter_cp.request_id = r.id AND filter_cp.expires_at > now())") {
		t.Fatalf("unexpected has_payload=false SQL: %s", noQ.sql())
	}
}
