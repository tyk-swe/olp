//go:build integration

package integration_test

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestTraceAndSessionRollups(t *testing.T) {
	pool, _ := harness.Database(t)
	ctx := t.Context()

	// Verify migration 0012 index exists on olp.trace_spans.
	var indexCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = 'olp' AND tablename = 'trace_spans' AND indexname = 'trace_spans_trace_id_started_nanos_idx'`,
	).Scan(&indexCount); err != nil {
		t.Fatalf("check trace_spans index: %v", err)
	}
	if indexCount != 1 {
		t.Fatalf("expected trace_spans_trace_id_started_nanos_idx to exist, got count=%d", indexCount)
	}

	// Verify migration 0020 partial btree session index exists on olp.requests.
	var sessionIndexCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = 'olp' AND tablename = 'requests' AND indexname = 'requests_session_started_at_id_idx'`,
	).Scan(&sessionIndexCount); err != nil {
		t.Fatalf("check requests session index: %v", err)
	}
	if sessionIndexCount != 1 {
		t.Fatalf("expected requests_session_started_at_id_idx to exist, got count=%d", sessionIndexCount)
	}

	fixA := newUsageFixture(t, pool)
	fixB := newUsageFixture(t, pool)

	traceHex := "0123456789abcdef0123456789abcdef"
	traceBytes, err := hex.DecodeString(traceHex)
	if err != nil {
		t.Fatalf("decode trace id: %v", err)
	}
	baseTime := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	sessionID := "sess-integration-" + uuid.NewString()[:8]

	insertReq := func(fix usageFixture, offsetMS, latencyMS int64, status int, inputTok, outputTok int64, cost string, withTrace bool) string {
		reqID := uuid.NewString()
		started := baseTime.Add(time.Duration(offsetMS) * time.Millisecond)
		completed := started.Add(time.Duration(latencyMS) * time.Millisecond)
		var traceArg []byte
		if withTrace {
			traceArg = traceBytes
		}
		_, err := pool.Exec(ctx, `INSERT INTO olp.requests (
			id, runtime_generation_id, api_key_id, route_slug, operation, surface,
			started_at, completed_at, status_code, total_latency_ms, attempt_count,
			end_user_digest, origin, attribution, trace_id
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'agent-route', 'generation', 'openai-chat',
			$4, $5, $6, $7, 1, '', 'caller', jsonb_build_object('session', $8::text), $9)`,
			reqID, fix.generationID, fix.keyID, started, completed, status, latencyMS, sessionID, traceArg)
		if err != nil {
			t.Fatalf("insert request: %v", err)
		}
		if _, err = pool.Exec(ctx, `INSERT INTO olp.usage_request_anchors (request_id, request_started_at) VALUES ($1::uuid, $2)`, reqID, started); err != nil {
			t.Fatalf("insert usage anchor: %v", err)
		}
		attemptID := uuid.NewString()
		_, err = pool.Exec(ctx, `INSERT INTO olp.attempt_usage_facts (
			event_id, attempt_id, request_id, request_started_at, attempt_ordinal, observed_at,
			provider_id, route_slug, upstream_model, api_key_id, operation, surface,
			attribution, end_user_digest, model_family, estimate_provenance,
			charge_status, usage_observed, usage_complete,
			input_tokens, output_tokens, estimated_cost, charge, currency, unpriced,
			request_counted, provider_request_counted, model_request_counted, target_request_counted,
			request_unpriced_counted, provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted,
			request_incomplete_counted, provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted
		) VALUES ($1::uuid, $1::uuid, $2::uuid, $3, 1, $3,
			$4::uuid, 'agent-route', 'gpt-4o', $5::uuid, 'generation', 'openai-chat',
			jsonb_build_object('session', $6::text), '', 'gpt-4o', '',
			'billable', true, true,
			$7, $8, $9::numeric, $9::numeric, 'USD', false,
			true, true, true, true,
			false, false, false, false,
			false, false, false, false)`,
			attemptID, reqID, started, fix.providerID, fix.keyID, sessionID, inputTok, outputTok, cost)
		if err != nil {
			t.Fatalf("insert usage fact: %v", err)
		}
		return reqID
	}

	// Project A: 3 requests in the trace + 2 additional requests in the same session (5 total in session).
	insertReq(fixA, 0, 200, 200, 100, 50, "0.0100", true)
	insertReq(fixA, 250, 500, 502, 200, 10, "0.0200", true)
	insertReq(fixA, 800, 300, 200, 150, 75, "0.0150", true)
	insertReq(fixA, 1200, 400, 200, 50, 25, "0.0050", false)
	insertReq(fixA, 1700, 600, 200, 100, 40, "0.0100", false)

	// Project B: 1 request in the same trace and session (must be filtered out for Project A callers).
	insertReq(fixB, 100, 900, 500, 999, 999, "9.9900", true)

	// Insert OTLP spans for Project A (3 spans) and Project B (1 span).
	insertSpan := func(fix usageFixture, spanHex, parentHex string, startOffMS, durMS int64, category string, status int16) {
		spanBytes, _ := hex.DecodeString(spanHex)
		var parentBytes []byte
		if parentHex != "" {
			parentBytes, _ = hex.DecodeString(parentHex)
		}
		startNanos := strconv.FormatInt(baseTime.Add(time.Duration(startOffMS)*time.Millisecond).UnixNano(), 10)
		endNanos := strconv.FormatInt(baseTime.Add(time.Duration(startOffMS+durMS)*time.Millisecond).UnixNano(), 10)
		_, err := pool.Exec(ctx, `INSERT INTO olp.trace_spans (
			project_id, api_key_id, principal_digest, trace_id, span_id, parent_span_id,
			started_nanos, ended_nanos, category, status, attributes
		) VALUES ($1::uuid, $2::uuid, decode(repeat('11',32),'hex'), $3, $4, $5,
			$6::numeric, $7::numeric, $8, $9, '{}'::jsonb)`,
			fix.projectID, fix.keyID, traceBytes, spanBytes, parentBytes, startNanos, endNanos, category, status)
		if err != nil {
			t.Fatalf("insert span: %v", err)
		}
	}

	insertSpan(fixA, "1111111111111111", "", 0, 1100, "invoke_agent", 1)
	insertSpan(fixA, "2222222222222222", "1111111111111111", 100, 400, "execute_tool", 2)
	insertSpan(fixA, "3333333333333333", "1111111111111111", 550, 300, "chat", 1)
	insertSpan(fixB, "4444444444444444", "", 50, 800, "invoke_agent", 2)

	// 1. Verify ReadTrace with project A scope and bounded truncation.
	traceRes, err := reports.ReadTrace(ctx, pool, traceBytes, reports.TraceQueryOptions{
		Projects:     reports.OnlyProjects(fixA.projectID),
		RequestLimit: 2,
		SpanLimit:    2,
	})
	if err != nil {
		t.Fatalf("ReadTrace(project A): %v", err)
	}
	if !traceRes.RequestsTruncated || len(traceRes.Requests) != 2 {
		t.Fatalf("requests truncated=%v len=%d, want true len=2", traceRes.RequestsTruncated, len(traceRes.Requests))
	}
	if !traceRes.SpansTruncated || len(traceRes.Spans) != 2 {
		t.Fatalf("spans truncated=%v len=%d, want true len=2", traceRes.SpansTruncated, len(traceRes.Spans))
	}
	if traceRes.Totals.RequestCount != 3 || traceRes.Totals.SpanCount != 3 {
		t.Fatalf("totals counts = (%d req, %d span), want (3, 3)", traceRes.Totals.RequestCount, traceRes.Totals.SpanCount)
	}
	// 1 failed request (502) + 1 failed span (status=2) = 2 errors; Project B errors excluded.
	if traceRes.Totals.ErrorCount != 2 {
		t.Fatalf("totals error_count = %d, want 2", traceRes.Totals.ErrorCount)
	}
	if traceRes.Totals.InputTokens != 450 || traceRes.Totals.OutputTokens != 135 {
		t.Fatalf("totals tokens = (%d in, %d out), want (450, 135)", traceRes.Totals.InputTokens, traceRes.Totals.OutputTokens)
	}

	// 2. Verify ReadTrace returns pgx.ErrNoRows for an unauthorized project.
	_, err = reports.ReadTrace(ctx, pool, traceBytes, reports.TraceQueryOptions{
		Projects: reports.OnlyProjects(uuid.NewString()),
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unauthorized ReadTrace err = %v, want pgx.ErrNoRows", err)
	}

	// 3. Verify ReadSessionSummary aggregates across all pages for Project A only.
	sessionKey := "session"
	page1, nextCursor, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		Projects:         reports.OnlyProjects(fixA.projectID),
		AttributionKey:   &sessionKey,
		AttributionValue: &sessionID,
	}, nil, 2)
	if err != nil {
		t.Fatalf("ListRequests page1: %v", err)
	}
	if len(page1) != 2 || nextCursor == nil {
		t.Fatalf("expected multi-page session results: len=%d nextCursor=%v", len(page1), nextCursor)
	}

	summary, err := reports.ReadSessionSummary(ctx, pool, sessionID, reports.RequestFilters{
		Projects: reports.OnlyProjects(fixA.projectID),
	})
	if err != nil {
		t.Fatalf("ReadSessionSummary: %v", err)
	}
	if summary.RequestCount != 5 {
		t.Fatalf("session request_count = %d, want 5", summary.RequestCount)
	}
	if summary.ErrorCount != 1 {
		t.Fatalf("session error_count = %d, want 1", summary.ErrorCount)
	}
	if summary.TotalLatencyMS != 2000 {
		t.Fatalf("session total_latency_ms = %d, want 2000", summary.TotalLatencyMS)
	}
	if summary.MaxLatencyMS == nil || *summary.MaxLatencyMS != 600 {
		t.Fatalf("session max_latency_ms = %v, want 600", summary.MaxLatencyMS)
	}
	if summary.InputTokens != 600 || summary.OutputTokens != 200 {
		t.Fatalf("session tokens = (%d in, %d out), want (600, 200)", summary.InputTokens, summary.OutputTokens)
	}
}

