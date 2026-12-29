package reports

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type feedbackStubQueryer struct {
	retentionDays *string
	retentionErr  error
	summaryRow    []any
	seriesRows    [][]any
	queries       []string
	args          [][]any
}

func (s *feedbackStubQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.queries = append(s.queries, sql)
	s.args = append(s.args, args)
	return &sliceRows{rows: s.seriesRows, idx: -1}, nil
}

func (s *feedbackStubQueryer) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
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

func TestReadFeedbackSQLAggregatesAndDistribution(t *testing.T) {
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

	stub := &feedbackStubQueryer{
		// feedback_count=10, rated_request_count=7, weighted_score=3.25,
		// buckets: [-10..-5]=1, (-5..0)=2, [0]=1, (0..5)=2, [5..10]=4
		summaryRow: []any{int64(10), int64(7), 3.25, int64(1), int64(2), int64(1), int64(2), int64(4)},
		seriesRows: [][]any{
			{bucket1, int64(4), int64(3), 5.5},
			{bucket2, int64(6), int64(4), 0.0}, // exact neutral score 0.0 must stay non-nil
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

	report, err := ReadFeedback(t.Context(), stub, filters, GranularityHour, now)
	if err != nil {
		t.Fatalf("ReadFeedback: %v", err)
	}

	if !report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = false, want true")
	}
	if report.Coverage.RetentionDays != defaultRequestRetentionDays {
		t.Errorf("Coverage.RetentionDays = %d, want %d", report.Coverage.RetentionDays, defaultRequestRetentionDays)
	}

	if report.Summary.FeedbackCount != 10 || report.Summary.RatedRequestCount != 7 {
		t.Errorf("Summary counts = %+v, want 10/7", report.Summary)
	}
	if report.Summary.WeightedScore == nil || *report.Summary.WeightedScore != 3.25 {
		t.Errorf("Summary.WeightedScore = %v, want 3.25", report.Summary.WeightedScore)
	}

	if report.Distribution.NegativeCount != 3 || report.Distribution.NeutralCount != 1 || report.Distribution.PositiveCount != 6 {
		t.Errorf("Distribution polarity = %+v, want 3/1/6", report.Distribution)
	}
	if len(report.Distribution.Buckets) != 5 {
		t.Fatalf("Distribution.Buckets len = %d, want 5", len(report.Distribution.Buckets))
	}
	wantCounts := []int64{1, 2, 1, 2, 4}
	for i, want := range wantCounts {
		if report.Distribution.Buckets[i].Count != want {
			t.Errorf("Distribution.Buckets[%d].Count = %d, want %d", i, report.Distribution.Buckets[i].Count, want)
		}
	}

	if len(report.Items) != 2 {
		t.Fatalf("Items len = %d, want 2", len(report.Items))
	}
	if report.Items[0].WeightedScore == nil || *report.Items[0].WeightedScore != 5.5 {
		t.Errorf("Items[0].WeightedScore = %v, want 5.5", report.Items[0].WeightedScore)
	}
	if report.Items[1].WeightedScore == nil || *report.Items[1].WeightedScore != 0.0 {
		t.Errorf("Items[1].WeightedScore = %v, want non-nil 0.0", report.Items[1].WeightedScore)
	}

	if len(stub.queries) != 3 {
		t.Fatalf("recorded %d queries, want 3 (retention, summary, series)", len(stub.queries))
	}
	summarySQL := stub.queries[1]
	for _, wantFragment := range []string{
		"FROM olp.request_feedback rf",
		"JOIN olp.requests r ON r.id = rf.request_id AND r.started_at = rf.request_started_at",
		"CASE WHEN SUM(weight) > 0 THEN SUM(value * weight) / SUM(weight) ELSE AVG(value) END::double precision",
		"COUNT(DISTINCT request_id)::bigint",
		"FILTER (WHERE value <= -5)",
		"FILTER (WHERE value > -5 AND value < 0)",
		"FILTER (WHERE value = 0)",
		"FILTER (WHERE value > 0 AND value < 5)",
		"FILTER (WHERE value >= 5)",
		"rf.request_started_at >=",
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

func TestReadFeedbackEmptySliceReportsNilScoreAndIncompleteCoverage(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	customDays := "14"
	zero := 0.0
	stub := &feedbackStubQueryer{
		retentionDays: &customDays,
		// Even if a mock/driver produced 0.0 with 0 feedback_count, finalize() must nil it out.
		summaryRow: []any{int64(0), int64(0), zero, int64(0), int64(0), int64(0), int64(0), int64(0)},
		seriesRows: nil,
	}

	report, err := ReadFeedback(t.Context(), stub, Filters{
		Start:    now.Add(-90 * 24 * time.Hour),
		End:      now,
		Projects: AllProjects(),
	}, GranularityDay, now)
	if err != nil {
		t.Fatalf("ReadFeedback: %v", err)
	}

	if report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = true, want false for 90d window with 14d retention")
	}
	if report.Coverage.RetentionDays != 14 {
		t.Errorf("Coverage.RetentionDays = %d, want 14", report.Coverage.RetentionDays)
	}
	if report.Summary.WeightedScore != nil {
		t.Errorf("Summary.WeightedScore = %v, want nil when feedback_count is 0", *report.Summary.WeightedScore)
	}
	if len(report.Items) != 0 {
		t.Errorf("Items len = %d, want 0", len(report.Items))
	}
	if report.Distribution.NegativeCount != 0 || report.Distribution.NeutralCount != 0 || report.Distribution.PositiveCount != 0 {
		t.Errorf("Distribution counts = %+v, want all zero", report.Distribution)
	}
	if !strings.Contains(stub.queries[2], "date_trunc('day', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'") {
		t.Errorf("series SQL missing UTC day bucket truncation:\n%s", stub.queries[2])
	}
}

func TestReadFeedbackBreakdownAttemptAndRequestDimensions(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	t.Run("attempt-scoped model dimension deduplicates per request", func(t *testing.T) {
		model := "gpt-4o"
		stub := &feedbackStubQueryer{
			seriesRows: [][]any{
				{"gpt-4o", int64(8), int64(5), 6.2},
				{"gpt-4o-mini", int64(3), int64(2), -1.5},
			},
		}
		report, err := ReadFeedbackBreakdown(t.Context(), stub, Filters{
			Start:    now.Add(-24 * time.Hour),
			End:      now,
			Model:    &model,
			Projects: AllProjects(),
		}, DimensionModel, 25, now)
		if err != nil {
			t.Fatalf("ReadFeedbackBreakdown(model): %v", err)
		}
		if len(report.Items) != 2 {
			t.Fatalf("Items len = %d, want 2", len(report.Items))
		}
		if report.Items[0].Dimension != "gpt-4o" || report.Items[0].WeightedScore == nil || *report.Items[0].WeightedScore != 6.2 {
			t.Errorf("Items[0] = %+v, want gpt-4o with score 6.2", report.Items[0])
		}
		if report.Items[1].Dimension != "gpt-4o-mini" || report.Items[1].WeightedScore == nil || *report.Items[1].WeightedScore != -1.5 {
			t.Errorf("Items[1] = %+v, want gpt-4o-mini with score -1.5", report.Items[1])
		}
		sql := stub.queries[1]
		for _, want := range []string{
			"FROM olp.request_feedback rf",
			"JOIN LATERAL (SELECT DISTINCT a.upstream_model AS dimension FROM olp.attempts a",
			"a.upstream_model =",
			"GROUP BY dimension ORDER BY 3 DESC, 2 DESC, dimension LIMIT",
		} {
			if !strings.Contains(sql, want) {
				t.Errorf("model breakdown SQL missing %q:\n%s", want, sql)
			}
		}
	})

	t.Run("request-scoped attribution dimension", func(t *testing.T) {
		attrKey := "team"
		stub := &feedbackStubQueryer{
			seriesRows: [][]any{
				{"platform", int64(4), int64(4), 0.0},
			},
		}
		report, err := ReadFeedbackBreakdown(t.Context(), stub, Filters{
			Start:          now.Add(-24 * time.Hour),
			End:            now,
			AttributionKey: &attrKey,
			Projects:       AllProjects(),
		}, DimensionAttribution, 500, now) // clamps to maxTelemetryBreakdownLimit
		if err != nil {
			t.Fatalf("ReadFeedbackBreakdown(attribution): %v", err)
		}
		if len(report.Items) != 1 || report.Items[0].Dimension != "platform" {
			t.Fatalf("Items = %+v, want single platform row", report.Items)
		}
		if report.Items[0].WeightedScore == nil || *report.Items[0].WeightedScore != 0.0 {
			t.Errorf("Items[0].WeightedScore = %v, want non-nil 0.0", report.Items[0].WeightedScore)
		}
		sql := stub.queries[1]
		if !strings.Contains(sql, "COALESCE(r.attribution->>") {
			t.Errorf("attribution breakdown SQL missing attribution expression:\n%s", sql)
		}
		// Last bound arg should be clamped limit 200.
		args := stub.args[1]
		if gotLimit, ok := args[len(args)-1].(int64); !ok || gotLimit != maxTelemetryBreakdownLimit {
			t.Errorf("clamped limit arg = %v, want %d", args[len(args)-1], maxTelemetryBreakdownLimit)
		}
	})
}

func TestFeedbackMetricsFinalizeValidation(t *testing.T) {
	score := 4.0
	bad := FeedbackMetrics{FeedbackCount: 2, RatedRequestCount: 3, WeightedScore: &score}
	if err := bad.finalize(); err == nil {
		t.Fatal("expected error when rated_request_count > feedback_count")
	}

	neutral := 0.0
	validNeutral := FeedbackMetrics{FeedbackCount: 1, RatedRequestCount: 1, WeightedScore: &neutral}
	if err := validNeutral.finalize(); err != nil {
		t.Fatalf("finalize neutral: %v", err)
	}
	if validNeutral.WeightedScore == nil || *validNeutral.WeightedScore != 0.0 {
		t.Fatalf("neutral WeightedScore = %v, want 0.0", validNeutral.WeightedScore)
	}
}
