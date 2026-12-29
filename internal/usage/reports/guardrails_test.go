package reports

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestGuardrailAnalyticsFiltersValidate(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	base := Filters{
		Start:    now.Add(-24 * time.Hour),
		End:      now,
		Projects: AllProjects(),
	}

	validID := "pii-detector:v1"
	validOutcome := "monitored"
	validPhase := "input_parallel"
	validAction := "redact"
	if err := (GuardrailAnalyticsFilters{
		Filters:     base,
		GuardrailID: &validID,
		Outcome:     &validOutcome,
		Phase:       &validPhase,
		Action:      &validAction,
	}).Validate(); err != nil {
		t.Fatalf("valid filters failed validation: %v", err)
	}

	invalidCases := []struct {
		name    string
		filters GuardrailAnalyticsFilters
	}{
		{
			name: "invalid guardrail_id",
			filters: GuardrailAnalyticsFilters{
				Filters:     base,
				GuardrailID: ptrString("bad guardrail id!"),
			},
		},
		{
			name: "invalid outcome",
			filters: GuardrailAnalyticsFilters{
				Filters: base,
				Outcome: ptrString("unknown_outcome"),
			},
		},
		{
			name: "invalid phase",
			filters: GuardrailAnalyticsFilters{
				Filters: base,
				Phase:   ptrString("pre_flight"),
			},
		},
		{
			name: "invalid action",
			filters: GuardrailAnalyticsFilters{
				Filters: base,
				Action:  ptrString("drop"),
			},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.filters.Validate()
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			var p *problem.Problem
			if !errors.As(err, &p) || p.Status != http.StatusBadRequest || p.Code != "invalid_filter" {
				t.Fatalf("got %v, want 400 invalid_filter", err)
			}
		})
	}
}

func TestParseGuardrailBreakdownDimension(t *testing.T) {
	dim, err := ParseGuardrailBreakdownDimension("")
	if err != nil || dim != GuardrailDimensionCheck {
		t.Fatalf("empty dimension = (%q, %v), want (%q, nil)", dim, err, GuardrailDimensionCheck)
	}
	for _, want := range []GuardrailBreakdownDimension{
		GuardrailDimensionCheck,
		GuardrailDimensionOutcome,
		GuardrailDimensionPhase,
		GuardrailDimensionAction,
		GuardrailDimensionCategory,
	} {
		got, err := ParseGuardrailBreakdownDimension(string(want))
		if err != nil || got != want {
			t.Fatalf("ParseGuardrailBreakdownDimension(%q) = (%q, %v)", want, got, err)
		}
	}
	if _, err := ParseGuardrailBreakdownDimension("invalid_dim"); err == nil {
		t.Fatal("expected error for invalid_dim")
	}
}