type capturedQuery struct {
	sql  string
	args []any
}

type capturingQueryer struct {
	pool    *pgxpool.Pool
	queries []capturedQuery
}

func (c *capturingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, capturedQuery{sql: sql, args: append([]any(nil), args...)})
	return c.pool.Query(ctx, sql, args...) //nolint:rowserrcheck // caller iterates rows and checks rows.Err()
}

func (c *capturingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, capturedQuery{sql: sql, args: append([]any(nil), args...)})
	return c.pool.QueryRow(ctx, sql, args...)
}

type batchCapturingQueryer struct {
	pool          *pgxpool.Pool
	batches       int
	directQueries int
	queries       []capturedQuery
}

func (c *batchCapturingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.directQueries++
	c.queries = append(c.queries, capturedQuery{sql: sql, args: append([]any(nil), args...)})
	return c.pool.Query(ctx, sql, args...) //nolint:rowserrcheck // caller iterates rows and checks rows.Err()
}

func (c *batchCapturingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.directQueries++
	c.queries = append(c.queries, capturedQuery{sql: sql, args: append([]any(nil), args...)})
	return c.pool.QueryRow(ctx, sql, args...)
}

func (c *batchCapturingQueryer) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	c.batches++
	for _, qq := range b.QueuedQueries {
		c.queries = append(c.queries, capturedQuery{sql: qq.SQL, args: append([]any(nil), qq.Arguments...)})
	}
	return c.pool.SendBatch(ctx, b)
}

