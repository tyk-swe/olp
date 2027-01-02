package reports

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const defaultRequestRetentionDays = 30

type telemetryStubQueryer struct {
	retentionDays *string
	retentionErr  error
	seriesRows    [][]any
	queries       []string
	args          [][]any
}

func (s *telemetryStubQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.queries = append(s.queries, sql)
	s.args = append(s.args, args)
	return &sliceRows{rows: s.seriesRows, idx: -1}, nil
}

func (s *telemetryStubQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	s.queries = append(s.queries, sql)
	s.args = append(s.args, args)
	if strings.Contains(sql, "olp.settings") {
		if s.retentionErr != nil {
			return errRow{err: s.retentionErr}
		}
		if s.retentionDays == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return valueRow{values: []any{*s.retentionDays}}
	}
	panic("unexpected QueryRow: " + sql)
}

type valueRow struct{ values []any }

func (r valueRow) Scan(dest ...any) error {
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = r.values[i].(string)
		case *int64:
			*d = r.values[i].(int64)
		case **float64:
			if r.values[i] == nil {
				*d = nil
			} else {
				v := r.values[i].(float64)
				*d = &v
			}
		case **time.Time:
			if r.values[i] != nil {
				*d = new(r.values[i].(time.Time))
			}
		case *time.Time:
			*d = r.values[i].(time.Time)
		}
	}
	return nil
}

type sliceRows struct {
	pgx.Rows
	rows [][]any
	idx  int
}

func (r *sliceRows) Close()     {}
func (r *sliceRows) Err() error { return nil }
func (r *sliceRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}
func (r *sliceRows) Scan(dest ...any) error {
	return valueRow{values: r.rows[r.idx]}.Scan(dest...)
}

