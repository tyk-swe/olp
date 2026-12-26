package reports

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type telemetryStubQueryer struct {
	retentionDays *string
	retentionErr  error
	summaryRow    []any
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
	return valueRow{values: s.summaryRow}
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
		summaryRow: []any{int64(10), int64(2), 180.5, 120.0, 420.0, 85.0},
		seriesRows: [][]any{
			{bucket1, int64(4), int64(1), 150.0, 100.0, 300.0, 60.0},
			{bucket2, int64(6), int64(1), nil, nil, nil, nil},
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

	if len(report.Items) != 2 {
		t.Fatalf("Items len = %d, want 2", len(report.Items))
	}
	if report.Items[0].ErrorRate != 0.25 {
		t.Errorf("Items[0].ErrorRate = %v, want 0.25", report.Items[0].ErrorRate)
	}
	if report.Items[1].P95LatencyMS != nil || report.Items[1].P95TTFTMS != nil {
		t.Errorf("Items[1] latency fields should be nil, got %+v", report.Items[1])
	}

	if len(stub.queries) != 3 {
		t.Fatalf("recorded %d queries, want 3 (retention, summary, series)", len(stub.queries))
	}
	summarySQL := stub.queries[1]
	for _, wantFragment := range []string{
		"FROM olp.requests r",
		"percentile_cont(0.50)",
		"percentile_cont(0.95)",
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
	seriesSQL := stub.queries[2]
	if !strings.Contains(seriesSQL, "date_trunc('hour', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'") {
		t.Errorf("series SQL missing UTC hour bucket truncation:\n%s", seriesSQL)
	}
}

func TestReadTelemetryRetentionCoverageAndDayGranularity(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	customDays := "14"
	stub := &telemetryStubQueryer{
		retentionDays: &customDays,
		summaryRow:    []any{int64(0), int64(0), nil, nil, nil, nil},
		seriesRows:    nil,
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
	if len(report.Items) != 0 || report.Items == nil {
		t.Errorf("Items = %#v, want non-nil empty slice", report.Items)
	}
	if !strings.Contains(stub.queries[2], "date_trunc('day', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'") {
		t.Errorf("series SQL missing UTC day bucket truncation:\n%s", stub.queries[2])
	}
	if strings.Contains(stub.queries[1], "olp.api_keys") {
		t.Errorf("AllProjects query should not filter by api_keys:\n%s", stub.queries[1])
	}
}
