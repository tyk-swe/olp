package reports

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage"
)

const (
	// DefaultTraceRequestLimit bounds gateway requests returned in one trace waterfall response.
	DefaultTraceRequestLimit = 200
	// DefaultTraceSpanLimit bounds OTLP spans returned in one trace waterfall response.
	DefaultTraceSpanLimit = 500
	// DefaultCollectionWindow bounds ListTraces and ListSessions when started_after is omitted.
	DefaultCollectionWindow = 24 * time.Hour
)

// TraceSpanItem represents one ingested OTLP span returned in a trace waterfall.
type TraceSpanItem struct {
	ID           string         `json:"id"`
	ProjectID    string         `json:"project_id"`
	APIKeyID     string         `json:"api_key_id"`
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID *string        `json:"parent_span_id"`
	RunID        *string        `json:"run_id"`
	AttemptID    *string        `json:"attempt_id"`
	StartedNanos string         `json:"started_nanos"`
	EndedNanos   string         `json:"ended_nanos"`
	DurationMS   int64          `json:"duration_ms"`
	Category     string         `json:"category"`
	Status       int16          `json:"status"`
	InputTokens  *int64         `json:"input_tokens"`
	OutputTokens *int64         `json:"output_tokens"`
	HTTPStatus   *int64         `json:"http_status"`
	Attributes   map[string]any `json:"attributes"`
	ReceivedAt   time.Time      `json:"received_at"`
}

