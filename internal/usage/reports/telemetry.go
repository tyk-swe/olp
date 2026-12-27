package reports

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const defaultRequestRetentionDays = 30

// TelemetryCoverage reports whether the requested time window falls entirely
// within the retained raw request history used to compute latency and error
// aggregates.
type TelemetryCoverage struct {
	RangeComplete bool      `json:"range_complete"`
	RetentionDays int       `json:"retention_days"`
	RetainedSince time.Time `json:"retained_since"`
}

// TelemetryMetrics holds error, latency, and throughput aggregates for a
// summary, time bucket, or breakdown dimension.
type TelemetryMetrics struct {
	RequestCount  int64    `json:"request_count"`
	ErrorCount    int64    `json:"error_count"`
	ErrorRate     float64  `json:"error_rate"`
	MeanLatencyMS *float64 `json:"mean_latency_ms"`
	P50LatencyMS  *float64 `json:"p50_latency_ms"`
	P95LatencyMS  *float64 `json:"p95_latency_ms"`
	P95TTFTMS     *float64 `json:"p95_ttft_ms"`
	MeanOutputTPS *float64 `json:"mean_output_tps"`
}

// TelemetryPoint is one time-series bucket of latency and error telemetry.
type TelemetryPoint struct {
	Bucket time.Time `json:"bucket"`
	TelemetryMetrics
}

// TelemetryReport returns summary and bucketed latency and error telemetry
// alongside retention coverage metadata.
type TelemetryReport struct {
	Summary  TelemetryMetrics  `json:"summary"`
	Items    []TelemetryPoint  `json:"items"`
	Coverage TelemetryCoverage `json:"coverage"`
}

// TelemetryBreakdownItem holds latency, error, and throughput aggregates for
// one breakdown dimension value.
type TelemetryBreakdownItem struct {
	Dimension string `json:"dimension"`
	TelemetryMetrics
}

// TelemetryBreakdownReport returns grouped telemetry items alongside retention
// coverage metadata.
type TelemetryBreakdownReport struct {
	Items    []TelemetryBreakdownItem `json:"items"`
	Coverage TelemetryCoverage        `json:"coverage"`
}

const telemetryColumns = "COUNT(*)::bigint," +
	" COUNT(*) FILTER (WHERE status_code >= 400 OR error_class IS NOT NULL)::bigint," +
	" AVG(total_latency_ms)::double precision," +
	" percentile_cont(0.50) WITHIN GROUP (ORDER BY total_latency_ms)::double precision," +
	" percentile_cont(0.95) WITHIN GROUP (ORDER BY total_latency_ms)::double precision," +
	" percentile_cont(0.95) WITHIN GROUP (ORDER BY ttft_ms)::double precision," +
	" AVG(output_tps)::double precision"

const (
	attemptTTFTExpr      = "COALESCE((a.routing->>'first_output_ms')::numeric, a.first_byte_ms::numeric)"
	attemptOutputTPSExpr = "CASE" +
		" WHEN a.completed_at IS NOT NULL" +
		" AND auf.output_tokens IS NOT NULL AND auf.output_tokens > 0" +
		" AND a.latency_ms IS NOT NULL AND a.latency_ms > 0" +
		" THEN (auf.output_tokens::double precision * 1000.0) / (" +
		"CASE" +
		" WHEN " + attemptTTFTExpr + " IS NOT NULL" +
		" AND " + attemptTTFTExpr + " >= 0" +
		" AND " + attemptTTFTExpr + " < a.latency_ms" +
		" THEN (a.latency_ms - " + attemptTTFTExpr + ")::double precision" +
		" ELSE a.latency_ms::double precision" +
		" END" +
		")" +
		" END"
)

func (m *TelemetryMetrics) scanTargets() []any {
	return []any{
		&m.RequestCount,
		&m.ErrorCount,
		&m.MeanLatencyMS,
		&m.P50LatencyMS,
		&m.P95LatencyMS,
		&m.P95TTFTMS,
		&m.MeanOutputTPS,
	}
}

func (m *TelemetryMetrics) finalize() error {
	if m.RequestCount < 0 || m.ErrorCount < 0 || m.ErrorCount > m.RequestCount {
		return errInvalidUsageCount
	}
	if m.RequestCount > 0 {
		m.ErrorRate = float64(m.ErrorCount) / float64(m.RequestCount)
	} else {
		m.ErrorRate = 0
	}
	return nil
}

