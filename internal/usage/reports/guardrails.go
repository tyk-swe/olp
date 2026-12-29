package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

// GuardrailBreakdownDimension selects the grouping axis for guardrail analytics
// breakdowns over retained request decisions.
type GuardrailBreakdownDimension string

const (
	GuardrailDimensionCheck    GuardrailBreakdownDimension = "guardrail_id"
	GuardrailDimensionOutcome  GuardrailBreakdownDimension = "outcome"
	GuardrailDimensionPhase    GuardrailBreakdownDimension = "phase"
	GuardrailDimensionAction   GuardrailBreakdownDimension = "action"
	GuardrailDimensionCategory GuardrailBreakdownDimension = "category"
)

// ParseGuardrailBreakdownDimension validates a guardrail breakdown dimension
// query parameter, defaulting to guardrail_id when empty.
func ParseGuardrailBreakdownDimension(raw string) (GuardrailBreakdownDimension, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return GuardrailDimensionCheck, nil
	}
	switch GuardrailBreakdownDimension(trimmed) {
	case GuardrailDimensionCheck,
		GuardrailDimensionOutcome,
		GuardrailDimensionPhase,
		GuardrailDimensionAction,
		GuardrailDimensionCategory:
		return GuardrailBreakdownDimension(trimmed), nil
	default:
		return "", problem.Fail(http.StatusBadRequest, "invalid_dimension",
			"Use a dimension of guardrail_id, outcome, phase, action, or category.")
	}
}

// GuardrailAnalyticsFilters extends standard usage report Filters with optional
// guardrail decision predicates.
type GuardrailAnalyticsFilters struct {
	Filters
	GuardrailID *string
	Outcome     *string
	Phase       *string
	Action      *string
}

// Validate checks both standard usage filters and guardrail-specific parameters
// against the guardrail domain vocabulary.
func (f GuardrailAnalyticsFilters) Validate() error {
	if err := f.Filters.Validate(); err != nil {
		return err
	}
	if err := validateGuardrailFilter(f.GuardrailID, f.Outcome, f.Phase, f.Action); err != nil {
		return err
	}
	return nil
}

func validateGuardrailFilter(guardrailID, outcome, phase, action *string) error {
	if guardrailID != nil && !guardrail.ValidIdentifier(*guardrailID) {
		return problem.Fail(http.StatusBadRequest, "invalid_filter", "The guardrail_id filter is invalid.")
	}
	if outcome != nil && !guardrail.Outcome(*outcome).Valid() {
		return problem.Fail(http.StatusBadRequest, "invalid_filter",
			"Use a valid guardrail outcome: passed, blocked, redacted, masked, annotated, monitored, failed_open, failed_closed, or skipped.")
	}
	if phase != nil && !guardrail.Phase(*phase).Valid() {
		return problem.Fail(http.StatusBadRequest, "invalid_filter",
			"Use a valid guardrail phase: input, input_parallel, output, output_stream, or output_async.")
	}
	if action != nil && !guardrail.Action(*action).Valid() {
		return problem.Fail(http.StatusBadRequest, "invalid_filter",
			"Use a valid guardrail action: block, redact, mask, or annotate.")
	}
	return nil
}

// GuardrailOutcomeCounts holds decision counts for every outcome in
// internal/domain/guardrail/vocabulary.go.
type GuardrailOutcomeCounts struct {
	Passed       int64 `json:"passed"`
	Blocked      int64 `json:"blocked"`
	Redacted     int64 `json:"redacted"`
	Masked       int64 `json:"masked"`
	Annotated    int64 `json:"annotated"`
	Monitored    int64 `json:"monitored"`
	FailedOpen   int64 `json:"failed_open"`
	FailedClosed int64 `json:"failed_closed"`
	Skipped      int64 `json:"skipped"`
}