// TraceTotals holds server-computed aggregate totals for a trace across all
// authorized correlated gateway requests and ingested OTLP spans.
type TraceTotals struct {
	RequestCount      int64   `json:"request_count"`
	SpanCount         int64   `json:"span_count"`
	ErrorCount        int64   `json:"error_count"`
	TotalDurationMS   *int64  `json:"total_duration_ms"`
	InputTokens       int64   `json:"input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	CachedInputTokens int64   `json:"cached_input_tokens"`
	EstimatedCost     *string `json:"estimated_cost"`
	Charge            *string `json:"charge"`
	Currency          *string `json:"currency"`
	Unpriced          bool    `json:"unpriced"`
}

// TraceResponse is the unified waterfall payload for a single OpenTelemetry trace.
type TraceResponse struct {
	TraceID           string            `json:"trace_id"`
	TraceURL          *string           `json:"trace_url,omitempty"`
	Requests          []RequestListItem `json:"requests"`
	Spans             []TraceSpanItem   `json:"spans"`
	Totals            TraceTotals       `json:"totals"`
	RequestsTruncated bool              `json:"requests_truncated"`
	SpansTruncated    bool              `json:"spans_truncated"`
	RequestLimit      int               `json:"request_limit"`
	SpanLimit         int               `json:"span_limit"`
}

// TraceListItem is one lean grouped trace summary row returned by GET /api/v1/traces.
type TraceListItem struct {
	TraceID           string    `json:"trace_id"`
	LatestActivityAt  time.Time `json:"latest_activity_at"`
	FirstStartedAt    time.Time `json:"first_started_at"`
	PrimaryRoute      *string   `json:"primary_route"`
	PrimaryOperation  *string   `json:"primary_operation"`
	RequestCount      int64     `json:"request_count"`
	SpanCount         int64     `json:"span_count"`
	ErrorCount        int64     `json:"error_count"`
	TotalDurationMS   *int64    `json:"total_duration_ms"`
	InputTokens       int64     `json:"input_tokens"`
	OutputTokens      int64     `json:"output_tokens"`
	CachedInputTokens int64     `json:"cached_input_tokens"`
	EstimatedCost     *string   `json:"estimated_cost"`
	Charge            *string   `json:"charge"`
	Currency          *string   `json:"currency"`
	Unpriced          bool      `json:"unpriced"`
}

// SessionSummary aggregates latency, token, cost, charge, and error totals
// across all requests belonging to a session within the caller's scope.
type SessionSummary struct {
	SessionID             string     `json:"session_id"`
	RequestCount          int64      `json:"request_count"`
	ErrorCount            int64      `json:"error_count"`
	TotalLatencyMS        int64      `json:"total_latency_ms"`
	AvgLatencyMS          *int64     `json:"avg_latency_ms"`
	MaxLatencyMS          *int64     `json:"max_latency_ms"`
	WallDurationMS        *int64     `json:"wall_duration_ms"`
	FirstStartedAt        *time.Time `json:"first_started_at"`
	LastCompletedAt       *time.Time `json:"last_completed_at"`
	InputTokens           int64      `json:"input_tokens"`
	OutputTokens          int64      `json:"output_tokens"`
	CachedInputTokens     int64      `json:"cached_input_tokens"`
	CacheWriteInputTokens int64      `json:"cache_write_input_tokens"`
	EstimatedCost         *string    `json:"estimated_cost"`
	Charge                *string    `json:"charge"`
	Currency              *string    `json:"currency"`
	UnpricedCount         int64      `json:"unpriced_count"`
}

// TraceQueryOptions configures bounded trace waterfall reads.
type TraceQueryOptions struct {
	Projects     ProjectScope
	ProjectID    *string
	RequestLimit int
	SpanLimit    int
}

func normalizeTraceLimits(requestLimit, spanLimit int) (int, int) {
	if requestLimit <= 0 {
		requestLimit = DefaultTraceRequestLimit
	}
	if requestLimit > DefaultTraceRequestLimit {
		requestLimit = DefaultTraceRequestLimit
	}
	if spanLimit <= 0 {
		spanLimit = DefaultTraceSpanLimit
	}
	if spanLimit > DefaultTraceSpanLimit {
		spanLimit = DefaultTraceSpanLimit
	}
	return requestLimit, spanLimit
}

func spanDurationMS(startedNanos, endedNanos string) int64 {
	start, okStart := new(big.Int).SetString(strings.TrimSpace(startedNanos), 10)
	end, okEnd := new(big.Int).SetString(strings.TrimSpace(endedNanos), 10)
	if !okStart || !okEnd {
		return 0
	}
	diff := new(big.Int).Sub(end, start)
	if diff.Sign() <= 0 {
		return 0
	}
	ms := new(big.Int).Quo(diff, big.NewInt(1_000_000))
	if !ms.IsInt64() {
		return 0
	}
	return ms.Int64()
}

func nanosStringToTime(nanos string) (time.Time, bool) {
	v, ok := new(big.Int).SetString(strings.TrimSpace(nanos), 10)
	if !ok || v.Sign() < 0 {
		return time.Time{}, false
	}
	sec, rem := new(big.Int).QuoRem(v, big.NewInt(1_000_000_000), new(big.Int))
	if !sec.IsInt64() || !rem.IsInt64() {
		return time.Time{}, false
	}
	return time.Unix(sec.Int64(), rem.Int64()).UTC(), true
}

func buildTraceSpanFilter(q *filterQuery, traceID []byte, projects ProjectScope, projectID *string) {
	q.pushBind(" WHERE s.trace_id = ", traceID)
	if !projects.all {
		q.push(" AND s.project_id = ANY(" + q.bind(projects.ids) + "::uuid[])")
	}
	if projectID != nil {
		q.push(" AND s.project_id = " + q.bind(*projectID) + "::uuid")
	}
}

func computeWallDurationMS(reqMinStart, reqMaxEnd *time.Time, spanMinNanos, spanMaxNanos *string) *int64 {
	var minT, maxT time.Time
	hasMin, hasMax := false, false
	considerMin := func(t time.Time) {
		if !hasMin || t.Before(minT) {
			minT = t
			hasMin = true
		}
	}
	considerMax := func(t time.Time) {
		if !hasMax || t.After(maxT) {
			maxT = t
			hasMax = true
		}
	}
	if reqMinStart != nil {
		considerMin(reqMinStart.UTC())
	}
	if reqMaxEnd != nil {
		considerMax(reqMaxEnd.UTC())
	}
	if spanMinNanos != nil {
		if t, ok := nanosStringToTime(*spanMinNanos); ok {
			considerMin(t)
		}
	}
	if spanMaxNanos != nil {
		if t, ok := nanosStringToTime(*spanMaxNanos); ok {
			considerMax(t)
		}
	}
	if !hasMin || !hasMax {
		return nil
	}
	ms := max(maxT.Sub(minT).Milliseconds(), int64(0))
	return &ms
}

func attemptUsageFactsJoin(includeCacheWrite bool) string {
	cacheWrite := ""
	if includeCacheWrite {
		cacheWrite = "\n\t\t\t\tSUM(f.cache_write_input_tokens)::bigint AS cache_write_input_tokens,"
	}
	return `
		FROM olp.requests r
		LEFT JOIN LATERAL (
			SELECT SUM(f.input_tokens)::bigint AS input_tokens,
				SUM(f.output_tokens)::bigint AS output_tokens,
				SUM(f.cached_input_tokens)::bigint AS cached_input_tokens,` + cacheWrite + `
				SUM(f.estimated_cost) AS estimated_cost,
				SUM(f.charge) AS charge,
				btrim(MAX(f.currency)) AS currency,
				BOOL_OR(f.unpriced) AS unpriced
			FROM olp.attempt_usage_facts f
			WHERE f.request_id = r.id AND f.request_started_at = r.started_at
			HAVING count(*) > 0
		) u ON true
		WHERE true`
}

type batchSender interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

type traceRequestTotals struct {
	count             int64
	errors            int64
	minStart          *time.Time
	maxEnd            *time.Time
	inputTokens       int64
	outputTokens      int64
	cachedInputTokens int64
	estimatedCost     *string
	charge            *string
	currency          *string
	unpriced          bool
}

type traceSpanTotals struct {
	count        int64
	errors       int64
	minNanos     *string
	maxNanos     *string
	inputTokens  int64
	outputTokens int64
}

const traceURLTemplateQuery = `SELECT replace(NULLIF(value, ''), '{trace_id}', $1) FROM olp.settings WHERE key = 'trace_url_template'`

func buildTraceRequestTotalsQuery(reqFilters RequestFilters) filterQuery {
	var q filterQuery
	q.push(`SELECT COUNT(*)::bigint,
		COALESCE(SUM(CASE WHEN r.status_code >= 400 OR r.error_class IS NOT NULL THEN 1 ELSE 0 END), 0)::bigint,
		MIN(r.started_at),
		MAX(COALESCE(r.completed_at, r.started_at + (COALESCE(r.total_latency_ms, 0) * interval '1 millisecond'))),
		COALESCE(SUM(u.input_tokens), 0)::bigint,
		COALESCE(SUM(u.output_tokens), 0)::bigint,
		COALESCE(SUM(u.cached_input_tokens), 0)::bigint,
		SUM(u.estimated_cost)::text,
		SUM(u.charge)::text,
		btrim(MAX(u.currency)),
		COALESCE(BOOL_OR(u.unpriced), false)` + attemptUsageFactsJoin(false))
	reqFilters.push(&q)
	return q
}

func buildTraceSpanTotalsQuery(traceID []byte, projects ProjectScope, projectID *string, includeTokens bool) filterQuery {
	var q filterQuery
	if includeTokens {
		q.push(`SELECT COUNT(*)::bigint,
			COALESCE(SUM(CASE WHEN s.status = 2 THEN 1 ELSE 0 END), 0)::bigint,
			MIN(s.started_nanos)::text,
			MAX(s.ended_nanos)::text,
			COALESCE(SUM(CASE WHEN (s.attributes->>'gen_ai.usage.input_tokens') ~ '^[0-9]+$' THEN (s.attributes->>'gen_ai.usage.input_tokens')::bigint ELSE 0 END), 0)::bigint,
			COALESCE(SUM(CASE WHEN (s.attributes->>'gen_ai.usage.output_tokens') ~ '^[0-9]+$' THEN (s.attributes->>'gen_ai.usage.output_tokens')::bigint ELSE 0 END), 0)::bigint
			FROM olp.trace_spans s`)
	} else {
		q.push(`SELECT COUNT(*)::bigint,
			COALESCE(SUM(CASE WHEN s.status = 2 THEN 1 ELSE 0 END), 0)::bigint,
			MIN(s.started_nanos)::text,
			MAX(s.ended_nanos)::text
			FROM olp.trace_spans s`)
	}
	buildTraceSpanFilter(&q, traceID, projects, projectID)
	return q
}

func scanTraceRequestTotals(row pgx.Row) (traceRequestTotals, error) {
	var t traceRequestTotals
	if err := row.Scan(
		&t.count,
		&t.errors,
		&t.minStart,
		&t.maxEnd,
		&t.inputTokens,
		&t.outputTokens,
		&t.cachedInputTokens,
		&t.estimatedCost,
		&t.charge,
		&t.currency,
		&t.unpriced,
	); err != nil {
		return traceRequestTotals{}, fmt.Errorf("read trace request totals: %w", err)
	}
	return t, nil
}

func scanTraceSpanTotals(row pgx.Row, includeTokens bool) (traceSpanTotals, error) {
	var t traceSpanTotals
	var err error
	if includeTokens {
		err = row.Scan(
			&t.count,
			&t.errors,
			&t.minNanos,
			&t.maxNanos,
			&t.inputTokens,
			&t.outputTokens,
		)
	} else {
		err = row.Scan(
			&t.count,
			&t.errors,
			&t.minNanos,
			&t.maxNanos,
		)
	}
	if err != nil {
		return traceSpanTotals{}, fmt.Errorf("read trace span totals: %w", err)
	}
	return t, nil
}

func scanTraceRequests(rows pgx.Rows, limit int) ([]RequestListItem, bool, error) {
	defer rows.Close()
	requests := []RequestListItem{}
	for rows.Next() {
		var item RequestListItem
		if err := rows.Scan(item.scanTargets()...); err != nil {
			return nil, false, fmt.Errorf("read trace requests: %w", err)
		}
		item.normalize()
		requests = append(requests, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("read trace requests: %w", err)
	}
	truncated := len(requests) > limit
	if truncated {
		requests = requests[:limit]
	}
	return requests, truncated, nil
}

func scanTraceSpans(rows pgx.Rows, limit int) ([]TraceSpanItem, bool, error) {
	defer rows.Close()
	spans := []TraceSpanItem{}
	for rows.Next() {
		var (
			span     TraceSpanItem
			attrsRaw []byte
		)
		if err := rows.Scan(
			&span.ID, &span.ProjectID, &span.APIKeyID,
			&span.TraceID, &span.SpanID, &span.ParentSpanID,
			&span.RunID, &span.AttemptID,
			&span.StartedNanos, &span.EndedNanos,
			&span.Category, &span.Status, &attrsRaw, &span.ReceivedAt,
		); err != nil {
			return nil, false, fmt.Errorf("read trace spans: %w", err)
		}
		span.ReceivedAt = span.ReceivedAt.UTC()
		span.DurationMS = spanDurationMS(span.StartedNanos, span.EndedNanos)
		if err := span.decodeAttributes(attrsRaw); err != nil {
			return nil, false, fmt.Errorf("read trace spans: invalid attributes: %w", err)
		}
		spans = append(spans, span)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("read trace spans: %w", err)
	}
	truncated := len(spans) > limit
	if truncated {
		spans = spans[:limit]
	}
	return spans, truncated, nil
}

func formatDecimalPreserveScale(d decimal.Decimal) string {
	if exp := d.Exponent(); exp < 0 {
		return d.StringFixed(-exp)
	}
	return d.String()
}

func summarizeTraceRequests(requests []RequestListItem) (traceRequestTotals, error) {
	var (
		t            traceRequestTotals
		costSum      decimal.Decimal
		hasCost      bool
		chargeSum    decimal.Decimal
		hasCharge    bool
		minStartTime time.Time
		maxEndTime   time.Time
		hasTimes     bool
	)
	t.count = int64(len(requests))
	for _, item := range requests {
		if (item.StatusCode != nil && *item.StatusCode >= 400) || item.ErrorClass != nil {
			t.errors++
		}
		start := item.StartedAt.UTC()
		var end time.Time
		if item.CompletedAt != nil {
			end = item.CompletedAt.UTC()
		} else {
			var latencyMS int64
			if item.TotalLatencyMS != nil {
				latencyMS = *item.TotalLatencyMS
			}
			end = start.Add(time.Duration(latencyMS) * time.Millisecond)
		}
		if !hasTimes {
			minStartTime = start
			maxEndTime = end
			hasTimes = true
		} else {
			if start.Before(minStartTime) {
				minStartTime = start
			}
			if end.After(maxEndTime) {
				maxEndTime = end
			}
		}
		if item.InputTokens != nil {
			t.inputTokens += *item.InputTokens
		}
		if item.OutputTokens != nil {
			t.outputTokens += *item.OutputTokens
		}
		if item.CachedInputTokens != nil {
			t.cachedInputTokens += *item.CachedInputTokens
		}
		if item.EstimatedCost != nil {
			d, err := decimal.NewFromString(*item.EstimatedCost)
			if err != nil {
				return traceRequestTotals{}, fmt.Errorf("parse request estimated_cost %q: %w", *item.EstimatedCost, err)
			}
			if !hasCost {
				costSum = d
				hasCost = true
			} else {
				costSum = costSum.Add(d)
			}
		}
		if item.Charge != nil {
			d, err := decimal.NewFromString(*item.Charge)
			if err != nil {
				return traceRequestTotals{}, fmt.Errorf("parse request charge %q: %w", *item.Charge, err)
			}
			if !hasCharge {
				chargeSum = d
				hasCharge = true
			} else {
				chargeSum = chargeSum.Add(d)
			}
		}
		if item.Currency != nil {
			c := strings.Trim(*item.Currency, " ")
			if t.currency == nil || c > *t.currency {
				cc := c
				t.currency = &cc
			}
		}
		if item.Unpriced != nil && *item.Unpriced {
			t.unpriced = true
		}
	}
	if hasTimes {
		t.minStart = &minStartTime
		t.maxEnd = &maxEndTime
	}
	if hasCost {
		s := formatDecimalPreserveScale(costSum)
		t.estimatedCost = &s
	}
	if hasCharge {
		s := formatDecimalPreserveScale(chargeSum)
		t.charge = &s
	}
	return t, nil
}

func isDigitsOnly(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func extractSpanTokenTotal(attrs map[string]any, key string) int64 {
	raw, ok := attrs[key]
	if !ok || raw == nil {
		return 0
	}
	var s string
	switch v := raw.(type) {
	case json.Number:
		s = v.String()
	case string:
		s = v
	case int64:
		if v < 0 {
			return 0
		}
		return v
	case int:
		if v < 0 {
			return 0
		}
		return int64(v)
	default:
		return 0
	}
	if !isDigitsOnly(s) {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func summarizeTraceSpans(spans []TraceSpanItem, includeTokens bool) traceSpanTotals {
	var (
		t           traceSpanTotals
		minNanosVal *big.Int
		maxNanosVal *big.Int
	)
	t.count = int64(len(spans))
	for _, span := range spans {
		if span.Status == 2 {
			t.errors++
		}
		if v, ok := new(big.Int).SetString(strings.TrimSpace(span.StartedNanos), 10); ok {
			if minNanosVal == nil || v.Cmp(minNanosVal) < 0 {
				minNanosVal = v
				s := span.StartedNanos
				t.minNanos = &s
			}
		}
		if v, ok := new(big.Int).SetString(strings.TrimSpace(span.EndedNanos), 10); ok {
			if maxNanosVal == nil || v.Cmp(maxNanosVal) > 0 {
				maxNanosVal = v
				s := span.EndedNanos
				t.maxNanos = &s
			}
		}
		if includeTokens {
			t.inputTokens += extractSpanTokenTotal(span.Attributes, "gen_ai.usage.input_tokens")
			t.outputTokens += extractSpanTokenTotal(span.Attributes, "gen_ai.usage.output_tokens")
		}
	}
	return t
}

// ReadTrace returns correlated gateway requests, ingested OTLP spans, and
// server-computed totals for one OpenTelemetry trace within the caller's
// authorized project scope. Returns pgx.ErrNoRows when no authorized requests
// or spans exist for the trace.
func ReadTrace(ctx context.Context, q database.Queryer, traceID []byte, opts TraceQueryOptions) (TraceResponse, error) {
	if len(traceID) != 16 {
		return TraceResponse{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "Use a 32-character hexadecimal trace_id.")
	}
	reqLimit, spanLimit := normalizeTraceLimits(opts.RequestLimit, opts.SpanLimit)
	traceHex := hex.EncodeToString(traceID)

	reqFilters := RequestFilters{
		TraceID:   traceID,
		Projects:  opts.Projects,
		ProjectID: opts.ProjectID,
	}

	// 1. Build bounded correlated gateway requests and OTLP spans queries.
	var reqListQuery filterQuery
	reqListQuery.push(requestListColumns + " WHERE true")
	reqFilters.push(&reqListQuery)
	reqListQuery.push(" ORDER BY r.started_at ASC, r.id ASC LIMIT " + reqListQuery.bind(int64(reqLimit)+1))

	var spanListQuery filterQuery
	spanListQuery.push(`SELECT s.id::text, s.project_id::text, s.api_key_id::text,
		encode(s.trace_id, 'hex'), encode(s.span_id, 'hex'), encode(s.parent_span_id, 'hex'),
		s.run_id::text, s.attempt_id::text,
		s.started_nanos::text, s.ended_nanos::text,
		s.category, s.status, s.attributes, s.received_at
		FROM olp.trace_spans s`)
	buildTraceSpanFilter(&spanListQuery, traceID, opts.Projects, opts.ProjectID)
	spanListQuery.push(" ORDER BY s.started_nanos ASC, s.id ASC LIMIT " + spanListQuery.bind(int64(spanLimit)+1))

	var (
		requests          []RequestListItem
		requestsTruncated bool
		spans             []TraceSpanItem
		spansTruncated    bool
		traceURL          *string
	)

	sender, canBatch := q.(batchSender)
	if canBatch {
		var batch pgx.Batch
		batch.Queue(reqListQuery.sql(), reqListQuery.args...)
		batch.Queue(spanListQuery.sql(), spanListQuery.args...)
		batch.Queue(traceURLTemplateQuery, traceHex)

		br := sender.SendBatch(ctx, &batch)
		defer func() { _ = br.Close() }()

		reqRows, err := br.Query()
		if err != nil {
			return TraceResponse{}, fmt.Errorf("read trace requests: %w", err)
		}
		requests, requestsTruncated, err = scanTraceRequests(reqRows, reqLimit)
		if err != nil {
			return TraceResponse{}, err
		}

		spanRows, err := br.Query()
		if err != nil {
			return TraceResponse{}, fmt.Errorf("read trace spans: %w", err)
		}
		spans, spansTruncated, err = scanTraceSpans(spanRows, spanLimit)
		if err != nil {
			return TraceResponse{}, err
		}

		if err = br.QueryRow().Scan(&traceURL); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return TraceResponse{}, fmt.Errorf("read trace url template: %w", err)
		}
		if err = br.Close(); err != nil {
			return TraceResponse{}, fmt.Errorf("read trace batch: %w", err)
		}
	} else {
		reqRows, err := q.Query(ctx, reqListQuery.sql(), reqListQuery.args...)
		if err != nil {
			return TraceResponse{}, fmt.Errorf("read trace requests: %w", err)
		}
		requests, requestsTruncated, err = scanTraceRequests(reqRows, reqLimit)
		if err != nil {
			return TraceResponse{}, err
		}

		spanRows, err := q.Query(ctx, spanListQuery.sql(), spanListQuery.args...)
		if err != nil {
			return TraceResponse{}, fmt.Errorf("read trace spans: %w", err)
		}
		spans, spansTruncated, err = scanTraceSpans(spanRows, spanLimit)
		if err != nil {
			return TraceResponse{}, err
		}

		if len(requests) == 0 && len(spans) == 0 {
			return TraceResponse{}, pgx.ErrNoRows
		}

		if err = q.QueryRow(ctx, traceURLTemplateQuery, traceHex).Scan(&traceURL); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return TraceResponse{}, fmt.Errorf("read trace url template: %w", err)
		}
	}

	if len(requests) == 0 && len(spans) == 0 {
		return TraceResponse{}, pgx.ErrNoRows
	}

	// 2. Derive totals in memory for non-truncated sides; run fallback aggregate
	// queries only for truncated sides.
	includeSpanTokens := len(requests) == 0
	var (
		reqTotals  traceRequestTotals
		spanTotals traceSpanTotals
		err        error
	)

	if requestsTruncated && spansTruncated {
		reqTotalsQuery := buildTraceRequestTotalsQuery(reqFilters)
		spanTotalsQuery := buildTraceSpanTotalsQuery(traceID, opts.Projects, opts.ProjectID, includeSpanTokens)
		if canBatch {
			var batch pgx.Batch
			batch.Queue(reqTotalsQuery.sql(), reqTotalsQuery.args...)
			batch.Queue(spanTotalsQuery.sql(), spanTotalsQuery.args...)

			br := sender.SendBatch(ctx, &batch)
			defer func() { _ = br.Close() }()

			reqTotals, err = scanTraceRequestTotals(br.QueryRow())
			if err != nil {
				return TraceResponse{}, err
			}
			spanTotals, err = scanTraceSpanTotals(br.QueryRow(), includeSpanTokens)
			if err != nil {
				return TraceResponse{}, err
			}
			if err = br.Close(); err != nil {
				return TraceResponse{}, fmt.Errorf("read trace totals batch: %w", err)
			}
		} else {
			reqTotals, err = scanTraceRequestTotals(q.QueryRow(ctx, reqTotalsQuery.sql(), reqTotalsQuery.args...))
			if err != nil {
				return TraceResponse{}, err
			}
			spanTotals, err = scanTraceSpanTotals(q.QueryRow(ctx, spanTotalsQuery.sql(), spanTotalsQuery.args...), includeSpanTokens)
			if err != nil {
				return TraceResponse{}, err
			}
		}
	} else {
		if requestsTruncated {
			reqTotalsQuery := buildTraceRequestTotalsQuery(reqFilters)
			reqTotals, err = scanTraceRequestTotals(q.QueryRow(ctx, reqTotalsQuery.sql(), reqTotalsQuery.args...))
			if err != nil {
				return TraceResponse{}, err
			}
		} else {
			reqTotals, err = summarizeTraceRequests(requests)
			if err != nil {
				return TraceResponse{}, fmt.Errorf("summarize trace requests: %w", err)
			}
		}

		if spansTruncated {
			spanTotalsQuery := buildTraceSpanTotalsQuery(traceID, opts.Projects, opts.ProjectID, includeSpanTokens)
			spanTotals, err = scanTraceSpanTotals(q.QueryRow(ctx, spanTotalsQuery.sql(), spanTotalsQuery.args...), includeSpanTokens)
			if err != nil {
				return TraceResponse{}, err
			}
		} else {
			spanTotals = summarizeTraceSpans(spans, includeSpanTokens)
		}
	}

	totals := TraceTotals{
		RequestCount:      reqTotals.count,
		SpanCount:         spanTotals.count,
		ErrorCount:        reqTotals.errors + spanTotals.errors,
		TotalDurationMS:   computeWallDurationMS(reqTotals.minStart, reqTotals.maxEnd, spanTotals.minNanos, spanTotals.maxNanos),
		InputTokens:       reqTotals.inputTokens,
		OutputTokens:      reqTotals.outputTokens,
		CachedInputTokens: reqTotals.cachedInputTokens,
		EstimatedCost:     reqTotals.estimatedCost,
		Charge:            reqTotals.charge,
		Currency:          reqTotals.currency,
		Unpriced:          reqTotals.unpriced,
	}
	// When no gateway request token totals exist (OTLP-only trace), fall back to span token attributes.
	if totals.RequestCount == 0 {
		totals.InputTokens = spanTotals.inputTokens
		totals.OutputTokens = spanTotals.outputTokens
	}

	return TraceResponse{
		TraceID:           traceHex,
		TraceURL:          traceURL,
		Requests:          requests,
		Spans:             spans,
		Totals:            totals,
		RequestsTruncated: requestsTruncated,
		SpansTruncated:    spansTruncated,
		RequestLimit:      reqLimit,
		SpanLimit:         spanLimit,
	}, nil
}

func (span *TraceSpanItem) decodeAttributes(raw []byte) error {
	span.Attributes = map[string]any{}
	if len(raw) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&span.Attributes); err != nil {
		return err
	}
	span.InputTokens = extractInt64Attr(span.Attributes, "gen_ai.usage.input_tokens")
	span.OutputTokens = extractInt64Attr(span.Attributes, "gen_ai.usage.output_tokens")
	span.HTTPStatus = extractInt64Attr(span.Attributes, "http.response.status_code")
	return nil
}

func extractInt64Attr(attrs map[string]any, key string) *int64 {
	value, ok := attrs[key].(json.Number)
	if !ok {
		return nil
	}
	n, err := value.Int64()
	if err != nil {
		return nil
	}
	return &n
}

// ReadSessionSummary aggregates latency, token counts, estimated cost, charge,
// and error count across all requests matching sessionID and the active filters.
func ReadSessionSummary(ctx context.Context, q database.Queryer, sessionID string, filters RequestFilters) (SessionSummary, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || !attribution.ValidValue(sessionID) {
		return SessionSummary{}, problem.Fail(http.StatusBadRequest, "invalid_filter", "The session_id filter is invalid.")
	}
	// The path always scopes the summary, even when any attribution predicate matches.
	filters.SessionID = &sessionID
	if err := filters.Validate(); err != nil {
		return SessionSummary{}, err
	}

	var query filterQuery
	query.push(`SELECT COUNT(*)::bigint,
		COALESCE(SUM(CASE WHEN r.status_code >= 400 OR r.error_class IS NOT NULL THEN 1 ELSE 0 END), 0)::bigint,
		COALESCE(SUM(r.total_latency_ms), 0)::bigint,
		ROUND(AVG(r.total_latency_ms))::bigint,
		MAX(r.total_latency_ms)::bigint,
		MIN(r.started_at),
		MAX(COALESCE(r.completed_at, r.started_at + (COALESCE(r.total_latency_ms, 0) * interval '1 millisecond'))),
		COALESCE(SUM(u.input_tokens), 0)::bigint,
		COALESCE(SUM(u.output_tokens), 0)::bigint,
		COALESCE(SUM(u.cached_input_tokens), 0)::bigint,
		COALESCE(SUM(u.cache_write_input_tokens), 0)::bigint,
		SUM(u.estimated_cost)::text,
		SUM(u.charge)::text,
		btrim(MAX(u.currency)),
		COALESCE(SUM(CASE WHEN u.unpriced THEN 1 ELSE 0 END), 0)::bigint` + attemptUsageFactsJoin(true))
	filters.push(&query)

	summary := SessionSummary{SessionID: sessionID}
	if err := q.QueryRow(ctx, query.sql(), query.args...).Scan(
		&summary.RequestCount,
		&summary.ErrorCount,
		&summary.TotalLatencyMS,
		&summary.AvgLatencyMS,
		&summary.MaxLatencyMS,
		&summary.FirstStartedAt,
		&summary.LastCompletedAt,
		&summary.InputTokens,
		&summary.OutputTokens,
		&summary.CachedInputTokens,
		&summary.CacheWriteInputTokens,
		&summary.EstimatedCost,
		&summary.Charge,
		&summary.Currency,
		&summary.UnpricedCount,
	); err != nil {
		return SessionSummary{}, fmt.Errorf("read session summary: %w", err)
	}
	if summary.FirstStartedAt != nil {
		t := summary.FirstStartedAt.UTC()
		summary.FirstStartedAt = &t
	}
	if summary.LastCompletedAt != nil {
		t := summary.LastCompletedAt.UTC()
		summary.LastCompletedAt = &t
	}
	if summary.FirstStartedAt != nil && summary.LastCompletedAt != nil {
		ms := max(summary.LastCompletedAt.Sub(*summary.FirstStartedAt).Milliseconds(), int64(0))
		summary.WallDurationMS = &ms
	}
	return summary, nil
}

func boundedCollectionFilters(f RequestFilters, now time.Time) RequestFilters {
	if f.StartedAfter != nil {
		return f
	}
	anchor := now.UTC()
	if f.StartedBefore != nil {
		anchor = f.StartedBefore.UTC()
	}
	after := anchor.Add(-DefaultCollectionWindow)
	f.StartedAfter = &after
	return f
}

func normalizeCollectionLimit(limit int) int {
	if limit < 1 {
		return 1
	}
	if limit > 200 {
		return 200
	}
	return limit
}

func hasRequestOnlyFilters(f RequestFilters) bool {
	if f.Route != nil || f.ProviderID != nil || f.Model != nil || f.Operation != nil ||
		f.StatusCode != nil || f.CacheResult != nil || f.RequestID != nil || f.ErrorClass != nil ||
		f.AttributionKey != nil || f.AttributionValue != nil || len(f.Attributions) > 0 ||
		f.SessionID != nil || f.HasFeedback != nil || f.FeedbackMin != nil || f.FeedbackMax != nil ||
		f.Search != nil || f.HasPayload != nil || f.GuardrailID != nil || f.GuardrailOutcome != nil {
		return true
	}
	return f.StatusClass != nil && *f.StatusClass != "errors"
}

func computeFirstStartedAt(reqMinStart *time.Time, spanMinNanos *string, fallback time.Time) time.Time {
	var minT time.Time
	hasMin := false
	consider := func(t time.Time) {
		if !hasMin || t.Before(minT) {
			minT = t
			hasMin = true
		}
	}
	if reqMinStart != nil {
		consider(reqMinStart.UTC())
	}
	if spanMinNanos != nil {
		if t, ok := nanosStringToTime(*spanMinNanos); ok {
			consider(t)
		}
	}
	if !hasMin {
		return fallback.UTC()
	}
	return minT
}

func buildListTracesQuery(f RequestFilters, cursor *usage.Cursor, limit int, now time.Time) filterQuery {
	bounded := boundedCollectionFilters(f, now)
	reqOnly := hasRequestOnlyFilters(bounded)
	errorsOnly := !reqOnly && bounded.StatusClass != nil && *bounded.StatusClass == "errors"

	reqFilters := bounded
	if errorsOnly {
		// Aggregate all requests per trace so totals match ReadTrace, then filter combined error_count > 0.
		reqFilters.StatusClass = nil
	}

	var q filterQuery
	q.push(`WITH req_agg AS (
		SELECT r.trace_id,
			COUNT(*)::bigint AS request_count,
			COALESCE(SUM(CASE WHEN r.status_code >= 400 OR r.error_class IS NOT NULL THEN 1 ELSE 0 END), 0)::bigint AS req_errors,
			MIN(r.started_at) AS req_min_start,
			MAX(COALESCE(r.completed_at, r.started_at + (COALESCE(r.total_latency_ms, 0) * interval '1 millisecond'))) AS req_max_end,
			(ARRAY_AGG(r.route_slug ORDER BY r.started_at ASC, r.id ASC))[1] AS primary_route,
			(ARRAY_AGG(r.operation ORDER BY r.started_at ASC, r.id ASC))[1] AS primary_operation,
			COALESCE(SUM(u.input_tokens), 0)::bigint AS req_input_tokens,
			COALESCE(SUM(u.output_tokens), 0)::bigint AS req_output_tokens,
			COALESCE(SUM(u.cached_input_tokens), 0)::bigint AS cached_input_tokens,
			SUM(u.estimated_cost)::text AS estimated_cost,
			SUM(u.charge)::text AS charge,
			btrim(MAX(u.currency)) AS currency,
			COALESCE(BOOL_OR(u.unpriced), false) AS unpriced` + attemptUsageFactsJoin(false) + `
		AND r.trace_id IS NOT NULL`)
	reqFilters.push(&q)
	q.push(`
		GROUP BY r.trace_id
	),
	span_agg AS (
		SELECT s.trace_id,
			COUNT(*)::bigint AS span_count,
			COALESCE(SUM(CASE WHEN s.status = 2 THEN 1 ELSE 0 END), 0)::bigint AS span_errors,
			MIN(s.started_nanos)::text AS span_min_nanos,
			MAX(s.ended_nanos)::text AS span_max_nanos,
			MAX(s.received_at) AS span_latest_received,
			(ARRAY_AGG(s.category ORDER BY s.started_nanos ASC, s.id ASC))[1] AS primary_span_category,
			COALESCE(SUM(CASE WHEN (s.attributes->>'gen_ai.usage.input_tokens') ~ '^[0-9]+$' THEN (s.attributes->>'gen_ai.usage.input_tokens')::bigint ELSE 0 END), 0)::bigint AS span_input_tokens,
			COALESCE(SUM(CASE WHEN (s.attributes->>'gen_ai.usage.output_tokens') ~ '^[0-9]+$' THEN (s.attributes->>'gen_ai.usage.output_tokens')::bigint ELSE 0 END), 0)::bigint AS span_output_tokens
		FROM `)
	scopedSpans := func() {
		q.push("olp.trace_spans s WHERE true")
		if !bounded.Projects.all {
			q.push(" AND s.project_id = ANY(" + q.bind(bounded.Projects.ids) + "::uuid[])")
		}
		if bounded.ProjectID != nil {
			q.push(" AND s.project_id = " + q.bind(*bounded.ProjectID) + "::uuid")
		}
		if bounded.APIKey != nil {
			q.push(" AND s.api_key_id = " + q.bind(*bounded.APIKey) + "::uuid")
		}
		if len(bounded.TraceID) > 0 {
			q.pushBind(" AND s.trace_id = ", bounded.TraceID)
		}
	}
	if reqOnly {
		scopedSpans()
		q.push(" AND s.trace_id IN (SELECT trace_id FROM req_agg)")
	} else {
		// Separate branches keep both lookups indexed: ORing the received_at
		// window with the request trace IDs would scan every retained span.
		window := "s.received_at >= " + q.bind(*bounded.StartedAfter)
		if bounded.StartedBefore != nil {
			window += " AND s.received_at < " + q.bind(*bounded.StartedBefore)
		}
		q.push("(SELECT s.* FROM ")
		scopedSpans()
		q.push(" AND " + window + " UNION ALL SELECT s.* FROM ")
		scopedSpans()
		q.push(" AND s.trace_id IN (SELECT trace_id FROM req_agg) AND NOT (" + window + ")) s")
	}
	q.push(`
		GROUP BY s.trace_id
	),
	combined AS (
		SELECT encode(COALESCE(r.trace_id, s.trace_id), 'hex') AS trace_id_hex,
			GREATEST(r.req_max_end, s.span_latest_received) AS latest_activity_at,
			r.req_min_start,
			r.req_max_end,
			s.span_min_nanos,
			s.span_max_nanos,
			r.primary_route,
			COALESCE(r.primary_operation, s.primary_span_category) AS primary_operation,
			COALESCE(r.request_count, 0)::bigint AS request_count,
			COALESCE(s.span_count, 0)::bigint AS span_count,
			(COALESCE(r.req_errors, 0) + COALESCE(s.span_errors, 0))::bigint AS error_count,
			CASE WHEN COALESCE(r.request_count, 0) = 0 THEN COALESCE(s.span_input_tokens, 0) ELSE COALESCE(r.req_input_tokens, 0) END::bigint AS input_tokens,
			CASE WHEN COALESCE(r.request_count, 0) = 0 THEN COALESCE(s.span_output_tokens, 0) ELSE COALESCE(r.req_output_tokens, 0) END::bigint AS output_tokens,
			COALESCE(r.cached_input_tokens, 0)::bigint AS cached_input_tokens,
			r.estimated_cost,
			r.charge,
			r.currency,
			COALESCE(r.unpriced, false) AS unpriced
		FROM req_agg r `)
	if reqOnly {
		q.push("LEFT JOIN span_agg s ON s.trace_id = r.trace_id")
	} else {
		q.push("FULL OUTER JOIN span_agg s ON s.trace_id = r.trace_id")
	}
	q.push(`
	)
	SELECT trace_id_hex, latest_activity_at, req_min_start, req_max_end, span_min_nanos, span_max_nanos,
		primary_route, primary_operation, request_count, span_count, error_count,
		input_tokens, output_tokens, cached_input_tokens, estimated_cost, charge, currency, unpriced
	FROM combined
	WHERE true`)
	if errorsOnly {
		q.push(" AND error_count > 0")
	}
	if cursor != nil {
		q.push(" AND (latest_activity_at, trace_id_hex) < (" + q.bind(cursor.At) + ", " + q.bind(cursor.ID) + ")")
	}
	q.push(" ORDER BY latest_activity_at DESC, trace_id_hex DESC LIMIT " + q.bind(int64(limit)+1))
	return q
}

// ListTraces returns cursor-paginated grouped trace summaries combining correlated
// gateway requests and ingested OTLP spans within the caller's authorized project scope.
// When StartedAfter is omitted, the query is bounded to DefaultCollectionWindow.
func ListTraces(ctx context.Context, q database.Queryer, f RequestFilters, cursor *usage.Cursor, limit int, now time.Time) ([]TraceListItem, *string, error) {
	if err := f.Validate(); err != nil {
		return nil, nil, err
	}
	limit = normalizeCollectionLimit(limit)
	query := buildListTracesQuery(f, cursor, limit, now)

	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list traces: %w", err)
	}
	defer rows.Close()

	items := []TraceListItem{}
	for rows.Next() {
		var (
			item         TraceListItem
			reqMinStart  *time.Time
			reqMaxEnd    *time.Time
			spanMinNanos *string
			spanMaxNanos *string
		)
		if err = rows.Scan(
			&item.TraceID,
			&item.LatestActivityAt,
			&reqMinStart,
			&reqMaxEnd,
			&spanMinNanos,
			&spanMaxNanos,
			&item.PrimaryRoute,
			&item.PrimaryOperation,
			&item.RequestCount,
			&item.SpanCount,
			&item.ErrorCount,
			&item.InputTokens,
			&item.OutputTokens,
			&item.CachedInputTokens,
			&item.EstimatedCost,
			&item.Charge,
			&item.Currency,
			&item.Unpriced,
		); err != nil {
			return nil, nil, fmt.Errorf("list traces: %w", err)
		}
		item.LatestActivityAt = item.LatestActivityAt.UTC()
		item.FirstStartedAt = computeFirstStartedAt(reqMinStart, spanMinNanos, item.LatestActivityAt)
		item.TotalDurationMS = computeWallDurationMS(reqMinStart, reqMaxEnd, spanMinNanos, spanMaxNanos)
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list traces: %w", err)
	}

	var next *string
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		token := usage.EncodeStringCursor(last.LatestActivityAt, last.TraceID)
		next = &token
	}
	return items, next, nil
}

func buildListSessionsQuery(f RequestFilters, cursor *usage.Cursor, limit int, now time.Time) filterQuery {
	bounded := boundedCollectionFilters(f, now)

	var q filterQuery
	q.push(`WITH session_agg AS (
		SELECT r.attribution->>'session' AS session_id,
			COUNT(*)::bigint AS request_count,
			COALESCE(SUM(CASE WHEN r.status_code >= 400 OR r.error_class IS NOT NULL THEN 1 ELSE 0 END), 0)::bigint AS error_count,
			COALESCE(SUM(r.total_latency_ms), 0)::bigint AS total_latency_ms,
			ROUND(AVG(r.total_latency_ms))::bigint AS avg_latency_ms,
			MAX(r.total_latency_ms)::bigint AS max_latency_ms,
			MIN(r.started_at) AS first_started_at,
			MAX(COALESCE(r.completed_at, r.started_at + (COALESCE(r.total_latency_ms, 0) * interval '1 millisecond'))) AS last_completed_at,
			COALESCE(SUM(u.input_tokens), 0)::bigint AS input_tokens,
			COALESCE(SUM(u.output_tokens), 0)::bigint AS output_tokens,
			COALESCE(SUM(u.cached_input_tokens), 0)::bigint AS cached_input_tokens,
			COALESCE(SUM(u.cache_write_input_tokens), 0)::bigint AS cache_write_input_tokens,
			SUM(u.estimated_cost)::text AS estimated_cost,
			SUM(u.charge)::text AS charge,
			btrim(MAX(u.currency)) AS currency,
			COALESCE(SUM(CASE WHEN u.unpriced THEN 1 ELSE 0 END), 0)::bigint AS unpriced_count` + attemptUsageFactsJoin(true) + `
		AND r.attribution ? 'session'
		AND NULLIF(r.attribution->>'session', '') IS NOT NULL`)
	bounded.push(&q)
	q.push(`
		GROUP BY r.attribution->>'session'
	)
	SELECT session_id, request_count, error_count, total_latency_ms, avg_latency_ms, max_latency_ms,
		first_started_at, last_completed_at, input_tokens, output_tokens,
		cached_input_tokens, cache_write_input_tokens, estimated_cost, charge, currency, unpriced_count
	FROM session_agg
	WHERE true`)
	if cursor != nil {
		q.push(" AND (last_completed_at, session_id) < (" + q.bind(cursor.At) + ", " + q.bind(cursor.ID) + ")")
	}
	q.push(" ORDER BY last_completed_at DESC, session_id DESC LIMIT " + q.bind(int64(limit)+1))
	return q
}

// ListSessions returns cursor-paginated grouped gateway session summaries matching
// ReadSessionSummary aggregates within the caller's authorized project scope.
// When StartedAfter is omitted, the query is bounded to DefaultCollectionWindow.
func ListSessions(ctx context.Context, q database.Queryer, f RequestFilters, cursor *usage.Cursor, limit int, now time.Time) ([]SessionSummary, *string, error) {
	if err := f.Validate(); err != nil {
		return nil, nil, err
	}
	limit = normalizeCollectionLimit(limit)
	query := buildListSessionsQuery(f, cursor, limit, now)

	rows, err := q.Query(ctx, query.sql(), query.args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	items := []SessionSummary{}
	for rows.Next() {
		var item SessionSummary
		if err = rows.Scan(
			&item.SessionID,
			&item.RequestCount,
			&item.ErrorCount,
			&item.TotalLatencyMS,
			&item.AvgLatencyMS,
			&item.MaxLatencyMS,
			&item.FirstStartedAt,
			&item.LastCompletedAt,
			&item.InputTokens,
			&item.OutputTokens,
			&item.CachedInputTokens,
			&item.CacheWriteInputTokens,
			&item.EstimatedCost,
			&item.Charge,
			&item.Currency,
			&item.UnpricedCount,
		); err != nil {
			return nil, nil, fmt.Errorf("list sessions: %w", err)
		}
		if item.FirstStartedAt != nil {
			t := item.FirstStartedAt.UTC()
			item.FirstStartedAt = &t
		}
		if item.LastCompletedAt != nil {
			t := item.LastCompletedAt.UTC()
			item.LastCompletedAt = &t
		}
		if item.FirstStartedAt != nil && item.LastCompletedAt != nil {
			ms := max(item.LastCompletedAt.Sub(*item.FirstStartedAt).Milliseconds(), int64(0))
			item.WallDurationMS = &ms
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list sessions: %w", err)
	}

	var next *string
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		if last.LastCompletedAt != nil {
			token := usage.EncodeStringCursor(*last.LastCompletedAt, last.SessionID)
			next = &token
		}
	}
	return items, next, nil
}