// telemetryRows opens a CTE over retained raw requests matching the usage
// filters, computing per-request TTFT from committed attempt first_output_ms
// with fallback to the request's first_byte_ms, and per-request output TPS
// from completed attempts with positive output tokens and generation duration.
func (f Filters) telemetryRows(q *filterQuery) {
	q.push("WITH telemetry_rows AS (" +
		"SELECT r.started_at, r.status_code, r.error_class, r.total_latency_ms," +
		" COALESCE(attempt_metrics.milliseconds, r.first_byte_ms::numeric) AS ttft_ms," +
		" attempt_metrics.output_tps" +
		" FROM olp.requests r" +
		" LEFT JOIN LATERAL (" +
		"SELECT" +
		" min(EXTRACT(epoch FROM a.started_at - r.started_at) * 1000 + (a.routing->>'first_output_ms')::numeric)" +
		" FILTER (WHERE a.committed AND a.routing->>'first_output_ms' IS NOT NULL) AS milliseconds," +
		" AVG(" + attemptOutputTPSExpr + ") AS output_tps" +
		" FROM olp.attempts a" +
		" LEFT JOIN olp.attempt_usage_facts auf ON auf.attempt_id = a.id" +
		" WHERE a.request_id = r.id AND a.request_started_at = r.started_at" +
		") attempt_metrics ON true" +
		" WHERE true")
	q.pushBind(" AND r.started_at >= ", f.Start)
	q.pushBind(" AND r.started_at < ", f.End)
	f.telemetryDimensions(q)
	q.push(")")
}

func (f Filters) telemetryDimensions(q *filterQuery) {
	if !f.Projects.all {
		q.push(" AND r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(" + q.bind(f.Projects.ids) + "::uuid[]))")
	}
	if f.Route != nil {
		q.pushBind(" AND r.route_slug = ", *f.Route)
	}
	if f.ProviderID != nil || f.Model != nil || len(f.providerIDs) > 0 {
		q.push(" AND EXISTS (SELECT 1 FROM olp.attempts filter_attempt" +
			" WHERE filter_attempt.request_id = r.id AND filter_attempt.request_started_at = r.started_at")
		if f.ProviderID != nil {
			q.pushBind(" AND filter_attempt.provider_id = ", *f.ProviderID)
		}
		if len(f.providerIDs) > 0 {
			q.push(" AND filter_attempt.provider_id = ANY(" + q.bind(f.providerIDs) + "::uuid[])")
		}
		if f.Model != nil {
			q.pushBind(" AND filter_attempt.upstream_model = ", *f.Model)
		}
		q.push(")")
	}
	if f.APIKey != nil {
		q.pushBind(" AND r.api_key_id = ", *f.APIKey)
	}
	if f.Operation != nil {
		q.pushBind(" AND r.operation = ", *f.Operation)
	}
	f.attributionFilter(q, "r.attribution")
}

func (f Filters) telemetryAttemptDimensions(q *filterQuery) {
	if !f.Projects.all {
		q.push(" AND r.api_key_id IN (SELECT id FROM olp.api_keys WHERE project_id = ANY(" + q.bind(f.Projects.ids) + "::uuid[]))")
	}
	if f.Route != nil {
		q.pushBind(" AND r.route_slug = ", *f.Route)
	}
	if f.ProviderID != nil {
		q.pushBind(" AND a.provider_id = ", *f.ProviderID)
	}
	if len(f.providerIDs) > 0 {
		q.push(" AND a.provider_id = ANY(" + q.bind(f.providerIDs) + "::uuid[])")
	}
	if f.Model != nil {
		q.pushBind(" AND a.upstream_model = ", *f.Model)
	}
	if f.APIKey != nil {
		q.pushBind(" AND r.api_key_id = ", *f.APIKey)
	}
	if f.Operation != nil {
		q.pushBind(" AND r.operation = ", *f.Operation)
	}
	f.attributionFilter(q, "r.attribution")
}

func isAttemptTelemetryDimension(dimension Dimension) bool {
	switch dimension {
	case DimensionProvider, DimensionModel, DimensionModelFamily, DimensionEstimateProvenance:
		return true
	default:
		return false
	}
}

const telemetryProjectDimensionExpression = `COALESCE((SELECT k.project_id::text FROM olp.api_keys k WHERE k.id=r.api_key_id),
 (SELECT rt.project_id::text FROM olp.routes rt WHERE rt.slug=r.route_slug),'unassigned')`