func TestReadGuardrailAnalyticsSQLAndAggregates(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	route := "chat-prod"
	projectID := "33333333-3333-7333-8333-333333333333"
	guardrailID := "pii-check"
	outcome := "monitored"
	phase := "input"
	action := "block"

	bucket1 := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	bucket2 := time.Date(2026, 6, 15, 11, 0, 0, 0, time.UTC)

	stub := &telemetryStubQueryer{
		summaryRow: []any{
			int64(20), int64(25), int64(6), int64(5),
			14.5, 11.0, 32.0,
			int64(15), int64(1), int64(1), int64(0), int64(1), int64(3), int64(2), int64(1), int64(1),
		},
		seriesRows: [][]any{
			{
				bucket1,
				int64(10), int64(12), int64(4), int64(3),
				12.0, 10.0, 25.0,
				int64(7), int64(1), int64(0), int64(0), int64(0), int64(3), int64(1), int64(0), int64(0),
			},
			{
				bucket2,
				int64(10), int64(13), int64(2), int64(2),
				nil, nil, nil,
				int64(8), int64(0), int64(1), int64(0), int64(1), int64(0), int64(1), int64(1), int64(1),
			},
		},
	}

	filters := GuardrailAnalyticsFilters{
		Filters: Filters{
			Start:    now.Add(-90 * 24 * time.Hour),
			End:      now,
			Route:    &route,
			Projects: OnlyProjects(projectID),
		},
		GuardrailID: &guardrailID,
		Outcome:     &outcome,
		Phase:       &phase,
		Action:      &action,
	}

	report, err := ReadGuardrailAnalytics(t.Context(), stub, filters, GranularityDay, now)
	if err != nil {
		t.Fatalf("ReadGuardrailAnalytics: %v", err)
	}

	if report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = true for 90-day range with 30-day retention, want false")
	}
	if report.Coverage.RetentionDays != defaultRequestRetentionDays {
		t.Errorf("Coverage.RetentionDays = %d, want %d", report.Coverage.RetentionDays, defaultRequestRetentionDays)
	}

	if report.Summary.EvaluatedRequestCount != 20 || report.Summary.DecisionCount != 25 ||
		report.Summary.TriggeredCount != 6 || report.Summary.TriggeredRequestCount != 5 {
		t.Errorf("Summary counts = %+v", report.Summary)
	}
	if report.Summary.TriggerRate != 0.25 {
		t.Errorf("Summary.TriggerRate = %v, want 0.25", report.Summary.TriggerRate)
	}
	if report.Summary.P95LatencyMS == nil || *report.Summary.P95LatencyMS != 32.0 {
		t.Errorf("Summary.P95LatencyMS = %v, want 32.0", report.Summary.P95LatencyMS)
	}
	if report.Summary.Outcomes.Monitored != 3 || report.Summary.Outcomes.FailedOpen != 2 || report.Summary.Outcomes.FailedClosed != 1 {
		t.Errorf("Summary.Outcomes = %+v", report.Summary.Outcomes)
	}

	if len(report.Items) != 2 {
		t.Fatalf("Items len = %d, want 2", len(report.Items))
	}
	if report.Items[0].TriggerRate != 0.3 {
		t.Errorf("Items[0].TriggerRate = %v, want 0.3", report.Items[0].TriggerRate)
	}
	if report.Items[1].P95LatencyMS != nil {
		t.Errorf("Items[1].P95LatencyMS = %v, want nil", report.Items[1].P95LatencyMS)
	}

	// Verify SQL uses partial GIN index predicate, JSONB containment, unnesting, and project scoping.
	if len(stub.queries) < 3 {
		t.Fatalf("expected at least 3 queries, got %d", len(stub.queries))
	}
	summarySQL := stub.queries[1]
	for _, fragment := range []string{
		"r.guardrail_decisions <> '[]'::jsonb",
		"r.guardrail_decisions @>",
		"jsonb_array_elements(r.guardrail_decisions)",
		"d->>'guardrail_id' =",
		"d->>'outcome' =",
		"d->>'phase' =",
		"d->>'action' =",
		"project_id = ANY(",
		"r.route_slug =",
	} {
		if !strings.Contains(summarySQL, fragment) {
			t.Errorf("summary SQL missing %q:\n%s", fragment, summarySQL)
		}
	}
}

func TestReadGuardrailAnalyticsBreakdownCategory(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	stub := &telemetryStubQueryer{
		seriesRows: [][]any{
			{
				"pii.email",
				int64(8), int64(8), int64(8), int64(8),
				9.5, 8.0, 19.0,
				int64(0), int64(0), int64(5), int64(0), int64(0), int64(3), int64(0), int64(0), int64(0),
			},
		},
	}

	filters := GuardrailAnalyticsFilters{
		Filters: Filters{
			Start:    now.Add(-24 * time.Hour),
			End:      now,
			Projects: AllProjects(),
		},
	}

	report, err := ReadGuardrailAnalyticsBreakdown(t.Context(), stub, filters, GuardrailDimensionCategory, 50, now)
	if err != nil {
		t.Fatalf("ReadGuardrailAnalyticsBreakdown: %v", err)
	}
	if !report.Coverage.RangeComplete {
		t.Errorf("Coverage.RangeComplete = false, want true")
	}
	if len(report.Items) != 1 || report.Items[0].Dimension != "pii.email" {
		t.Fatalf("Items = %+v, want 1 item for pii.email", report.Items)
	}
	if report.Items[0].TriggerRate != 1.0 || report.Items[0].Outcomes.Redacted != 5 || report.Items[0].Outcomes.Monitored != 3 {
		t.Errorf("Item metrics = %+v", report.Items[0])
	}
	if len(stub.queries) < 2 || !strings.Contains(stub.queries[1], "jsonb_array_elements_text") {
		t.Errorf("category breakdown SQL missing jsonb_array_elements_text: %v", stub.queries)
	}
}

func TestRequestFiltersGuardrailContainmentSQL(t *testing.T) {
	var q filterQuery
	f := RequestFilters{
		Projects:         AllProjects(),
		GuardrailID:      ptrString("pii-check"),
		GuardrailOutcome: ptrString("monitored"),
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("RequestFilters.Validate: %v", err)
	}
	f.push(&q)
	sql := q.sql()
	if !strings.Contains(sql, "r.guardrail_decisions <> '[]'::jsonb AND r.guardrail_decisions @> $1::jsonb") {
		t.Fatalf("unexpected guardrail filter SQL: %s", sql)
	}
	if len(q.args) != 1 {
		t.Fatalf("args len = %d, want 1", len(q.args))
	}
	payload, ok := q.args[0].(string)
	if !ok || !strings.Contains(payload, `"guardrail_id":"pii-check"`) || !strings.Contains(payload, `"outcome":"monitored"`) {
		t.Fatalf("unexpected containment JSONB arg: %#v", q.args[0])
	}
}

func ptrString(s string) *string { return &s }