func TestReadTraceBatchingAndTotalsParity(t *testing.T) {
	pool, _ := harness.Database(t)
	ctx := t.Context()
	fix := newUsageFixture(t, pool)

	traceBytes, err := hex.DecodeString("fedcba9876543210fedcba9876543210")
	if err != nil {
		t.Fatalf("decode trace id: %v", err)
	}
	otlpOnlyTraceBytes, err := hex.DecodeString("abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatalf("decode otlp trace id: %v", err)
	}
	baseTime := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Minute)

	insertReq := func(offsetMS, latencyMS int64, completed bool, status int, errClass *string, inputTok, outputTok, cachedTok int64, cost *string, unpriced bool) {
		reqID := uuid.NewString()
		started := baseTime.Add(time.Duration(offsetMS) * time.Millisecond)
		var completedAt *time.Time
		if completed {
			c := started.Add(time.Duration(latencyMS) * time.Millisecond)
			completedAt = &c
		}
		_, err := pool.Exec(ctx, `INSERT INTO olp.requests (
			id, runtime_generation_id, api_key_id, route_slug, operation, surface,
			started_at, completed_at, status_code, error_class, total_latency_ms, attempt_count,
			end_user_digest, origin, attribution, trace_id
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'agent-route', 'generation', 'openai-chat',
			$4, $5, $6, $7, $8, 1, '', 'caller', '{}'::jsonb, $9)`,
			reqID, fix.generationID, fix.keyID, started, completedAt, status, errClass, latencyMS, traceBytes)
		if err != nil {
			t.Fatalf("insert request: %v", err)
		}
		if _, err = pool.Exec(ctx, `INSERT INTO olp.usage_request_anchors (request_id, request_started_at) VALUES ($1::uuid, $2)`, reqID, started); err != nil {
			t.Fatalf("insert usage anchor: %v", err)
		}
		attemptID := uuid.NewString()
		_, err = pool.Exec(ctx, `INSERT INTO olp.attempt_usage_facts (
			event_id, attempt_id, request_id, request_started_at, attempt_ordinal, observed_at,
			provider_id, route_slug, upstream_model, api_key_id, operation, surface,
			attribution, end_user_digest, model_family, estimate_provenance,
			charge_status, usage_observed, usage_complete,
			input_tokens, output_tokens, cached_input_tokens, estimated_cost, charge, currency, unpriced, unpriced_cause,
			request_counted, provider_request_counted, model_request_counted, target_request_counted,
			request_unpriced_counted, provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted,
			request_incomplete_counted, provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted
		) VALUES ($1::uuid, $1::uuid, $2::uuid, $3, 1, $3,
			$4::uuid, 'agent-route', 'gpt-4o', $5::uuid, 'generation', 'openai-chat',
			'{}'::jsonb, '', 'gpt-4o', '',
			'billable', true, true,
			$6, $7, $8, $9::numeric, $9::numeric, 'USD', $10, CASE WHEN $10 THEN 'no_applicable_price' ELSE NULL END,
			true, true, true, true,
			false, false, false, false,
			false, false, false, false)`,
			attemptID, reqID, started, fix.providerID, fix.keyID, inputTok, outputTok, cachedTok, cost, unpriced)
		if err != nil {
			t.Fatalf("insert usage fact: %v", err)
		}
	}

	cost1 := "0.0100"
	cost2 := "0.0200"
	errClass := "upstream_timeout"
	insertReq(0, 200, true, 200, nil, 100, 50, 10, &cost1, false)
	insertReq(250, 500, false, 502, &errClass, 200, 10, 5, &cost2, false)
	insertReq(800, 300, true, 200, nil, 150, 75, 0, nil, true)

	insertSpan := func(tBytes []byte, spanHex string, startOffMS, durMS int64, status int16, attrs string) {
		spanBytes, _ := hex.DecodeString(spanHex)
		startNanos := strconv.FormatInt(baseTime.Add(time.Duration(startOffMS)*time.Millisecond).UnixNano(), 10)
		endNanos := strconv.FormatInt(baseTime.Add(time.Duration(startOffMS+durMS)*time.Millisecond).UnixNano(), 10)
		_, err := pool.Exec(ctx, `INSERT INTO olp.trace_spans (
			project_id, api_key_id, principal_digest, trace_id, span_id,
			started_nanos, ended_nanos, category, status, attributes
		) VALUES ($1::uuid, $2::uuid, decode(repeat('11',32),'hex'), $3, $4,
			$5::numeric, $6::numeric, 'chat', $7, $8::jsonb)`,
			fix.projectID, fix.keyID, tBytes, spanBytes, startNanos, endNanos, status, attrs)
		if err != nil {
			t.Fatalf("insert span: %v", err)
		}
	}

	insertSpan(traceBytes, "1111111111111111", 0, 1200, 1, `{"gen_ai.usage.input_tokens":999,"gen_ai.usage.output_tokens":888}`)
	insertSpan(traceBytes, "2222222222222222", 100, 400, 2, `{"gen_ai.usage.input_tokens":"777"}`)
	insertSpan(traceBytes, "3333333333333333", 550, 300, 1, `{}`)

	// OTLP-only trace with numeric, digit-only string, and invalid token attributes.
	insertSpan(otlpOnlyTraceBytes, "aaaaaaaaaaaaaaaa", 0, 300, 1, `{"gen_ai.usage.input_tokens":120,"gen_ai.usage.output_tokens":45}`)
	insertSpan(otlpOnlyTraceBytes, "bbbbbbbbbbbbbbbb", 100, 400, 2, `{"gen_ai.usage.input_tokens":"80","gen_ai.usage.output_tokens":"25"}`)
	insertSpan(otlpOnlyTraceBytes, "cccccccccccccccc", 200, 200, 1, `{"gen_ai.usage.input_tokens":-5,"gen_ai.usage.output_tokens":"bad"}`)

	opts := reports.TraceQueryOptions{Projects: reports.OnlyProjects(fix.projectID)}

	// 1. Non-truncated trace via batch-capable queryer: 1 batch, 3 queries (down from 5).
	batched := &batchCapturingQueryer{pool: pool}
	nonTrunc, err := reports.ReadTrace(ctx, batched, traceBytes, opts)
	if err != nil {
		t.Fatalf("ReadTrace non-truncated batched: %v", err)
	}
	if batched.batches != 1 || batched.directQueries != 0 || len(batched.queries) != 3 {
		t.Fatalf("non-truncated batched counts = (batches=%d, direct=%d, queries=%d), want (1, 0, 3)",
			batched.batches, batched.directQueries, len(batched.queries))
	}
	if nonTrunc.TraceURL != nil {
		t.Fatalf("expected nil TraceURL when setting absent, got %q", *nonTrunc.TraceURL)
	}

	// 2. Non-truncated trace via plain Queryer fallback (no SendBatch): 3 queries.
	fallback := &capturingQueryer{pool: pool}
	fallbackRes, err := reports.ReadTrace(ctx, fallback, traceBytes, opts)
	if err != nil {
		t.Fatalf("ReadTrace non-truncated fallback: %v", err)
	}
	if len(fallback.queries) != 3 {
		t.Fatalf("non-truncated fallback queries = %d, want 3", len(fallback.queries))
	}

	// 3. Truncated trace (both requests and spans truncated): 2 batches, 5 queries, no span token regex.
	truncCap := &batchCapturingQueryer{pool: pool}
	truncRes, err := reports.ReadTrace(ctx, truncCap, traceBytes, reports.TraceQueryOptions{
		Projects:     reports.OnlyProjects(fix.projectID),
		RequestLimit: 2,
		SpanLimit:    2,
	})
	if err != nil {
		t.Fatalf("ReadTrace truncated: %v", err)
	}
	if truncCap.batches != 2 || truncCap.directQueries != 0 || len(truncCap.queries) != 5 {
		t.Fatalf("truncated batched counts = (batches=%d, direct=%d, queries=%d), want (2, 0, 5)",
			truncCap.batches, truncCap.directQueries, len(truncCap.queries))
	}
	for _, q := range truncCap.queries[3:] {
		if strings.Contains(q.sql, "gen_ai.usage.input_tokens") || strings.Contains(q.sql, "gen_ai.usage.output_tokens") {
			t.Fatalf("expected span totals query to omit token regex when requests exist: %s", q.sql)
		}
	}

	// Assert exact parity between in-memory totals (batched + fallback) and SQL aggregate totals.
	assertTotalsEqual := func(label string, got, want reports.TraceTotals) {
		t.Helper()
		ptrStr := func(p *string) string {
			if p == nil {
				return "<nil>"
			}
			return *p
		}
		ptrInt64 := func(p *int64) string {
			if p == nil {
				return "<nil>"
			}
			return strconv.FormatInt(*p, 10)
		}
		if got.RequestCount != want.RequestCount ||
			got.SpanCount != want.SpanCount ||
			got.ErrorCount != want.ErrorCount ||
			ptrInt64(got.TotalDurationMS) != ptrInt64(want.TotalDurationMS) ||
			got.InputTokens != want.InputTokens ||
			got.OutputTokens != want.OutputTokens ||
			got.CachedInputTokens != want.CachedInputTokens ||
			ptrStr(got.EstimatedCost) != ptrStr(want.EstimatedCost) ||
			ptrStr(got.Charge) != ptrStr(want.Charge) ||
			ptrStr(got.Currency) != ptrStr(want.Currency) ||
			got.Unpriced != want.Unpriced {
			t.Fatalf("%s totals mismatch:\n got: %+v (dur=%s cost=%s charge=%s cur=%s)\nwant: %+v (dur=%s cost=%s charge=%s cur=%s)",
				label,
				got, ptrInt64(got.TotalDurationMS), ptrStr(got.EstimatedCost), ptrStr(got.Charge), ptrStr(got.Currency),
				want, ptrInt64(want.TotalDurationMS), ptrStr(want.EstimatedCost), ptrStr(want.Charge), ptrStr(want.Currency))
		}
	}

	assertTotalsEqual("non-truncated vs truncated SQL", nonTrunc.Totals, truncRes.Totals)
	assertTotalsEqual("fallback vs truncated SQL", fallbackRes.Totals, truncRes.Totals)
	if nonTrunc.Totals.EstimatedCost == nil || *nonTrunc.Totals.EstimatedCost != "0.030000000000" {
		t.Fatalf("estimated_cost = %v, want 0.030000000000", nonTrunc.Totals.EstimatedCost)
	}

	// 4. OTLP-only trace: non-truncated (1 batch, 3 queries) vs truncated (1 batch + 1 span totals query).
	otlpCap := &batchCapturingQueryer{pool: pool}
	otlpNonTrunc, err := reports.ReadTrace(ctx, otlpCap, otlpOnlyTraceBytes, opts)
	if err != nil {
		t.Fatalf("ReadTrace OTLP-only non-truncated: %v", err)
	}
	if otlpCap.batches != 1 || otlpCap.directQueries != 0 || len(otlpCap.queries) != 3 {
		t.Fatalf("OTLP-only non-truncated counts = (batches=%d, direct=%d, queries=%d), want (1, 0, 3)",
			otlpCap.batches, otlpCap.directQueries, len(otlpCap.queries))
	}
	otlpTruncCap := &batchCapturingQueryer{pool: pool}
	otlpTrunc, err := reports.ReadTrace(ctx, otlpTruncCap, otlpOnlyTraceBytes, reports.TraceQueryOptions{
		Projects:  reports.OnlyProjects(fix.projectID),
		SpanLimit: 2,
	})
	if err != nil {
		t.Fatalf("ReadTrace OTLP-only truncated: %v", err)
	}
	if otlpTruncCap.batches != 1 || otlpTruncCap.directQueries != 1 || len(otlpTruncCap.queries) != 4 {
		t.Fatalf("OTLP-only truncated counts = (batches=%d, direct=%d, queries=%d), want (1, 1, 4)",
			otlpTruncCap.batches, otlpTruncCap.directQueries, len(otlpTruncCap.queries))
	}
	assertTotalsEqual("OTLP-only non-truncated vs truncated SQL", otlpNonTrunc.Totals, otlpTrunc.Totals)
	if otlpNonTrunc.Totals.InputTokens != 200 || otlpNonTrunc.Totals.OutputTokens != 70 {
		t.Fatalf("OTLP-only tokens = (%d, %d), want (200, 70)", otlpNonTrunc.Totals.InputTokens, otlpNonTrunc.Totals.OutputTokens)
	}

	// 5. Verify trace_url_template is populated from the batched settings query.
	if _, err := pool.Exec(ctx,
		`INSERT INTO olp.settings (key, value, etag, updated_by) VALUES ('trace_url_template', 'https://traces.example.com/{trace_id}', $1::uuid, $2::uuid)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, etag = EXCLUDED.etag, updated_by = EXCLUDED.updated_by`,
		uuid.NewString(), fix.ownerID,
	); err != nil {
		t.Fatalf("upsert trace_url_template: %v", err)
	}
	withURL, err := reports.ReadTrace(ctx, pool, traceBytes, opts)
	if err != nil {
		t.Fatalf("ReadTrace with trace_url_template: %v", err)
	}
	wantURL := "https://traces.example.com/fedcba9876543210fedcba9876543210"
	if withURL.TraceURL == nil || *withURL.TraceURL != wantURL {
		t.Fatalf("TraceURL = %v, want %q", withURL.TraceURL, wantURL)
	}

	// 6. Unauthorized / empty trace returns pgx.ErrNoRows in 1 batch (3 queries).
	emptyCap := &batchCapturingQueryer{pool: pool}
	_, err = reports.ReadTrace(ctx, emptyCap, traceBytes, reports.TraceQueryOptions{
		Projects: reports.OnlyProjects(uuid.NewString()),
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unauthorized ReadTrace err = %v, want pgx.ErrNoRows", err)
	}
	if emptyCap.batches != 1 || emptyCap.directQueries != 0 || len(emptyCap.queries) != 3 {
		t.Fatalf("empty batched counts = (batches=%d, direct=%d, queries=%d), want (1, 0, 3)",
			emptyCap.batches, emptyCap.directQueries, len(emptyCap.queries))
	}
}