func telemetryDimensionExpression(q *filterQuery, f Filters, dimension Dimension) string {
	switch dimension {
	case DimensionRoute:
		return "r.route_slug"
	case DimensionProvider:
		return "a.provider_id::text"
	case DimensionModel:
		return "a.upstream_model"
	case DimensionAPIKey:
		return "COALESCE(r.api_key_id::text, 'system')"
	case DimensionOperation:
		return "r.operation"
	case DimensionEndUser:
		return "COALESCE(NULLIF(r.end_user_digest, ''), 'unidentified')"
	case DimensionProject:
		return telemetryProjectDimensionExpression
	case DimensionSession:
		return "COALESCE(NULLIF(r.attribution->>'session',''),'unidentified')"
	case DimensionModelFamily:
		return "COALESCE(NULLIF(auf.model_family, ''), 'unknown')"
	case DimensionEstimateProvenance:
		return "COALESCE(NULLIF(auf.estimate_provenance, ''), 'none')"
	case DimensionAttribution:
		return "COALESCE(r.attribution->>" + q.bind(*f.attributionBreakdownKey()) + ", '')"
	default:
		return "r.route_slug"
	}
}

func (f Filters) telemetryBreakdownRows(q *filterQuery, dimension Dimension) {
	dimExpr := telemetryDimensionExpression(q, f, dimension)
	if isAttemptTelemetryDimension(dimension) {
		q.push("WITH telemetry_rows AS (" +
			"SELECT " + dimExpr + " AS dimension," +
			" a.status_code, a.error_class, a.latency_ms AS total_latency_ms," +
			" " + attemptTTFTExpr + " AS ttft_ms," +
			" " + attemptOutputTPSExpr + " AS output_tps" +
			" FROM olp.attempts a" +
			" JOIN olp.requests r ON r.id = a.request_id AND r.started_at = a.request_started_at" +
			" LEFT JOIN olp.attempt_usage_facts auf ON auf.attempt_id = a.id" +
			" WHERE true")
		q.pushBind(" AND r.started_at >= ", f.Start)
		q.pushBind(" AND r.started_at < ", f.End)
		f.telemetryAttemptDimensions(q)
		q.push(")")
		return
	}
	q.push("WITH telemetry_rows AS (" +
		"SELECT " + dimExpr + " AS dimension," +
		" r.status_code, r.error_class, r.total_latency_ms," +
		" COALESCE(attempt_metrics.milliseconds, r.first_byte_ms::numeric) AS ttft_ms," +
		" attempt_metrics.output_tps" +
		" FROM olp.requests r" +
		" LEFT JOIN LATERAL (" +
		"SELECT" +
		" min(EXTRACT(epoch FROM a.started_at - r.started_at) * 1000 + (a.routing->>'first_output_ms')::numeric)" +
		" FILTER (WHERE a.committed AND a.routing->>'first_output_ms' IS NOT NULL) AS milliseconds," +
		" AVG(" + attemptOutputTPSExpr + ") AS output_tps" +
		" FROM olp.attempts a" +
		" LEFT JOIN olp.attempt_usage_facts auf ON auf.attempt_id = a.id" +
		" WHERE a.request_id = r.id AND a.request_started_at = r.started_at" +
		") attempt_metrics ON true" +
		" WHERE true")
	q.pushBind(" AND r.started_at >= ", f.Start)
	q.pushBind(" AND r.started_at < ", f.End)
	f.telemetryDimensions(q)
	q.push(")")
}

func readTelemetryCoverage(ctx context.Context, q database.Queryer, f Filters, now time.Time) (TelemetryCoverage, error) {
	retentionDays, err := readRequestRetentionDays(ctx, q)
	if err != nil {
		return TelemetryCoverage{}, err
	}
	retainedSince := now.UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	return TelemetryCoverage{
		RangeComplete: !f.Start.Before(retainedSince),
		RetentionDays: retentionDays,
		RetainedSince: retainedSince,
	}, nil
}

func readRequestRetentionDays(ctx context.Context, q database.Queryer) (int, error) {
	var value string
	err := q.QueryRow(ctx, `SELECT value FROM olp.settings WHERE key = 'retention.requests_days'`).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultRequestRetentionDays, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read retention.requests_days: %w", err)
	}
	days, err := strconv.Atoi(value)
	if err != nil || days < 1 || days > 3650 {
		return 0, fmt.Errorf("retention setting retention.requests_days is invalid: %q", value)
	}
	return days, nil
}

