package reports

import (
	"context"
	"fmt"
	"time"

	"github.com/tyk-swe/olp/internal/platform/database"
)

// FeedbackMetrics holds weighted feedback aggregates for a summary, time
// bucket, or breakdown dimension. WeightedScore is nil when FeedbackCount is 0
// so unrated slices remain distinct from a neutral 0.0 score.
type FeedbackMetrics struct {
	FeedbackCount     int64    `json:"feedback_count"`
	RatedRequestCount int64    `json:"rated_request_count"`
	WeightedScore     *float64 `json:"weighted_score"`
}

// FeedbackDistributionBucket is one fixed score-range bucket on the -10 to +10
// feedback scale.
type FeedbackDistributionBucket struct {
	Label string  `json:"label"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Count int64   `json:"count"`
}

// FeedbackDistribution summarizes negative, neutral, and positive feedback
// counts alongside fixed histogram buckets across the -10 to +10 scale.
type FeedbackDistribution struct {
	NegativeCount int64                        `json:"negative_count"`
	NeutralCount  int64                        `json:"neutral_count"`
	PositiveCount int64                        `json:"positive_count"`
	Buckets       []FeedbackDistributionBucket `json:"buckets"`
}

// FeedbackPoint is one time-series bucket of aggregated feedback.
type FeedbackPoint struct {
	Bucket time.Time `json:"bucket"`
	FeedbackMetrics
}

// FeedbackReport returns summary metrics, score distribution, time-series
// buckets, and retention coverage metadata.
type FeedbackReport struct {
	Summary      FeedbackMetrics      `json:"summary"`
	Distribution FeedbackDistribution `json:"distribution"`
	Items        []FeedbackPoint      `json:"items"`
	Coverage     TelemetryCoverage    `json:"coverage"`
}

// FeedbackBreakdownItem holds aggregated feedback for one breakdown dimension
// value.
type FeedbackBreakdownItem struct {
	Dimension string `json:"dimension"`
	FeedbackMetrics
}

// FeedbackBreakdownReport returns grouped feedback items alongside retention
// coverage metadata.
type FeedbackBreakdownReport struct {
	Items    []FeedbackBreakdownItem `json:"items"`
	Coverage TelemetryCoverage       `json:"coverage"`
}

const feedbackMetricColumns = "COUNT(*)::bigint," +
	" COUNT(DISTINCT request_id)::bigint," +
	" CASE WHEN SUM(weight) > 0 THEN SUM(value * weight) / SUM(weight) ELSE AVG(value) END::double precision"

const feedbackDistributionColumns = "COUNT(*) FILTER (WHERE value <= -5)::bigint," +
	" COUNT(*) FILTER (WHERE value > -5 AND value < 0)::bigint," +
	" COUNT(*) FILTER (WHERE value = 0)::bigint," +
	" COUNT(*) FILTER (WHERE value > 0 AND value < 5)::bigint," +
	" COUNT(*) FILTER (WHERE value >= 5)::bigint"

func (m *FeedbackMetrics) scanTargets() []any {
	return []any{
		&m.FeedbackCount,
		&m.RatedRequestCount,
		&m.WeightedScore,
	}
}

func (m *FeedbackMetrics) finalize() error {
	if m.FeedbackCount < 0 || m.RatedRequestCount < 0 || m.RatedRequestCount > m.FeedbackCount {
		return errInvalidUsageCount
	}
	if m.FeedbackCount == 0 || m.RatedRequestCount == 0 {
		m.WeightedScore = nil
	}
	return nil
}

func buildFeedbackDistribution(counts [5]int64) (FeedbackDistribution, error) {
	for _, c := range counts {
		if c < 0 {
			return FeedbackDistribution{}, errInvalidUsageCount
		}
	}
	return FeedbackDistribution{
		NegativeCount: counts[0] + counts[1],
		NeutralCount:  counts[2],
		PositiveCount: counts[3] + counts[4],
		Buckets: []FeedbackDistributionBucket{
			{Label: "-10 to -5", Min: -10, Max: -5, Count: counts[0]},
			{Label: "-5 to 0", Min: -5, Max: 0, Count: counts[1]},
			{Label: "0", Min: 0, Max: 0, Count: counts[2]},
			{Label: "0 to +5", Min: 0, Max: 5, Count: counts[3]},
			{Label: "+5 to +10", Min: 5, Max: 10, Count: counts[4]},
		},
	}, nil
}

// requestFeedbackRows opens a CTE starting from olp.request_feedback joined to
// retained olp.requests so queries short-circuit immediately when no feedback
// has been recorded.
func (f Filters) requestFeedbackRows(q *filterQuery, firstColumn string) {
	q.push("WITH feedback_rows AS (" +
		"SELECT " + firstColumn + "," +
		" rf.request_id, rf.value, rf.weight" +
		" FROM olp.request_feedback rf" +
		" JOIN olp.requests r ON r.id = rf.request_id AND r.started_at = rf.request_started_at" +
		" WHERE true")
	q.pushBind(" AND rf.request_started_at >= ", f.Start)
	q.pushBind(" AND rf.request_started_at < ", f.End)
	q.pushBind(" AND r.started_at >= ", f.Start)
	q.pushBind(" AND r.started_at < ", f.End)
	f.telemetryDimensions(q)
	q.push(")")
}

func (f Filters) feedbackRequestOnlyDimensions(q *filterQuery) {
	if !f.Projects.all {
		q.push(" AND r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(" + q.bind(f.Projects.ids) + "::uuid[]))")
	}
	if f.Route != nil {
		q.pushBind(" AND r.route_slug = ", *f.Route)
	}
	if f.APIKey != nil {
		q.pushBind(" AND r.api_key_id = ", *f.APIKey)
	}
	if f.Operation != nil {
		q.pushBind(" AND r.operation = ", *f.Operation)
	}
	f.attributionFilter(q, "r.attribution")
}

func (f Filters) feedbackBreakdownRows(q *filterQuery, dimension Dimension) {
	dimExpr := telemetryDimensionExpression(q, f, dimension)
	if isAttemptTelemetryDimension(dimension) {
		q.push("WITH feedback_rows AS (" +
			"SELECT dim.dimension, rf.request_id, rf.value, rf.weight" +
			" FROM olp.request_feedback rf" +
			" JOIN olp.requests r ON r.id = rf.request_id AND r.started_at = rf.request_started_at" +
			" JOIN LATERAL (" +
			"SELECT DISTINCT " + dimExpr + " AS dimension" +
			" FROM olp.attempts a" +
			" LEFT JOIN olp.attempt_usage_facts auf ON auf.attempt_id = a.id" +
			" WHERE a.request_id = r.id AND a.request_started_at = r.started_at")
		if f.ProviderID != nil {
			q.pushBind(" AND a.provider_id = ", *f.ProviderID)
		}
		if len(f.providerIDs) > 0 {
			q.push(" AND a.provider_id = ANY(" + q.bind(f.providerIDs) + "::uuid[])")
		}
		if f.Model != nil {
			q.pushBind(" AND a.upstream_model = ", *f.Model)
		}
		q.push(") dim ON true WHERE true")
		q.pushBind(" AND rf.request_started_at >= ", f.Start)
		q.pushBind(" AND rf.request_started_at < ", f.End)
		q.pushBind(" AND r.started_at >= ", f.Start)
		q.pushBind(" AND r.started_at < ", f.End)
		f.feedbackRequestOnlyDimensions(q)
		q.push(")")
		return
	}
	f.requestFeedbackRows(q, dimExpr+" AS dimension")
}

// ReadFeedback computes summary metrics, fixed score distribution buckets, and
// time-bucketed weighted feedback directly from retained requests and their
// feedback entries, alongside retention coverage metadata.
func ReadFeedback(ctx context.Context, q database.Queryer, f Filters, granularity Granularity, now time.Time) (FeedbackReport, error) {
	coverage, err := readTelemetryCoverage(ctx, q, f, now)
	if err != nil {
		return FeedbackReport{}, err
	}

	var summaryQuery filterQuery
	f.requestFeedbackRows(&summaryQuery, "r.started_at")
	summaryQuery.push(" SELECT " + feedbackMetricColumns + ", " + feedbackDistributionColumns + " FROM feedback_rows")

	var summary FeedbackMetrics
	var distCounts [5]int64
	scanArgs := append(summary.scanTargets(),
		&distCounts[0], &distCounts[1], &distCounts[2], &distCounts[3], &distCounts[4],
	)
	if err = q.QueryRow(ctx, summaryQuery.sql(), summaryQuery.args...).Scan(scanArgs...); err != nil {
		return FeedbackReport{}, fmt.Errorf("read usage feedback summary: %w", err)
	}
	if err = summary.finalize(); err != nil {
		return FeedbackReport{}, err
	}
	distribution, err := buildFeedbackDistribution(distCounts)
	if err != nil {
		return FeedbackReport{}, err
	}

	var seriesQuery filterQuery
	f.requestFeedbackRows(&seriesQuery, "r.started_at")
	seriesQuery.push(" SELECT date_trunc('" + string(granularity) + "', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'" +
		" AS bucket, " + feedbackMetricColumns + " FROM feedback_rows GROUP BY bucket ORDER BY bucket")
	rows, err := q.Query(ctx, seriesQuery.sql(), seriesQuery.args...)
	if err != nil {
		return FeedbackReport{}, fmt.Errorf("read usage feedback series: %w", err)
	}
	defer rows.Close()

	items := []FeedbackPoint{}
	for rows.Next() {
		var point FeedbackPoint
		if err = rows.Scan(append([]any{&point.Bucket}, point.FeedbackMetrics.scanTargets()...)...); err != nil {
			return FeedbackReport{}, fmt.Errorf("read usage feedback series: %w", err)
		}
		if err = point.FeedbackMetrics.finalize(); err != nil {
			return FeedbackReport{}, err
		}
		point.Bucket = point.Bucket.UTC()
		items = append(items, point)
	}
	if err = rows.Err(); err != nil {
		return FeedbackReport{}, fmt.Errorf("read usage feedback series: %w", err)
	}

	return FeedbackReport{
		Summary:      summary,
		Distribution: distribution,
		Items:        items,
		Coverage:     coverage,
	}, nil
}

// ReadFeedbackBreakdown groups weighted feedback metrics by the requested usage
// breakdown dimension over retained requests. Attempt-scoped dimensions
// deduplicate distinct dimension values per request so retries on the same
// model or provider do not double-count feedback entries.
func ReadFeedbackBreakdown(ctx context.Context, q database.Queryer, f Filters, dimension Dimension, limit int, now time.Time) (FeedbackBreakdownReport, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > maxTelemetryBreakdownLimit {
		limit = maxTelemetryBreakdownLimit
	}
	coverage, err := readTelemetryCoverage(ctx, q, f, now)
	if err != nil {
		return FeedbackBreakdownReport{}, err
	}

	var query filterQuery
	f.feedbackBreakdownRows(&query, dimension)
	query.push(" SELECT dimension, " + feedbackMetricColumns + " FROM feedback_rows" +
		" GROUP BY dimension ORDER BY 3 DESC, 2 DESC, dimension LIMIT ")
	query.push(query.bind(int64(limit)))

	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return FeedbackBreakdownReport{}, fmt.Errorf("read usage feedback breakdown: %w", err)
	}
	defer rows.Close()

	items := []FeedbackBreakdownItem{}
	for rows.Next() {
		var item FeedbackBreakdownItem
		if err = rows.Scan(append([]any{&item.Dimension}, item.FeedbackMetrics.scanTargets()...)...); err != nil {
			return FeedbackBreakdownReport{}, fmt.Errorf("read usage feedback breakdown: %w", err)
		}
		if err = item.FeedbackMetrics.finalize(); err != nil {
			return FeedbackBreakdownReport{}, err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return FeedbackBreakdownReport{}, fmt.Errorf("read usage feedback breakdown: %w", err)
	}

	return FeedbackBreakdownReport{
		Items:    items,
		Coverage: coverage,
	}, nil
}
