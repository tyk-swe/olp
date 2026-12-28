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