func TestReadTelemetrySQLAndAggregates(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	route := "chat-prod"
	provider := "11111111-1111-7111-8111-111111111111"
	model := "gpt-4o"
	apiKey := "22222222-2222-7222-8222-222222222222"
	operation := "chat.completions"
	attrKey := "team"
	attrVal := "platform"
	projectID := "33333333-3333-7333-8333-333333333333"

	bucket1 := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	bucket2 := time.Date(2026, 6, 15, 11, 0, 0, 0, time.UTC)

	stub := &telemetryStubQueryer{
		seriesRows: [][]any{
			{bucket1, int64(4), int64(1), 150.0, 100.0, 300.0, 60.0, 72.5},
			{bucket2, int64(6), int64(1), nil, nil, nil, nil, nil},
			{nil, int64(10), int64(2), 180.5, 120.0, 420.0, 85.0, 64.25},
		},
	}

	filters := Filters{
		Start:            now.Add(-24 * time.Hour),
		End:              now,
		Route:            &route,
		ProviderID:       &provider,
		Model:            &model,
		APIKey:           &apiKey,
		Operation:        &operation,
		AttributionKey:   &attrKey,
		AttributionValue: &attrVal,
		Projects:         OnlyProjects(projectID),
	}

	report, err := ReadTelemetry(t.Context(), stub, filters, GranularityHour, now)
	if err != nil {
		t.Fatalf("ReadTelemetry: %v", err)
	}

	if !report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = false, want true")
	}
	if report.Coverage.RetentionDays != defaultRequestRetentionDays {
		t.Errorf("Coverage.RetentionDays = %d, want %d", report.Coverage.RetentionDays, defaultRequestRetentionDays)
	}
	wantRetained := now.Add(-30 * 24 * time.Hour)
	if !report.Coverage.RetainedSince.Equal(wantRetained) {
		t.Errorf("Coverage.RetainedSince = %v, want %v", report.Coverage.RetainedSince, wantRetained)
	}

	if report.Summary.RequestCount != 10 || report.Summary.ErrorCount != 2 || report.Summary.ErrorRate != 0.2 {
		t.Errorf("Summary counts/rate = %+v, want 10/2/0.2", report.Summary)
	}
	if report.Summary.P50LatencyMS == nil || *report.Summary.P50LatencyMS != 120.0 {
		t.Errorf("Summary.P50LatencyMS = %v, want 120", report.Summary.P50LatencyMS)
	}
	if report.Summary.P95LatencyMS == nil || *report.Summary.P95LatencyMS != 420.0 {
		t.Errorf("Summary.P95LatencyMS = %v, want 420", report.Summary.P95LatencyMS)
	}
	if report.Summary.P95TTFTMS == nil || *report.Summary.P95TTFTMS != 85.0 {
		t.Errorf("Summary.P95TTFTMS = %v, want 85", report.Summary.P95TTFTMS)
	}
	if report.Summary.MeanOutputTPS == nil || *report.Summary.MeanOutputTPS != 64.25 {
		t.Errorf("Summary.MeanOutputTPS = %v, want 64.25", report.Summary.MeanOutputTPS)
	}

	if len(report.Items) != 2 {
		t.Fatalf("Items len = %d, want 2", len(report.Items))
	}
	if report.Items[0].ErrorRate != 0.25 {
		t.Errorf("Items[0].ErrorRate = %v, want 0.25", report.Items[0].ErrorRate)
	}
	if report.Items[0].MeanOutputTPS == nil || *report.Items[0].MeanOutputTPS != 72.5 {
		t.Errorf("Items[0].MeanOutputTPS = %v, want 72.5", report.Items[0].MeanOutputTPS)
	}
	if report.Items[1].P95LatencyMS != nil || report.Items[1].P95TTFTMS != nil || report.Items[1].MeanOutputTPS != nil {
		t.Errorf("Items[1] latency/TPS fields should be nil, got %+v", report.Items[1])
	}

	if len(stub.queries) != 2 {
		t.Fatalf("recorded %d queries, want 2 (retention, grouped telemetry)", len(stub.queries))
	}
	summarySQL := stub.queries[1]
	for _, wantFragment := range []string{
		"FROM olp.requests r",
		"LEFT JOIN olp.attempt_usage_facts auf ON auf.attempt_id = a.id",
		"percentile_cont(0.50)",
		"percentile_cont(0.95)",
		"AVG(output_tps)::double precision",
		"auf.output_tokens::double precision * 1000.0",
		"first_output_ms",
		"r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(",
		"r.route_slug =",
		"filter_attempt.provider_id =",
		"filter_attempt.upstream_model =",
		"r.api_key_id =",
		"r.operation =",
		"r.attribution ?",
		"r.attribution->>",
	} {
		if !strings.Contains(summarySQL, wantFragment) {
			t.Errorf("summary SQL missing %q:\n%s", wantFragment, summarySQL)
		}
	}
	seriesSQL := stub.queries[1]
	if strings.Contains(seriesSQL, "LATERAL") || !strings.Contains(seriesSQL, "GROUP BY GROUPING SETS ((bucket), ())") {
		t.Errorf("expected a single set-based aggregation: %s", seriesSQL)
	}
	if !strings.Contains(seriesSQL, ", started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'") || stub.args[1][len(stub.args[1])-1] != "hour" {
		t.Errorf("series SQL missing UTC hour bucket truncation:\n%s", seriesSQL)
	}
}