// GuardrailAnalyticsMetrics holds trigger volume, trigger rate, outcome
// distribution, and latency aggregates over retained guardrail decisions.
type GuardrailAnalyticsMetrics struct {
	EvaluatedRequestCount int64                  `json:"evaluated_request_count"`
	DecisionCount         int64                  `json:"decision_count"`
	TriggeredCount        int64                  `json:"triggered_count"`
	TriggeredRequestCount int64                  `json:"triggered_request_count"`
	TriggerRate           float64                `json:"trigger_rate"`
	MeanLatencyMS         *float64               `json:"mean_latency_ms"`
	P50LatencyMS          *float64               `json:"p50_latency_ms"`
	P95LatencyMS          *float64               `json:"p95_latency_ms"`
	Outcomes              GuardrailOutcomeCounts `json:"outcomes"`
}

// GuardrailAnalyticsPoint is one time-series bucket of guardrail analytics.
type GuardrailAnalyticsPoint struct {
	Bucket time.Time `json:"bucket"`
	GuardrailAnalyticsMetrics
}

// GuardrailAnalyticsReport returns summary and bucketed guardrail analytics
// alongside retention coverage metadata.
type GuardrailAnalyticsReport struct {
	Summary  GuardrailAnalyticsMetrics `json:"summary"`
	Items    []GuardrailAnalyticsPoint `json:"items"`
	Coverage TelemetryCoverage         `json:"coverage"`
}

// GuardrailAnalyticsBreakdownItem holds guardrail metrics for one breakdown
// dimension value.
type GuardrailAnalyticsBreakdownItem struct {
	Dimension string `json:"dimension"`
	GuardrailAnalyticsMetrics
}

// GuardrailAnalyticsBreakdownReport returns grouped guardrail analytics items
// alongside retention coverage metadata.
type GuardrailAnalyticsBreakdownReport struct {
	Items    []GuardrailAnalyticsBreakdownItem `json:"items"`
	Coverage TelemetryCoverage                 `json:"coverage"`
}

const triggeredOutcomeSQL = "outcome IN ('blocked', 'redacted', 'masked', 'annotated', 'monitored')"

const guardrailAnalyticsColumns = "COUNT(DISTINCT (request_id, started_at))::bigint," +
	" COUNT(*)::bigint," +
	" COUNT(*) FILTER (WHERE " + triggeredOutcomeSQL + ")::bigint," +
	" COUNT(DISTINCT (request_id, started_at)) FILTER (WHERE " + triggeredOutcomeSQL + ")::bigint," +
	" AVG(latency_ms)::double precision," +
	" percentile_cont(0.50) WITHIN GROUP (ORDER BY latency_ms)::double precision," +
	" percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms)::double precision," +
	" COUNT(*) FILTER (WHERE outcome = 'passed')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'blocked')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'redacted')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'masked')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'annotated')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'monitored')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'failed_open')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'failed_closed')::bigint," +
	" COUNT(*) FILTER (WHERE outcome = 'skipped')::bigint"

func (m *GuardrailAnalyticsMetrics) scanTargets() []any {
	return []any{
		&m.EvaluatedRequestCount,
		&m.DecisionCount,
		&m.TriggeredCount,
		&m.TriggeredRequestCount,
		&m.MeanLatencyMS,
		&m.P50LatencyMS,
		&m.P95LatencyMS,
		&m.Outcomes.Passed,
		&m.Outcomes.Blocked,
		&m.Outcomes.Redacted,
		&m.Outcomes.Masked,
		&m.Outcomes.Annotated,
		&m.Outcomes.Monitored,
		&m.Outcomes.FailedOpen,
		&m.Outcomes.FailedClosed,
		&m.Outcomes.Skipped,
	}
}

func (m *GuardrailAnalyticsMetrics) finalize() error {
	if m.EvaluatedRequestCount < 0 || m.DecisionCount < 0 || m.TriggeredCount < 0 ||
		m.TriggeredRequestCount < 0 || m.TriggeredRequestCount > m.EvaluatedRequestCount ||
		m.TriggeredCount > m.DecisionCount {
		return errInvalidUsageCount
	}
	if m.EvaluatedRequestCount > 0 {
		m.TriggerRate = float64(m.TriggeredRequestCount) / float64(m.EvaluatedRequestCount)
	} else {
		m.TriggerRate = 0
	}
	return nil
}

