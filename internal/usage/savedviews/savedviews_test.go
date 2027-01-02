package savedviews

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func requireProblem(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *problem.Problem, got %v", err)
	}
	return p
}

func TestValidateVisibilityScope(t *testing.T) {
	projID := "123e4567-e89b-12d3-a456-426614174000"
	badID := "not-a-uuid"

	got, err := ValidateVisibilityScope(VisibilityProject, &projID)
	if err != nil || got == nil || *got != projID {
		t.Fatalf("project visibility = %v, %v", got, err)
	}
	if p := requireProblem(t, func() error { _, e := ValidateVisibilityScope(VisibilityProject, nil); return e }()); p.Status != 400 {
		t.Fatalf("project without id gave %d, want 400", p.Status)
	}
	if p := requireProblem(t, func() error { _, e := ValidateVisibilityScope(VisibilityProject, &badID); return e }()); p.Status != 400 {
		t.Fatalf("project with bad uuid gave %d, want 400", p.Status)
	}
	if p := requireProblem(t, func() error { _, e := ValidateVisibilityScope(VisibilityPersonal, &projID); return e }()); p.Status != 400 {
		t.Fatalf("personal with project_id gave %d, want 400", p.Status)
	}
	if p := requireProblem(t, func() error { _, e := ValidateVisibilityScope(VisibilityInstallation, &projID); return e }()); p.Status != 400 {
		t.Fatalf("installation with project_id gave %d, want 400", p.Status)
	}
	if got, err := ValidateVisibilityScope(VisibilityPersonal, nil); err != nil || got != nil {
		t.Fatalf("personal visibility = %v, %v", got, err)
	}
}

func TestFiltersNormalizeAndValidate(t *testing.T) {
	core, prod, anyMatch, sess := "core", "prod", "any", "sess-1"
	start, end, dim, gran := "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z", "route", "hour"
	validUsage := Filters{
		Start:            &start,
		End:              &end,
		Dimension:        &dim,
		Granularity:      &gran,
		SessionID:        &sess,
		AttributionMatch: &anyMatch,
		Attributions: []AttributionTag{
			{Key: "team", Value: &core},
			{Key: "env", Value: &prod},
		},
	}
	if _, err := validUsage.NormalizeAndValidate(ScopeUsage); err != nil {
		t.Fatalf("valid usage filters rejected: %v", err)
	}

	// Usage view rejects history-only fields
	statusClass := "5xx"
	if p := requireProblem(t, func() error { _, e := (Filters{StatusClass: &statusClass}).NormalizeAndValidate(ScopeUsage); return e }()); p.Status != 400 {
		t.Fatalf("usage view with status_class gave %d, want 400", p.Status)
	}
	// History view rejects usage-only fields
	if p := requireProblem(t, func() error { _, e := (Filters{Dimension: &dim}).NormalizeAndValidate(ScopeHistory); return e }()); p.Status != 400 {
		t.Fatalf("history view with dimension gave %d, want 400", p.Status)
	}

	// Valid history view
	traceID := "0123456789abcdef0123456789abcdef"
	validHistory := Filters{
		StatusClass: &statusClass,
		TraceID:     &traceID,
		SessionID:   &sess,
		Attributions: []AttributionTag{
			{Key: "team", Value: &core},
		},
	}
	if _, err := validHistory.NormalizeAndValidate(ScopeHistory); err != nil {
		t.Fatalf("valid history filters rejected: %v", err)
	}

	// Conflicting session_id and session attribution tag rejected with 422
	otherSess := "sess-2"
	_, err := (Filters{
		SessionID:    &sess,
		Attributions: []AttributionTag{{Key: "session", Value: &otherSess}},
	}).NormalizeAndValidate(ScopeHistory)
	if p := requireProblem(t, err); p.Status != 422 {
		t.Fatalf("conflicting session gave %d, want 422", p.Status)
	}
}

func TestHistoryViewKeepsPayloadAndGuardrailFilters(t *testing.T) {
	const body = `{"route":"chat","search":"invoice","has_payload":true,"guardrail_id":"pii","guardrail_outcome":"blocked"}`
	var filters Filters
	if err := json.Unmarshal([]byte(body), &filters); err != nil {
		t.Fatal(err)
	}
	got, err := filters.NormalizeAndValidate(ScopeHistory)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(got)
	if err != nil || string(stored) != body {
		t.Fatalf("stored filters = %s, %v; want %s", stored, err, body)
	}
	if _, err := filters.NormalizeAndValidate(ScopeUsage); err == nil {
		t.Error("usage view accepted request history filters")
	}
	for _, invalid := range []Filters{
		{Search: new("invoice"), HasPayload: new(false)},
		{Search: new("invoice"), GuardrailOutcome: new("blocked")},
		{Search: new(strings.Repeat("a", 201))},
		{GuardrailID: new("not a check")},
		{GuardrailOutcome: new("unknown")},
	} {
		if _, err := invalid.NormalizeAndValidate(ScopeHistory); err == nil {
			t.Errorf("accepted %+v", invalid)
		}
	}
}

func TestMetricAndFeedbackFiltersRespectScope(t *testing.T) {
	usage := Filters{Metric: new("latency")}
	history := Filters{HasFeedback: new(true), FeedbackMin: new(0.0), FeedbackMax: new(4.5)}
	if got, err := usage.NormalizeAndValidate(ScopeUsage); err != nil || got.Metric == nil || *got.Metric != "latency" {
		t.Fatalf("usage metric = %+v, %v", got, err)
	}
	if got, err := history.NormalizeAndValidate(ScopeHistory); err != nil || got.FeedbackMin == nil || *got.FeedbackMin != 0 {
		t.Fatalf("history feedback = %+v, %v", got, err)
	}
	for _, tc := range []struct {
		scope   Scope
		filters Filters
	}{
		{ScopeHistory, usage},
		{ScopeUsage, history},
		{ScopeUsage, Filters{Metric: new("unknown")}},
		{ScopeHistory, Filters{HasFeedback: new(false), FeedbackMax: new(0.0)}},
		{ScopeUsage, Filters{View: new("traces")}},
		{ScopeHistory, Filters{View: new("unknown")}},
	} {
		if _, err := tc.filters.NormalizeAndValidate(tc.scope); err == nil {
			t.Errorf("%s accepted %+v", tc.scope, tc.filters)
		}
	}
	for _, validView := range []string{"requests", "traces", "sessions"} {
		got, err := (Filters{View: &validView}).NormalizeAndValidate(ScopeHistory)
		if err != nil || got.View == nil || *got.View != validView {
			t.Errorf("history view %q = %+v, %v", validView, got.View, err)
		}
	}
}
