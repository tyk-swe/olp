package admin

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const (
	maxAnalyticsWindow         = 30 * 24 * time.Hour
	defaultAnalyticsBreakLimit = 50
	maxAnalyticsBreakLimit     = 200
)

type AnalyticsGranularity string

const (
	GranularityHour AnalyticsGranularity = "hour"
	GranularityDay  AnalyticsGranularity = "day"
)

type AnalyticsDimension string

const (
	DimensionServer    AnalyticsDimension = "server"
	DimensionToolAlias AnalyticsDimension = "tool_alias"
	DimensionStatus    AnalyticsDimension = "status"
	DimensionProject   AnalyticsDimension = "project"
	DimensionAPIKey    AnalyticsDimension = "api_key"
)

// ToolCallMetrics holds call volume, error rate, and latency aggregates for a
// summary, time bucket, or breakdown dimension.
type ToolCallMetrics struct {
	CallCount     int64    `json:"call_count"`
	ErrorCount    int64    `json:"error_count"`
	ErrorRate     float64  `json:"error_rate"`
	MeanLatencyMS *float64 `json:"mean_latency_ms"`
	P50LatencyMS  *float64 `json:"p50_latency_ms"`
	P95LatencyMS  *float64 `json:"p95_latency_ms"`
}

// ToolCallAnalyticsPoint is one time-series bucket of MCP tool call analytics.
type ToolCallAnalyticsPoint struct {
	Bucket time.Time `json:"bucket"`
	ToolCallMetrics
}

// ToolCallAnalyticsReport returns summary and time-series MCP tool call metrics.
type ToolCallAnalyticsReport struct {
	Summary ToolCallMetrics          `json:"summary"`
	Items   []ToolCallAnalyticsPoint `json:"items"`
}

// ToolCallBreakdownItem holds MCP tool call metrics for one breakdown dimension value.
type ToolCallBreakdownItem struct {
	Dimension string `json:"dimension"`
	Label     string `json:"label"`
	ToolCallMetrics
}

// ToolCallBreakdownReport returns grouped MCP tool call metrics for a dimension.
type ToolCallBreakdownReport struct {
	Dimension AnalyticsDimension      `json:"dimension"`
	Items     []ToolCallBreakdownItem `json:"items"`
}

type analyticsFilter struct {
	principal authz.Principal
	start     time.Time
	end       time.Time
	project   string
	apiKey    string
	toolset   string
	server    string
	toolAlias string
	status    string
	isError   *bool
}

func (m *ToolCallMetrics) scanTargets() []any {
	return []any{
		&m.CallCount,
		&m.ErrorCount,
		&m.MeanLatencyMS,
		&m.P50LatencyMS,
		&m.P95LatencyMS,
	}
}

func (m *ToolCallMetrics) finalize() {
	if m.CallCount > 0 {
		m.ErrorRate = float64(m.ErrorCount) / float64(m.CallCount)
	} else {
		m.ErrorRate = 0
	}
}

func parseAnalyticsGranularity(raw string) (AnalyticsGranularity, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	if trimmed == "" {
		return GranularityHour, nil
	}
	switch AnalyticsGranularity(trimmed) {
	case GranularityHour, GranularityDay:
		return AnalyticsGranularity(trimmed), nil
	default:
		return "", problem.Fail(400, "invalid_filter", "Use hour or day for granularity.")
	}
}

func parseAnalyticsDimension(raw string) (AnalyticsDimension, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	if trimmed == "" {
		return DimensionServer, nil
	}
	switch AnalyticsDimension(trimmed) {
	case DimensionServer, DimensionToolAlias, DimensionStatus, DimensionProject, DimensionAPIKey:
		return AnalyticsDimension(trimmed), nil
	default:
		return "", problem.Fail(400, "invalid_filter", "Use server, tool_alias, status, project, or api_key for dimension.")
	}
}

func parseAnalyticsLimit(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultAnalyticsBreakLimit, nil
	}
	limit, err := strconv.Atoi(trimmed)
	if err != nil || limit < 1 || limit > maxAnalyticsBreakLimit {
		return 0, problem.Fail(400, "invalid_limit", "Use a limit from 1 to 200.")
	}
	return limit, nil
}

func validateAnalyticsWindow(start, end time.Time) error {
	if !start.Before(end) {
		return problem.Fail(400, "invalid_range", "start must be before end.")
	}
	if end.Sub(start) > maxAnalyticsWindow {
		return problem.Fail(400, "invalid_range", "The analytics time window cannot exceed 30 days.")
	}
	return nil
}

const analyticsMetricColumns = "COUNT(*)::bigint," +
	" COUNT(*) FILTER (WHERE is_error OR status IN ('upstream_error', 'guardrail_blocked', 'refused_unpriced', 'not_accepted'))::bigint," +
	" AVG(duration_ms)::double precision," +
	" percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms)::double precision," +
	" percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms)::double precision"

const analyticsDurationExpr = "CASE WHEN c.completed_at IS NOT NULL THEN EXTRACT(EPOCH FROM (c.completed_at - c.started_at)) * 1000.0 END AS duration_ms"