// guardrailDecisionContainment builds a JSONB array containment literal
// matching one element with all provided guardrail fields so PostgreSQL can use
// the partial GIN index on olp.requests.guardrail_decisions.
func guardrailDecisionContainment(guardrailID, outcome, phase, action *string) (string, bool) {
	probe := map[string]string{}
	if guardrailID != nil {
		probe["guardrail_id"] = *guardrailID
	}
	if outcome != nil {
		probe["outcome"] = *outcome
	}
	if phase != nil {
		probe["phase"] = *phase
	}
	if action != nil {
		probe["action"] = *action
	}
	if len(probe) == 0 {
		return "", false
	}
	raw, _ := json.Marshal([]map[string]string{probe})
	return string(raw), true
}

func appendGuardrailContainment(q *filterQuery, guardrailID, outcome, phase, action *string) {
	if containment, ok := guardrailDecisionContainment(guardrailID, outcome, phase, action); ok {
		q.push(" AND r.guardrail_decisions <> '[]'::jsonb AND r.guardrail_decisions @> " + q.bind(containment) + "::jsonb")
	}
}

func (f GuardrailAnalyticsFilters) decisionRows(q *filterQuery, extraSelect, extraFrom string) {
	q.push("WITH decision_rows AS (" +
		"SELECT r.id AS request_id, r.started_at," +
		" d->>'guardrail_id' AS guardrail_id," +
		" d->>'outcome' AS outcome," +
		" d->>'phase' AS phase," +
		" d->>'action' AS action," +
		" NULLIF(d->>'latency_ms', '')::double precision AS latency_ms")
	if extraSelect != "" {
		q.push(", " + extraSelect)
	}
	q.push(" FROM olp.requests r" +
		" CROSS JOIN LATERAL jsonb_array_elements(r.guardrail_decisions) AS d")
	if extraFrom != "" {
		q.push(" " + extraFrom)
	}
	q.push(" WHERE r.guardrail_decisions <> '[]'::jsonb")
	q.pushBind(" AND r.started_at >= ", f.Start)
	q.pushBind(" AND r.started_at < ", f.End)
	f.telemetryDimensions(q)
	if containment, ok := guardrailDecisionContainment(f.GuardrailID, f.Outcome, f.Phase, f.Action); ok {
		q.push(" AND r.guardrail_decisions @> " + q.bind(containment) + "::jsonb")
	}
	if f.GuardrailID != nil {
		q.pushBind(" AND d->>'guardrail_id' = ", *f.GuardrailID)
	}
	if f.Outcome != nil {
		q.pushBind(" AND d->>'outcome' = ", *f.Outcome)
	}
	if f.Phase != nil {
		q.pushBind(" AND d->>'phase' = ", *f.Phase)
	}
	if f.Action != nil {
		q.pushBind(" AND d->>'action' = ", *f.Action)
	}
	q.push(")")
}