func BenchmarkReadTrace(b *testing.B) {
	pool, _ := harness.Database(b)
	ctx := b.Context()

	ownerID := uuid.NewString()
	projectID := uuid.NewString()
	providerID := uuid.NewString()
	keyID := uuid.NewString()
	generationID := uuid.NewString()

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO olp.users (id,email,display_name,role,etag) VALUES ($1::uuid,$1::text || '@example.com','Bench','owner',$1::uuid)`, []any{ownerID}},
		{`INSERT INTO olp.projects (id,name,etag,created_by) VALUES ($1::uuid,$1::text,$1::uuid,$2)`, []any{projectID, ownerID}},
		{`INSERT INTO olp.providers (id,name,kind,state,configuration,etag,slots_etag,created_by,project_id) VALUES ($1::uuid,$1::text,'openai_compatible','draft','{}',$1::uuid,$1::uuid,$2,$3)`, []any{providerID, ownerID, projectID}},
		{`INSERT INTO olp.api_keys (id,lookup_id,digest,name,created_by,policy,etag,project_id) VALUES ($1::uuid,$1::text,decode(repeat('00',32),'hex'),'Bench',$2,'{}',$1::uuid,$3)`, []any{keyID, ownerID, projectID}},
		{insertFixtureRelease, []any{generationID, "{}", ownerID}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			b.Fatalf("seed fixture: %v", err)
		}
	}

	traceBytes, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	baseTime := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)

	for i := range 25 {
		reqID := uuid.NewString()
		started := baseTime.Add(time.Duration(i*50) * time.Millisecond)
		completed := started.Add(120 * time.Millisecond)
		if _, err := pool.Exec(ctx, `INSERT INTO olp.requests (
			id, runtime_generation_id, api_key_id, route_slug, operation, surface,
			started_at, completed_at, status_code, total_latency_ms, attempt_count,
			end_user_digest, origin, attribution, trace_id
		) VALUES ($1::uuid, $2::uuid, $3::uuid, 'agent-route', 'generation', 'openai-chat',
			$4, $5, 200, 120, 1, '', 'caller', '{}'::jsonb, $6)`,
			reqID, generationID, keyID, started, completed, traceBytes); err != nil {
			b.Fatalf("insert request %d: %v", i, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO olp.usage_request_anchors (request_id, request_started_at) VALUES ($1::uuid, $2)`, reqID, started); err != nil {
			b.Fatalf("insert anchor %d: %v", i, err)
		}
		attemptID := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO olp.attempt_usage_facts (
			event_id, attempt_id, request_id, request_started_at, attempt_ordinal, observed_at,
			provider_id, route_slug, upstream_model, api_key_id, operation, surface,
			attribution, end_user_digest, model_family, estimate_provenance,
			charge_status, usage_observed, usage_complete,
			input_tokens, output_tokens, estimated_cost, charge, currency, unpriced,
			request_counted, provider_request_counted, model_request_counted, target_request_counted,
			request_unpriced_counted, provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted,
			request_incomplete_counted, provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted
		) VALUES ($1::uuid, $1::uuid, $2::uuid, $3, 1, $3,
			$4::uuid, 'agent-route', 'gpt-4o', $5::uuid, 'generation', 'openai-chat',
			'{}'::jsonb, '', 'gpt-4o', '',
			'billable', true, true,
			150, 60, 0.0045, 0.0045, 'USD', false,
			true, true, true, true,
			false, false, false, false,
			false, false, false, false)`,
			attemptID, reqID, started, providerID, keyID); err != nil {
			b.Fatalf("insert fact %d: %v", i, err)
		}
	}

	for i := range 60 {
		spanBytes := make([]byte, 8)
		spanBytes[7] = byte(i + 1)
		startNanos := strconv.FormatInt(baseTime.Add(time.Duration(i*20)*time.Millisecond).UnixNano(), 10)
		endNanos := strconv.FormatInt(baseTime.Add(time.Duration(i*20+80)*time.Millisecond).UnixNano(), 10)
		if _, err := pool.Exec(ctx, `INSERT INTO olp.trace_spans (
			project_id, api_key_id, principal_digest, trace_id, span_id,
			started_nanos, ended_nanos, category, status, attributes
		) VALUES ($1::uuid, $2::uuid, decode(repeat('11',32),'hex'), $3, $4,
			$5::numeric, $6::numeric, 'chat', 1, '{"gen_ai.usage.input_tokens":150,"gen_ai.usage.output_tokens":60}'::jsonb)`,
			projectID, keyID, traceBytes, spanBytes, startNanos, endNanos); err != nil {
			b.Fatalf("insert span %d: %v", i, err)
		}
	}

	opts := reports.TraceQueryOptions{Projects: reports.OnlyProjects(projectID)}

	b.ResetTimer()
	for b.Loop() {
		res, err := reports.ReadTrace(ctx, pool, traceBytes, opts)
		if err != nil {
			b.Fatalf("ReadTrace: %v", err)
		}
		if res.Totals.RequestCount != 25 || res.Totals.SpanCount != 60 {
			b.Fatalf("unexpected totals: %+v", res.Totals)
		}
	}
}

func explainAnalyzeBuffers(t *testing.T, ctx context.Context, pool *pgxpool.Pool, q capturedQuery) string {
	t.Helper()
	rows, err := pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+q.sql, q.args...)
	if err != nil {
		t.Fatalf("EXPLAIN failed for %s: %v", q.sql, err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan explain line: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain rows err: %v", err)
	}
	return strings.Join(lines, "\n")
}

func TestSessionIndexPlansAcrossPartitions(t *testing.T) {
	pool, _ := harness.Database(t)
	ctx := t.Context()
	fix := newUsageFixture(t, pool)

	partitions := []struct {
		name  string
		start string
		end   string
	}{
		{"requests_2025_01", "2025-01-01T00:00:00Z", "2025-02-01T00:00:00Z"},
		{"requests_2025_02", "2025-02-01T00:00:00Z", "2025-03-01T00:00:00Z"},
		{"requests_2025_03", "2025-03-01T00:00:00Z", "2025-04-01T00:00:00Z"},
	}
	for _, p := range partitions {
		stmt := fmt.Sprintf(
			"CREATE TABLE olp.%s PARTITION OF olp.requests FOR VALUES FROM ('%s') TO ('%s')",
			p.name, p.start, p.end,
		)
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("create partition %s: %v", p.name, err)
		}
		var inheritedCount int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM pg_inherits inh
			JOIN pg_class parent ON parent.oid = inh.inhparent
			JOIN pg_namespace parent_ns ON parent_ns.oid = parent.relnamespace
			JOIN pg_index idx ON idx.indexrelid = inh.inhrelid
			JOIN pg_class tbl ON tbl.oid = idx.indrelid
			JOIN pg_namespace tbl_ns ON tbl_ns.oid = tbl.relnamespace
			WHERE parent_ns.nspname = 'olp'
			  AND parent.relname = 'requests_session_started_at_id_idx'
			  AND tbl_ns.nspname = 'olp'
			  AND tbl.relname = $1`,
			p.name,
		).Scan(&inheritedCount); err != nil {
			t.Fatalf("check inherited index on %s: %v", p.name, err)
		}
		if inheritedCount != 1 {
			t.Fatalf("partition %s inherited session index count = %d, want 1", p.name, inheritedCount)
		}
	}

	targetSession := "sess-indexed-plan"
	for _, p := range partitions {
		// Insert 2,000 non-matching rows and 2 target session rows into each partition.
		if _, err := pool.Exec(ctx, `
			INSERT INTO olp.requests (
				id, runtime_generation_id, api_key_id, route_slug, operation, surface,
				started_at, completed_at, status_code, total_latency_ms, attempt_count,
				end_user_digest, origin, attribution
			)
			SELECT
				gen_random_uuid(),
				$1::uuid,
				$2::uuid,
				'agent-route',
				'generation',
				'openai-chat',
				$3::timestamptz + (g * interval '10 seconds'),
				$3::timestamptz + (g * interval '10 seconds') + interval '250 milliseconds',
				200,
				250,
				1,
				'',
				'caller',
				CASE
					WHEN g <= 2 THEN jsonb_build_object('session', $4::text)
					WHEN g % 20 = 0 THEN jsonb_build_object('session', 'other-sess-' || g::text)
					ELSE '{}'::jsonb
				END
			FROM generate_series(1, 2002) AS g`,
			fix.generationID, fix.keyID, p.start, targetSession,
		); err != nil {
			t.Fatalf("seed partition %s: %v", p.name, err)
		}
	}
	if _, err := pool.Exec(ctx, "ANALYZE olp.requests"); err != nil {
		t.Fatalf("analyze olp.requests: %v", err)
	}

	filters := reports.RequestFilters{
		Projects:  reports.AllProjects(),
		SessionID: &targetSession,
	}

	cap := &capturingQueryer{pool: pool}
	items, nextCursor, err := reports.ListRequests(ctx, cap, filters, nil, 50)
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if len(items) != 6 || nextCursor != nil {
		t.Fatalf("ListRequests len=%d nextCursor=%v, want 6 nil", len(items), nextCursor)
	}

	exportRows, err := reports.ReadRequestExport(ctx, cap, filters)
	if err != nil {
		t.Fatalf("ReadRequestExport: %v", err)
	}
	if len(exportRows) != 6 {
		t.Fatalf("ReadRequestExport len=%d, want 6", len(exportRows))
	}

	summary, err := reports.ReadSessionSummary(ctx, cap, targetSession, reports.RequestFilters{
		Projects: reports.AllProjects(),
	})
	if err != nil {
		t.Fatalf("ReadSessionSummary: %v", err)
	}
	if summary.RequestCount != 6 {
		t.Fatalf("ReadSessionSummary request_count=%d, want 6", summary.RequestCount)
	}

	if len(cap.queries) != 3 {
		t.Fatalf("captured %d queries, want 3", len(cap.queries))
	}
	names := []string{"ListRequests", "ReadRequestExport", "ReadSessionSummary"}
	for i, name := range names {
		plan := explainAnalyzeBuffers(t, ctx, pool, cap.queries[i])
		t.Logf("%s plan:\n%s", name, plan)
		if !strings.Contains(plan, "Index Scan") && !strings.Contains(plan, "Bitmap Index Scan") {
			t.Fatalf("%s did not use an index scan:\n%s", name, plan)
		}
		if strings.Contains(plan, "Seq Scan on requests_2025_") {
			t.Fatalf("%s fell back to Seq Scan on olp.requests partition:\n%s", name, plan)
		}
	}
}