// ReadTelemetry computes summary and bucketed latency and error-rate telemetry
// directly from retained requests and attempts, along with retention coverage
// metadata indicating whether the requested start precedes the raw request
// retention cutoff.
func ReadTelemetry(ctx context.Context, q database.Queryer, f Filters, granularity Granularity, now time.Time) (TelemetryReport, error) {
	coverage, err := readTelemetryCoverage(ctx, q, f, now)
	if err != nil {
		return TelemetryReport{}, err
	}

	var summaryQuery filterQuery
	f.telemetryRows(&summaryQuery)
	summaryQuery.push(" SELECT " + telemetryColumns + " FROM telemetry_rows")
	var summary TelemetryMetrics
	if err = q.QueryRow(ctx, summaryQuery.sql(), summaryQuery.args...).Scan(summary.scanTargets()...); err != nil {
		return TelemetryReport{}, fmt.Errorf("read usage telemetry summary: %w", err)
	}
	if err = summary.finalize(); err != nil {
		return TelemetryReport{}, err
	}

	var seriesQuery filterQuery
	f.telemetryRows(&seriesQuery)
	seriesQuery.push(" SELECT date_trunc('" + string(granularity) + "', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'" +
		" AS bucket, " + telemetryColumns + " FROM telemetry_rows GROUP BY bucket ORDER BY bucket")
	rows, err := q.Query(ctx, seriesQuery.sql(), seriesQuery.args...)
	if err != nil {
		return TelemetryReport{}, fmt.Errorf("read usage telemetry series: %w", err)
	}
	defer rows.Close()

	items := []TelemetryPoint{}
	for rows.Next() {
		var point TelemetryPoint
		if err = rows.Scan(append([]any{&point.Bucket}, point.TelemetryMetrics.scanTargets()...)...); err != nil {
			return TelemetryReport{}, fmt.Errorf("read usage telemetry series: %w", err)
		}
		if err = point.TelemetryMetrics.finalize(); err != nil {
			return TelemetryReport{}, err
		}
		point.Bucket = point.Bucket.UTC()
		items = append(items, point)
	}
	if err = rows.Err(); err != nil {
		return TelemetryReport{}, fmt.Errorf("read usage telemetry series: %w", err)
	}

	return TelemetryReport{
		Summary:  summary,
		Items:    items,
		Coverage: coverage,
	}, nil
}

const maxTelemetryBreakdownLimit = 200

// ReadTelemetryBreakdown groups retained latency, TTFT, error-rate, and output
// TPS telemetry by the requested usage breakdown dimension. Attempt-scoped
// dimensions (provider, model, model_family, estimate_provenance) aggregate at
// the attempt level; request-scoped dimensions aggregate at the request level.
func ReadTelemetryBreakdown(ctx context.Context, q database.Queryer, f Filters, dimension Dimension, limit int, now time.Time) (TelemetryBreakdownReport, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > maxTelemetryBreakdownLimit {
		limit = maxTelemetryBreakdownLimit
	}
	coverage, err := readTelemetryCoverage(ctx, q, f, now)
	if err != nil {
		return TelemetryBreakdownReport{}, err
	}

	var query filterQuery
	f.telemetryBreakdownRows(&query, dimension)
	query.push(" SELECT dimension, " + telemetryColumns + " FROM telemetry_rows" +
		" GROUP BY dimension ORDER BY 2 DESC, dimension LIMIT ")
	query.push(query.bind(int64(limit)))

	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return TelemetryBreakdownReport{}, fmt.Errorf("read usage telemetry breakdown: %w", err)
	}
	defer rows.Close()

	items := []TelemetryBreakdownItem{}
	for rows.Next() {
		var item TelemetryBreakdownItem
		if err = rows.Scan(append([]any{&item.Dimension}, item.TelemetryMetrics.scanTargets()...)...); err != nil {
			return TelemetryBreakdownReport{}, fmt.Errorf("read usage telemetry breakdown: %w", err)
		}
		if err = item.TelemetryMetrics.finalize(); err != nil {
			return TelemetryBreakdownReport{}, err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return TelemetryBreakdownReport{}, fmt.Errorf("read usage telemetry breakdown: %w", err)
	}

	return TelemetryBreakdownReport{
		Items:    items,
		Coverage: coverage,
	}, nil
}
