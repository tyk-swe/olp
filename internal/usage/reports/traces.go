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
)

const (
	// DefaultTraceRequestLimit bounds gateway requests returned in one trace waterfall response.
	DefaultTraceRequestLimit = 200
	// DefaultTraceSpanLimit bounds OTLP spans returned in one trace waterfall response.
	DefaultTraceSpanLimit = 500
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