const analyticsWhereClause = " WHERE c.started_at >= $1" +
	" AND c.started_at < $2" +
	" AND ($3 OR c.project_id = ANY($4::uuid[]))" +
	" AND ($5 = '' OR c.project_id = $5::uuid)" +
	" AND ($6 = '' OR c.api_key_id = $6::uuid)" +
	" AND ($7 = '' OR c.toolset_id = $7::uuid)" +
	" AND ($8 = '' OR c.server_id = $8::uuid)" +
	" AND ($9 = '' OR c.tool_alias = $9)" +
	" AND ($10 = '' OR c.status = $10)" +
	" AND ($11::boolean IS NULL OR c.is_error = $11)"

func (f analyticsFilter) args() []any {
	return []any{
		f.start,
		f.end,
		f.principal.AllProjects,
		f.principal.ProjectIDs(),
		f.project,
		f.apiKey,
		f.toolset,
		f.server,
		f.toolAlias,
		f.status,
		f.isError,
	}
}

func readToolCallAnalytics(ctx context.Context, q database.Queryer, f analyticsFilter, granularity AnalyticsGranularity) (ToolCallAnalyticsReport, error) {
	cte := "WITH call_rows AS (SELECT c.started_at, c.status, c.is_error, " + analyticsDurationExpr +
		" FROM olp.mcp_tool_calls c" + analyticsWhereClause + ")"

	var summary ToolCallMetrics
	if err := q.QueryRow(ctx, cte+" SELECT "+analyticsMetricColumns+" FROM call_rows", f.args()...).Scan(summary.scanTargets()...); err != nil {
		return ToolCallAnalyticsReport{}, fmt.Errorf("read mcp tool call analytics summary: %w", err)
	}
	summary.finalize()

	truncUnit := "hour"
	if granularity == GranularityDay {
		truncUnit = "day"
	}
	seriesSQL := cte +
		" SELECT date_trunc('" + truncUnit + "', started_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, " +
		analyticsMetricColumns +
		" FROM call_rows GROUP BY bucket ORDER BY bucket"
	rows, err := q.Query(ctx, seriesSQL, f.args()...)
	if err != nil {
		return ToolCallAnalyticsReport{}, fmt.Errorf("read mcp tool call analytics series: %w", err)
	}
	defer rows.Close()

	items := []ToolCallAnalyticsPoint{}
	for rows.Next() {
		var point ToolCallAnalyticsPoint
		if err = rows.Scan(append([]any{&point.Bucket}, point.ToolCallMetrics.scanTargets()...)...); err != nil {
			return ToolCallAnalyticsReport{}, fmt.Errorf("read mcp tool call analytics series: %w", err)
		}
		point.finalize()
		point.Bucket = point.Bucket.UTC()
		items = append(items, point)
	}
	if err = rows.Err(); err != nil {
		return ToolCallAnalyticsReport{}, fmt.Errorf("read mcp tool call analytics series: %w", err)
	}

	return ToolCallAnalyticsReport{
		Summary: summary,
		Items:   items,
	}, nil
}

func breakdownDimensionSQL(dimension AnalyticsDimension) (dimExpr, labelExpr, joinClause string) {
	switch dimension {
	case DimensionServer:
		return "c.server_id::text", "COALESCE(s.name, '')", " LEFT JOIN olp.mcp_servers s ON s.id = c.server_id"
	case DimensionToolAlias:
		return "c.tool_alias", "c.tool_alias", ""
	case DimensionStatus:
		return "c.status", "c.status", ""
	case DimensionProject:
		return "c.project_id::text", "COALESCE(p.name, '')", " LEFT JOIN olp.projects p ON p.id = c.project_id"
	case DimensionAPIKey:
		return "c.api_key_id::text", "COALESCE(k.name, '')", " LEFT JOIN olp.api_keys k ON k.id = c.api_key_id"
	default:
		return "c.server_id::text", "COALESCE(s.name, '')", " LEFT JOIN olp.mcp_servers s ON s.id = c.server_id"
	}
}

func readToolCallBreakdown(ctx context.Context, q database.Queryer, f analyticsFilter, dimension AnalyticsDimension, limit int) (ToolCallBreakdownReport, error) {
	dimExpr, labelExpr, joinClause := breakdownDimensionSQL(dimension)
	querySQL := "WITH call_rows AS (SELECT " + dimExpr + " AS dimension, " + labelExpr + " AS label, c.status, c.is_error, " + analyticsDurationExpr +
		" FROM olp.mcp_tool_calls c" + joinClause + analyticsWhereClause + ")" +
		" SELECT dimension, COALESCE(MAX(label), ''), " + analyticsMetricColumns +
		" FROM call_rows GROUP BY dimension ORDER BY 3 DESC, dimension ASC LIMIT $12"

	args := append(f.args(), limit)
	rows, err := q.Query(ctx, querySQL, args...)
	if err != nil {
		return ToolCallBreakdownReport{}, fmt.Errorf("read mcp tool call analytics breakdown: %w", err)
	}
	defer rows.Close()

	items := []ToolCallBreakdownItem{}
	for rows.Next() {
		var item ToolCallBreakdownItem
		if err = rows.Scan(append([]any{&item.Dimension, &item.Label}, item.ToolCallMetrics.scanTargets()...)...); err != nil {
			return ToolCallBreakdownReport{}, fmt.Errorf("read mcp tool call analytics breakdown: %w", err)
		}
		item.finalize()
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return ToolCallBreakdownReport{}, fmt.Errorf("read mcp tool call analytics breakdown: %w", err)
	}

	return ToolCallBreakdownReport{
		Dimension: dimension,
		Items:     items,
	}, nil
}