func TestReadTelemetryRetentionCoverageAndDayGranularity(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	customDays := "14"
	stub := &telemetryStubQueryer{
		retentionDays: &customDays,
		seriesRows:    [][]any{{nil, int64(0), int64(0), nil, nil, nil, nil, nil}},
	}

	filters := Filters{
		Start:    now.Add(-90 * 24 * time.Hour),
		End:      now,
		Projects: AllProjects(),
	}
	report, err := ReadTelemetry(t.Context(), stub, filters, GranularityDay, now)
	if err != nil {
		t.Fatalf("ReadTelemetry: %v", err)
	}
	if report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = true, want false when start precedes retention cutoff")
	}
	if report.Coverage.RetentionDays != 14 {
		t.Errorf("Coverage.RetentionDays = %d, want 14", report.Coverage.RetentionDays)
	}
	if report.Summary.ErrorRate != 0 {
		t.Errorf("Summary.ErrorRate = %v, want 0 for empty range", report.Summary.ErrorRate)
	}
	if report.Summary.MeanOutputTPS != nil {
		t.Errorf("Summary.MeanOutputTPS = %v, want nil for empty range", report.Summary.MeanOutputTPS)
	}
	if len(report.Items) != 0 || report.Items == nil {
		t.Errorf("Items = %#v, want non-nil empty slice", report.Items)
	}
	if stub.args[1][len(stub.args[1])-1] != "day" {
		t.Errorf("series SQL missing UTC day bucket truncation:\n%s", stub.queries[1])
	}
	if strings.Contains(stub.queries[1], "olp.api_keys") {
		t.Errorf("AllProjects query should not filter by api_keys:\n%s", stub.queries[1])
	}
}

