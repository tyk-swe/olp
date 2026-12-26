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

// TelemetryMetrics holds error and latency aggregates for a summary or bucket.
type TelemetryMetrics struct {
	RequestCount  int64    `json:"request_count"`
	ErrorCount    int64    `json:"error_count"`
	ErrorRate     float64  `json:"error_rate"`
	MeanLatencyMS *float64 `json:"mean_latency_ms"`
	P50LatencyMS  *float64 `json:"p50_latency_ms"`
	P95LatencyMS  *float64 `json:"p95_latency_ms"`
	P95TTFTMS     *float64 `json:"p95_ttft_ms"`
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

const telemetryColumns = "COUNT(*)::bigint," +
	" COUNT(*) FILTER (WHERE status_code >= 400 OR error_class IS NOT NULL)::bigint," +
	" AVG(total_latency_ms)::double precision," +
	" percentile_cont(0.50) WITHIN GROUP (ORDER BY total_latency_ms)::double precision," +
	" percentile_cont(0.95) WITHIN GROUP (ORDER BY total_latency_ms)::double precision," +
	" percentile_cont(0.95) WITHIN GROUP (ORDER BY ttft_ms)::double precision"

func (m *TelemetryMetrics) scanTargets() []any {
	return []any{
		&m.RequestCount,
		&m.ErrorCount,
		&m.MeanLatencyMS,
		&m.P50LatencyMS,
		&m.P95LatencyMS,
		&m.P95TTFTMS,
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
// with fallback to the request's first_byte_ms.
func (f Filters) telemetryRows(q *filterQuery) {
	q.push("WITH telemetry_rows AS (" +
		"SELECT r.started_at, r.status_code, r.error_class, r.total_latency_ms," +
		" COALESCE(first_output.milliseconds, r.first_byte_ms::numeric) AS ttft_ms" +
		" FROM olp.requests r" +
		" LEFT JOIN LATERAL (" +
		"SELECT min(EXTRACT(epoch FROM a.started_at - r.started_at) * 1000 + (a.routing->>'first_output_ms')::numeric) AS milliseconds" +
		" FROM olp.attempts a" +
		" WHERE a.request_id = r.id AND a.request_started_at = r.started_at AND a.committed" +
		" AND a.routing->>'first_output_ms' IS NOT NULL" +
		") first_output ON true" +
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
	retentionDays, err := readRequestRetentionDays(ctx, q)
	if err != nil {
		return TelemetryReport{}, err
	}
	retainedSince := now.UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	coverage := TelemetryCoverage{
		RangeComplete: !f.Start.Before(retainedSince),
		RetentionDays: retentionDays,
		RetainedSince: retainedSince,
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