// ReadGuardrailAnalytics computes summary and bucketed guardrail trigger,
// outcome, and latency analytics directly from retained requests, along with
// retention coverage metadata.
func ReadGuardrailAnalytics(ctx context.Context, q database.Queryer, f GuardrailAnalyticsFilters, granularity Granularity, now time.Time) (GuardrailAnalyticsReport, error) {
	coverage, err := readTelemetryCoverage(ctx, q, f.Filters, now)
	if err != nil {
		return GuardrailAnalyticsReport{}, err
	}

	var summaryQuery filterQuery
	f.decisionRows(&summaryQuery, "", "")
	summaryQuery.push(" SELECT " + guardrailAnalyticsColumns + " FROM decision_rows")
	var summary GuardrailAnalyticsMetrics
	if err = q.QueryRow(ctx, summaryQuery.sql(), summaryQuery.args...).Scan(summary.scanTargets()...); err != nil {
		return GuardrailAnalyticsReport{}, fmt.Errorf("read guardrail analytics summary: %w", err)
	}
	if err = summary.finalize(); err != nil {
		return GuardrailAnalyticsReport{}, err
	}

	var seriesQuery filterQuery
	f.decisionRows(&seriesQuery, "", "")
	seriesQuery.push(" SELECT date_trunc('" + string(granularity) + "', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'" +
		" AS bucket, " + guardrailAnalyticsColumns + " FROM decision_rows GROUP BY bucket ORDER BY bucket")
	rows, err := q.Query(ctx, seriesQuery.sql(), seriesQuery.args...)
	if err != nil {
		return GuardrailAnalyticsReport{}, fmt.Errorf("read guardrail analytics series: %w", err)
	}
	defer rows.Close()

	items := []GuardrailAnalyticsPoint{}
	for rows.Next() {
		var point GuardrailAnalyticsPoint
		if err = rows.Scan(append([]any{&point.Bucket}, point.GuardrailAnalyticsMetrics.scanTargets()...)...); err != nil {
			return GuardrailAnalyticsReport{}, fmt.Errorf("read guardrail analytics series: %w", err)
		}
		if err = point.GuardrailAnalyticsMetrics.finalize(); err != nil {
			return GuardrailAnalyticsReport{}, err
		}
		point.Bucket = point.Bucket.UTC()
		items = append(items, point)
	}
	if err = rows.Err(); err != nil {
		return GuardrailAnalyticsReport{}, fmt.Errorf("read guardrail analytics series: %w", err)
	}

	return GuardrailAnalyticsReport{
		Summary:  summary,
		Items:    items,
		Coverage: coverage,
	}, nil
}

// ReadGuardrailAnalyticsBreakdown groups retained guardrail analytics by
// guardrail_id, outcome, phase, action, or category.
func ReadGuardrailAnalyticsBreakdown(ctx context.Context, q database.Queryer, f GuardrailAnalyticsFilters, dimension GuardrailBreakdownDimension, limit int, now time.Time) (GuardrailAnalyticsBreakdownReport, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > maxTelemetryBreakdownLimit {
		limit = maxTelemetryBreakdownLimit
	}
	coverage, err := readTelemetryCoverage(ctx, q, f.Filters, now)
	if err != nil {
		return GuardrailAnalyticsBreakdownReport{}, err
	}

	var extraSelect, extraFrom, dimColumn string
	switch dimension {
	case GuardrailDimensionCategory:
		extraSelect = "cat.value AS dimension"
		extraFrom = "CROSS JOIN LATERAL jsonb_array_elements_text(COALESCE(d->'categories', '[]'::jsonb)) AS cat(value)"
		dimColumn = "dimension"
	case GuardrailDimensionOutcome:
		dimColumn = "outcome"
	case GuardrailDimensionPhase:
		dimColumn = "phase"
	case GuardrailDimensionAction:
		dimColumn = "action"
	default:
		dimColumn = "guardrail_id"
	}

	var query filterQuery
	f.decisionRows(&query, extraSelect, extraFrom)
	query.push(" SELECT " + dimColumn + " AS dimension, " + guardrailAnalyticsColumns +
		" FROM decision_rows GROUP BY 1 ORDER BY 4 DESC, 3 DESC, 1 LIMIT ")
	query.push(query.bind(int64(limit)))

	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return GuardrailAnalyticsBreakdownReport{}, fmt.Errorf("read guardrail analytics breakdown: %w", err)
	}
	defer rows.Close()

	items := []GuardrailAnalyticsBreakdownItem{}
	for rows.Next() {
		var item GuardrailAnalyticsBreakdownItem
		if err = rows.Scan(append([]any{&item.Dimension}, item.GuardrailAnalyticsMetrics.scanTargets()...)...); err != nil {
			return GuardrailAnalyticsBreakdownReport{}, fmt.Errorf("read guardrail analytics breakdown: %w", err)
		}
		if err = item.GuardrailAnalyticsMetrics.finalize(); err != nil {
			return GuardrailAnalyticsBreakdownReport{}, err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return GuardrailAnalyticsBreakdownReport{}, fmt.Errorf("read guardrail analytics breakdown: %w", err)
	}

	return GuardrailAnalyticsBreakdownReport{
		Items:    items,
		Coverage: coverage,
	}, nil
}