func TestReadTelemetryBreakdownDimensionsAndLimits(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	attrKey := "team"
	providerID := "11111111-1111-7111-8111-111111111111"
	model := "gpt-4o"

	cases := []struct {
		name           string
		dimension      Dimension
		wantAttempt    bool
		wantDimExpr    string
		wantFilterFrag string
	}{
		{
			name:           "provider groups at attempt level",
			dimension:      DimensionProvider,
			wantAttempt:    true,
			wantDimExpr:    "COALESCE(a.provider_id::text, 'unconfigured') AS dimension",
			wantFilterFrag: "a.provider_id =",
		},
		{
			name:           "model groups at attempt level",
			dimension:      DimensionModel,
			wantAttempt:    true,
			wantDimExpr:    "a.upstream_model AS dimension",
			wantFilterFrag: "a.upstream_model =",
		},
		{
			name:        "model_family groups at attempt level",
			dimension:   DimensionModelFamily,
			wantAttempt: true,
			wantDimExpr: "COALESCE(NULLIF(auf.model_family, ''), 'unknown') AS dimension",
		},
		{
			name:        "estimate_provenance groups at attempt level",
			dimension:   DimensionEstimateProvenance,
			wantAttempt: true,
			wantDimExpr: "COALESCE(NULLIF(auf.estimate_provenance, ''), 'none') AS dimension",
		},
		{
			name:           "route groups at request level",
			dimension:      DimensionRoute,
			wantAttempt:    false,
			wantDimExpr:    "r.route_slug AS dimension",
			wantFilterFrag: "filter_attempt.provider_id =",
		},
		{
			name:        "api_key groups at request level",
			dimension:   DimensionAPIKey,
			wantAttempt: false,
			wantDimExpr: "COALESCE(r.api_key_id::text, 'system') AS dimension",
		},
		{
			name:        "operation groups at request level",
			dimension:   DimensionOperation,
			wantAttempt: false,
			wantDimExpr: "r.operation AS dimension",
		},
		{
			name:        "project groups at request level",
			dimension:   DimensionProject,
			wantAttempt: false,
			wantDimExpr: "COALESCE(k.project_id::text, rt.project_id::text, 'unassigned') AS dimension",
		},
		{
			name:        "session groups at request level",
			dimension:   DimensionSession,
			wantAttempt: false,
			wantDimExpr: "COALESCE(NULLIF(r.attribution->>'session',''),'unidentified') AS dimension",
		},
		{
			name:        "end_user groups at request level",
			dimension:   DimensionEndUser,
			wantAttempt: false,
			wantDimExpr: "COALESCE(NULLIF(r.end_user_digest, ''), 'unidentified') AS dimension",
		},
		{
			name:        "attribution groups at request level",
			dimension:   DimensionAttribution,
			wantAttempt: false,
			wantDimExpr: "COALESCE(r.attribution->>$1, '') AS dimension",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &telemetryStubQueryer{
				seriesRows: [][]any{
					{"dim-a", int64(20), int64(1), 180.0, 140.0, 410.0, 75.0, 58.4},
					{"dim-b", int64(5), int64(0), nil, nil, nil, nil, nil},
				},
			}
			filters := Filters{
				Start:          now.Add(-24 * time.Hour),
				End:            now,
				ProviderID:     &providerID,
				Model:          &model,
				AttributionKey: &attrKey,
				Projects:       AllProjects(),
			}

			report, err := ReadTelemetryBreakdown(t.Context(), stub, filters, tc.dimension, 500, now)
			if err != nil {
				t.Fatalf("ReadTelemetryBreakdown(%s): %v", tc.dimension, err)
			}
			if !report.Coverage.RangeComplete {
				t.Errorf("Coverage.RangeComplete = false, want true")
			}
			if len(report.Items) != 2 {
				t.Fatalf("Items len = %d, want 2", len(report.Items))
			}
			if report.Items[0].Dimension != "dim-a" || report.Items[0].ErrorRate != 0.05 {
				t.Errorf("Items[0] = %+v, want dim-a with 0.05 error rate", report.Items[0])
			}
			if report.Items[0].MeanOutputTPS == nil || *report.Items[0].MeanOutputTPS != 58.4 {
				t.Errorf("Items[0].MeanOutputTPS = %v, want 58.4", report.Items[0].MeanOutputTPS)
			}
			if report.Items[1].MeanLatencyMS != nil || report.Items[1].MeanOutputTPS != nil {
				t.Errorf("Items[1] nullable fields should be nil, got %+v", report.Items[1])
			}

			if len(stub.queries) != 2 {
				t.Fatalf("recorded %d queries, want 2 (retention, breakdown)", len(stub.queries))
			}
			sql := stub.queries[1]
			if !strings.Contains(sql, tc.wantDimExpr) {
				t.Errorf("SQL missing dimension expression %q:\n%s", tc.wantDimExpr, sql)
			}
			if tc.wantAttempt {
				if !strings.Contains(sql, "FROM olp.attempts a") {
					t.Errorf("attempt dimension should query FROM olp.attempts a:\n%s", sql)
				}
			} else {
				if !strings.Contains(sql, "FROM olp.requests r") {
					t.Errorf("request dimension should query FROM olp.requests r:\n%s", sql)
				}
			}
			if tc.wantFilterFrag != "" && !strings.Contains(sql, tc.wantFilterFrag) {
				t.Errorf("SQL missing filter fragment %q:\n%s", tc.wantFilterFrag, sql)
			}
			for _, wantFragment := range []string{
				"GROUP BY dimension ORDER BY 2 DESC, dimension LIMIT",
				"AVG(output_tps)::double precision",
				"a.latency_ms - COALESCE((a.routing->>'first_output_ms')::numeric, a.first_byte_ms::numeric)",
			} {
				if !strings.Contains(sql, wantFragment) {
					t.Errorf("SQL missing %q:\n%s", wantFragment, sql)
				}
			}
			args := stub.args[1]
			if gotLimit, ok := args[len(args)-1].(int64); !ok || gotLimit != maxTelemetryBreakdownLimit {
				t.Errorf("clamped limit arg = %v, want %d", args[len(args)-1], maxTelemetryBreakdownLimit)
			}
		})
	}

	// Verify limit < 1 is clamped to 1 and partial coverage is reported.
	stub := &telemetryStubQueryer{seriesRows: nil}
	report, err := ReadTelemetryBreakdown(t.Context(), stub, Filters{
		Start:    now.Add(-90 * 24 * time.Hour),
		End:      now,
		Projects: AllProjects(),
	}, DimensionModel, 0, now)
	if err != nil {
		t.Fatalf("ReadTelemetryBreakdown low limit: %v", err)
	}
	if report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = true, want false for 90-day range")
	}
	if report.Items == nil || len(report.Items) != 0 {
		t.Errorf("Items = %#v, want non-nil empty slice", report.Items)
	}
	args := stub.args[1]
	if gotLimit, ok := args[len(args)-1].(int64); !ok || gotLimit != 1 {
		t.Errorf("low limit arg = %v, want 1", args[len(args)-1])
	}
}
