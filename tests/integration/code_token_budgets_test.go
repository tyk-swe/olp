//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/tests/harness"
)

type budgetSQLTracer struct {
	mu      sync.Mutex
	enabled bool
	queries []string
}

func (tr *budgetSQLTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	if tr.enabled {
		tr.queries = append(tr.queries, data.SQL)
	}
	tr.mu.Unlock()
	return ctx
}

func (tr *budgetSQLTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *budgetSQLTracer) record(fn func()) []string {
	tr.mu.Lock()
	tr.queries = nil
	tr.enabled = true
	tr.mu.Unlock()
	defer func() {
		tr.mu.Lock()
		tr.enabled = false
		tr.mu.Unlock()
	}()
	fn()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := make([]string, len(tr.queries))
	copy(out, tr.queries)
	return out
}

func insertTokenBudget(t *testing.T, pool *pgxpool.Pool, projectID, userID string, routeID, keyID *string, daily, monthly *int64, enabled bool) string {
	t.Helper()
	id := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.code_token_budgets(id,project_id,route_id,api_key_id,daily_tokens,monthly_tokens,enabled,etag,created_by)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, projectID, routeID, keyID, daily, monthly, enabled, uuid.NewString(), userID)
	return id
}

func TestCodeTokenBudgetsMigrationIndexes(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)

	var attemptsDef string
	if err := pool.QueryRow(t.Context(), `SELECT indexdef FROM pg_indexes WHERE schemaname='olp' AND tablename='code_attempts' AND indexname='code_attempts_project_created'`).Scan(&attemptsDef); err != nil {
		t.Fatalf("missing code_attempts_project_created index: %v", err)
	}
	for _, want := range []string{"(project_id, created_at)", "INCLUDE (route_id, api_key_id, state, reserved_tokens, reported_tokens, id)"} {
		if !strings.Contains(attemptsDef, want) {
			t.Fatalf("code_attempts_project_created indexdef = %q, want substring %q", attemptsDef, want)
		}
	}

	var budgetsDef string
	if err := pool.QueryRow(t.Context(), `SELECT indexdef FROM pg_indexes WHERE schemaname='olp' AND tablename='code_token_budgets' AND indexname='code_token_budgets_project_enabled'`).Scan(&budgetsDef); err != nil {
		t.Fatalf("missing code_token_budgets_project_enabled index: %v", err)
	}
	if !strings.Contains(budgetsDef, "(project_id)") || !strings.Contains(budgetsDef, "WHERE enabled") {
		t.Fatalf("code_token_budgets_project_enabled indexdef = %q, want partial index on (project_id) WHERE enabled", budgetsDef)
	}
}

func TestCodeTokenBudgetsExplainUsesIndexScan(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)

	// Seed a real binding so FK constraints on olp.code_attempts are satisfied.
	permit, err := journey.store.Admit(t.Context(), journey.admission("model", "seed-binding"))
	if err != nil {
		t.Fatal(err)
	}
	if err := journey.store.Settle(t.Context(), permit.Attempt.ID, code.Usage{Total: new(int64(10))}); err != nil {
		t.Fatal(err)
	}

	// Seed 6,000 historical prior-month rows so the planner has realistic selectivity.
	mustExec(t, pool, `INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens,reported_tokens,created_at,finished_at)
		SELECT gen_random_uuid(),$1,$2,$3,$4,$5,$6,'responses','model','settled',100,80,
			date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - ((g % 180 + 1) * interval '1 day'),
			date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - ((g % 180 + 1) * interval '1 day') + interval '1 second'
		FROM generate_series(1,6000) AS g`,
		journey.route.ProjectID, journey.route.ID, journey.route.RevisionID, journey.key, permit.Binding.ID, permit.Account.ID)
	mustExec(t, pool, `VACUUM ANALYZE olp.code_attempts`)

	var dayStart, monthStart time.Time
	if err := pool.QueryRow(t.Context(), `SELECT date_trunc('day',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`).Scan(&dayStart, &monthStart); err != nil {
		t.Fatal(err)
	}

	budgetID := uuid.NewString()
	rows, err := pool.Query(t.Context(), `EXPLAIN (ANALYZE, BUFFERS)
		WITH attempts AS MATERIALIZED (
			SELECT route_id,api_key_id,state,reserved_tokens,reported_tokens,created_at
			FROM olp.code_attempts
			WHERE project_id=$1 AND created_at >= $2 AND id<>$3
		),
		windows AS (
			SELECT *
			FROM unnest($4::uuid[],$5::text[],$6::timestamptz[],$7::bigint[],$8::uuid[],$9::uuid[])
				AS w(budget_id,period,starts_at,maximum,route_id,api_key_id)
		)
		SELECT COALESCE(bool_and(avail),true)
		FROM (
			SELECT COALESCE(sum(CASE WHEN a.state IN ('prepared','uncertain') THEN a.reserved_tokens ELSE COALESCE(a.reported_tokens,0) END),0) <= w.maximum - $10::bigint
				AND NOT COALESCE(bool_or(a.state IN ('prepared','uncertain') AND a.reserved_tokens=0),false)
				AND NOT COALESCE(bool_or(a.state='bound_violation'),false) AS avail
			FROM windows w
			LEFT JOIN attempts a
				ON (w.route_id IS NULL OR a.route_id=w.route_id)
				AND (w.api_key_id IS NULL OR a.api_key_id=w.api_key_id)
				AND a.created_at >= w.starts_at
			GROUP BY w.budget_id,w.period,w.maximum
		) s`,
		journey.route.ProjectID, monthStart, uuid.NewString(),
		[]string{budgetID, budgetID},
		[]string{"day", "month"},
		[]time.Time{dayStart, monthStart},
		[]int64{1000, 10000},
		[]*string{nil, nil},
		[]*string{nil, nil},
		int64(100),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var planLines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		planLines = append(planLines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(planLines, "\n")
	if strings.Contains(plan, "Seq Scan on code_attempts") {
		t.Fatalf("expected index scan on code_attempts, got Seq Scan:\n%s", plan)
	}
	if !strings.Contains(plan, "Index Only Scan using code_attempts_project_created") && !strings.Contains(plan, "Index Scan using code_attempts_project_created") {
		t.Fatalf("expected Index (Only) Scan using code_attempts_project_created, got:\n%s", plan)
	}
}

func TestCodeTokenBudgetsEnforcementAndLifecycle(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)

	var userID string
	if err := pool.QueryRow(t.Context(), `SELECT created_by::text FROM olp.projects WHERE id=$1`, journey.route.ProjectID).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	admitWithBound := func(conv string, tokens int64) (sessions.Permit, error) {
		in := journey.admission("model", conv)
		if tokens > 0 {
			in.Bound = &code.TokenBound{Tokens: tokens, Evidence: "max_output_tokens"}
		}
		return journey.store.Admit(t.Context(), in)
	}

	// 1. Mid-window activation: run an attempt BEFORE any budget exists.
	prior, err := admitWithBound("mid-window-prior", 0)
	if err != nil {
		t.Fatalf("prior unbounded admit: %v", err)
	}
	if err := journey.store.Settle(t.Context(), prior.Attempt.ID, code.Usage{Total: new(int64(300))}); err != nil {
		t.Fatalf("settle prior: %v", err)
	}

	// Create two overlapping budgets mid-window:
	// - project budget: daily=1000, monthly=1500
	// - route+key budget: daily=800, monthly=2000
	projBudget := insertTokenBudget(t, pool, journey.route.ProjectID, userID, nil, nil, new(int64(1000)), new(int64(1500)), true)
	scopedBudget := insertTokenBudget(t, pool, journey.route.ProjectID, userID, &journey.route.ID, &journey.key, new(int64(800)), new(int64(2000)), true)

	// 300 already used in current window; requesting 501 exceeds scoped daily cap (800 - 300 = 500).
	if _, err := admitWithBound("mid-window-over", 501); err == nil {
		t.Fatalf("expected 429 code_token_budget_exhausted for mid-window cap")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != http.StatusTooManyRequests || refusal.Code != "code_token_budget_exhausted" {
		t.Fatalf("mid-window over cap err = %v, want 429 code_token_budget_exhausted", err)
	}

	// Verify atomic rollback: no code_token_windows or code_token_reservations rows left behind.
	var winCount, resCount int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.code_token_windows WHERE budget_id IN ($1,$2)`, projBudget, scopedBudget).Scan(&winCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.code_token_reservations WHERE budget_id IN ($1,$2)`, projBudget, scopedBudget).Scan(&resCount); err != nil {
		t.Fatal(err)
	}
	if winCount != 0 || resCount != 0 {
		t.Fatalf("expected atomic rollback after exhaustion, got windows=%d reservations=%d", winCount, resCount)
	}

	// 2. Request 400 tokens (fits: 300 + 400 <= 800) and verify all 4 windows reserved.
	first, err := admitWithBound("budget-ok-1", 400)
	if err != nil {
		t.Fatalf("admit 400: %v", err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.code_token_reservations WHERE attempt_id=$1`, first.Attempt.ID).Scan(&resCount); err != nil {
		t.Fatal(err)
	}
	if resCount != 4 {
		t.Fatalf("reservations for first attempt = %d, want 4", resCount)
	}

	// 3. Request another 200 (300 + 400 + 200 = 900 > 800) -> refused atomically; first's reservation remains intact.
	if _, err := admitWithBound("budget-over-2", 200); err == nil {
		t.Fatalf("expected 429 on second attempt exceeding scoped daily cap")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != http.StatusTooManyRequests || refusal.Code != "code_token_budget_exhausted" {
		t.Fatalf("second over cap err = %v, want 429 code_token_budget_exhausted", err)
	}

	// 4. Abort an attempt across all 4 windows and verify reserved returns to 0 and measured stays 0.
	if err := journey.store.Abort(t.Context(), first.Attempt.ID); err != nil {
		t.Fatalf("abort first: %v", err)
	}
	var sumReserved, sumMeasured int64
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(sum(reserved),0), COALESCE(sum(measured),0) FROM olp.code_token_windows WHERE budget_id IN ($1,$2)`, projBudget, scopedBudget).Scan(&sumReserved, &sumMeasured); err != nil {
		t.Fatal(err)
	}
	if sumReserved != 0 || sumMeasured != 0 {
		t.Fatalf("after abort: reserved=%d measured=%d, want 0, 0", sumReserved, sumMeasured)
	}
	// Idempotent abort succeeds.
	if err := journey.store.Abort(t.Context(), first.Attempt.ID); err != nil {
		t.Fatalf("idempotent abort: %v", err)
	}

	// 5. Admit 250 tokens, settle with 180 tokens, verify reserved=0 and measured=180 on all 4 windows.
	second, err := admitWithBound("budget-settle-2", 250)
	if err != nil {
		t.Fatalf("admit 250: %v", err)
	}
	if err := journey.store.Settle(t.Context(), second.Attempt.ID, code.Usage{Total: new(int64(180))}); err != nil {
		t.Fatalf("settle 180: %v", err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(sum(reserved),0), COALESCE(sum(measured),0) FROM olp.code_token_windows WHERE budget_id IN ($1,$2)`, projBudget, scopedBudget).Scan(&sumReserved, &sumMeasured); err != nil {
		t.Fatal(err)
	}
	if sumReserved != 0 || sumMeasured != 4*180 {
		t.Fatalf("after settle 180 across 4 windows: reserved=%d measured=%d, want 0, %d", sumReserved, sumMeasured, 4*180)
	}
	// Idempotent settle succeeds; conflicting settle returns 409.
	if err := journey.store.Settle(t.Context(), second.Attempt.ID, code.Usage{Total: new(int64(180))}); err != nil {
		t.Fatalf("idempotent settle: %v", err)
	}
	if err := journey.store.Settle(t.Context(), second.Attempt.ID, code.Usage{Total: new(int64(181))}); err == nil {
		t.Fatalf("expected 409 code_settlement_conflict")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != http.StatusConflict || refusal.Code != "code_settlement_conflict" {
		t.Fatalf("conflict settle err = %v, want 409 code_settlement_conflict", err)
	}

	// 6. Unbounded in-flight attempt (reserved_tokens = 0) blocks new reservations until settled.
	unboundedID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens)
		VALUES($1,$2,$3,$4,$5,$6,$7,'responses','model','prepared',0)`,
		unboundedID, journey.route.ProjectID, journey.route.ID, journey.route.RevisionID, journey.key, second.Binding.ID, second.Account.ID)
	if _, err := admitWithBound("blocked-by-unbounded", 10); err == nil {
		t.Fatalf("expected 429 while unbounded in-flight attempt exists")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != http.StatusTooManyRequests || refusal.Code != "code_token_budget_exhausted" {
		t.Fatalf("unbounded block err = %v, want 429 code_token_budget_exhausted", err)
	}
	if err := journey.store.Settle(t.Context(), unboundedID, code.Usage{Total: new(int64(10))}); err != nil {
		t.Fatalf("settle unbounded: %v", err)
	}

	// 7. bound_violation transition blocks subsequent reservations in the window.
	third, err := admitWithBound("bound-violation-trigger", 50)
	if err != nil {
		t.Fatalf("admit 50: %v", err)
	}
	if err := journey.store.Settle(t.Context(), third.Attempt.ID, code.Usage{Total: new(int64(75))}); err != nil {
		t.Fatalf("settle bound violation: %v", err)
	}
	var thirdState string
	if err := pool.QueryRow(t.Context(), `SELECT state FROM olp.code_attempts WHERE id=$1`, third.Attempt.ID).Scan(&thirdState); err != nil {
		t.Fatal(err)
	}
	if thirdState != "bound_violation" {
		t.Fatalf("attempt state = %q, want bound_violation", thirdState)
	}
	if _, err := admitWithBound("blocked-by-violation", 10); err == nil {
		t.Fatalf("expected 429 after bound_violation in current window")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != http.StatusTooManyRequests || refusal.Code != "code_token_budget_exhausted" {
		t.Fatalf("bound_violation block err = %v, want 429 code_token_budget_exhausted", err)
	}

	// 8. Monthly cap accounts for earlier-in-month attempts while daily cap excludes them,
	// and disabled budgets are ignored.
	mustExec(t, pool, `UPDATE olp.code_token_budgets SET enabled=false WHERE id IN ($1,$2)`, projBudget, scopedBudget)
	// Clear prior bound_violation attempt state so we can test monthly vs daily isolation cleanly.
	mustExec(t, pool, `UPDATE olp.code_attempts SET state='settled' WHERE id=$1`, third.Attempt.ID)

	// On the 1st of a UTC month, month start equals day start, so the 5000-token attempt
	// inserted at month start is also counted in today's daily window (total 5565).
	// Use a 5000 daily cap on days 2..31 to prove daily excludes the month-start attempt,
	// and a 6000 daily cap on the 1st so the 100-token admission under the 6000 monthly cap
	// is not blocked by the daily cap.
	var isFirstOfMonth bool
	if err := pool.QueryRow(t.Context(), `SELECT date_trunc('day',now() AT TIME ZONE 'UTC') = date_trunc('month',now() AT TIME ZONE 'UTC')`).Scan(&isFirstOfMonth); err != nil {
		t.Fatal(err)
	}
	dailyCap := int64(5000)
	if isFirstOfMonth {
		dailyCap = 6000
	}

	// Disabled budgets do not block even an unbounded admission.
	monthlyBudget := insertTokenBudget(t, pool, journey.route.ProjectID, userID, nil, nil, new(dailyCap), new(int64(6000)), true)
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, nil, nil, new(int64(1)), new(int64(1)), false)

	// Insert a historical attempt from the previous month (should be ignored by both day and month).
	mustExec(t, pool, `INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens,reported_tokens,created_at,finished_at)
		VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,'responses','model','settled',50000,50000,
			date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - interval '5 days',
			date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - interval '5 days' + interval '1 second')`,
		journey.route.ProjectID, journey.route.ID, journey.route.RevisionID, journey.key, second.Binding.ID, second.Account.ID)

	// Insert an attempt at month start (included in month cap, excluded from day cap when today != 1st).
	mustExec(t, pool, `INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens,reported_tokens,created_at,finished_at)
		VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,'responses','model','settled',5000,5000,
			date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
			date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' + interval '1 second')`,
		journey.route.ProjectID, journey.route.ID, journey.route.RevisionID, journey.key, second.Binding.ID, second.Account.ID)

	// Current month total is 300 + 180 + 10 + 75 + 5000 = 5565. Requesting 500 exceeds 6000 monthly cap
	// even though daily cap (5000) has plenty of headroom.
	if _, err := admitWithBound("monthly-cap-over", 500); err == nil {
		t.Fatalf("expected 429 when monthly cap is exhausted")
	} else if refusal, ok := errors.AsType[*code.Refusal](err); !ok || refusal.Status != http.StatusTooManyRequests || refusal.Code != "code_token_budget_exhausted" {
		t.Fatalf("monthly over cap err = %v, want 429 code_token_budget_exhausted", err)
	}

	// Requesting 100 fits under both daily and monthly caps.
	fourth, err := admitWithBound("monthly-cap-ok", 100)
	if err != nil {
		t.Fatalf("admit 100 under monthly cap: %v", err)
	}
	// Corrupt window reserved below reservation tokens -> settle must fail with missing reservation error.
	mustExec(t, pool, `UPDATE olp.code_token_windows SET reserved=0 WHERE budget_id=$1`, monthlyBudget)
	if err := journey.store.Settle(t.Context(), fourth.Attempt.ID, code.Usage{Total: new(int64(50))}); err == nil || !strings.Contains(err.Error(), "code token reservation missing") {
		t.Fatalf("corrupted reservation settle err = %v, want code token reservation missing", err)
	}
}

func TestCodeTokenBudgetsConstantQueryCount(t *testing.T) {
	t.Parallel()
	pool, dsn := harness.Database(t)
	journey := seedCooldownJourney(t, pool)

	var userID string
	if err := pool.QueryRow(t.Context(), `SELECT created_by::text FROM olp.projects WHERE id=$1`, journey.route.ProjectID).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	tracer := &budgetSQLTracer{}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = tracer
	tracedPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tracedPool.Close()
	tracedStore := sessions.New(tracedPool)

	countBudgetQueries := func(queries []string) (reserveQueries, settleWindowQueries int) {
		for _, q := range queries {
			if strings.Contains(q, "olp.code_token_budgets") ||
				strings.Contains(q, "WITH attempts AS MATERIALIZED") ||
				strings.Contains(q, "olp.code_token_reservations") && strings.Contains(q, "INSERT INTO olp.code_token_windows") {
				reserveQueries++
			}
			if strings.Contains(q, "UPDATE olp.code_token_windows") && strings.Contains(q, "olp.code_token_reservations") {
				settleWindowQueries++
			}
		}
		return reserveQueries, settleWindowQueries
	}

	// Start with 1 active window (1 budget, daily only).
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, nil, nil, new(int64(100000)), nil, true)

	runCycle := func(conv string) (reserveQ, settleWinQ int) {
		t.Helper()
		in := journey.admission("model", conv)
		in.Bound = &code.TokenBound{Tokens: 100, Evidence: "max_output_tokens"}
		var permit sessions.Permit
		admitQueries := tracer.record(func() {
			var admitErr error
			permit, admitErr = tracedStore.Admit(t.Context(), in)
			if admitErr != nil {
				t.Fatalf("admit %s: %v", conv, admitErr)
			}
		})
		settleQueries := tracer.record(func() {
			if settleErr := tracedStore.Settle(t.Context(), permit.Attempt.ID, code.Usage{Total: new(int64(50))}); settleErr != nil {
				t.Fatalf("settle %s: %v", conv, settleErr)
			}
		})
		rQ, _ := countBudgetQueries(admitQueries)
		_, sQ := countBudgetQueries(settleQueries)
		return rQ, sQ
	}

	r1, s1 := runCycle("query-count-1w")
	if r1 != 3 || s1 != 1 {
		t.Fatalf("1 window: reserveQueries=%d (want <=3, exact 3), settleWindowQueries=%d (want 1)", r1, s1)
	}

	// Add 3 more matching budgets with both daily and monthly caps (total 7 active windows).
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, &journey.route.ID, nil, new(int64(100000)), new(int64(1000000)), true)
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, nil, &journey.key, new(int64(100000)), new(int64(1000000)), true)
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, &journey.route.ID, &journey.key, new(int64(100000)), new(int64(1000000)), true)

	r7, s7 := runCycle("query-count-7w")
	if r7 != 3 || s7 != 1 {
		t.Fatalf("7 windows: reserveQueries=%d (want 3), settleWindowQueries=%d (want 1)", r7, s7)
	}
}

func TestCodeTokenBudgetsConcurrentAdmissions(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	journey := seedCooldownJourney(t, pool)

	var userID string
	if err := pool.QueryRow(t.Context(), `SELECT created_by::text FROM olp.projects WHERE id=$1`, journey.route.ProjectID).Scan(&userID); err != nil {
		t.Fatal(err)
	}

	// Cap at 500 daily / 500 monthly across two budgets; each request reserves 100 tokens -> at most 5 succeed.
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, nil, nil, new(int64(500)), new(int64(500)), true)
	insertTokenBudget(t, pool, journey.route.ProjectID, userID, &journey.route.ID, &journey.key, new(int64(500)), new(int64(500)), true)

	const workers = 12
	var admitted atomic.Int64
	var refused atomic.Int64
	var unexpectedErr atomic.Value
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			in := journey.admission("model", fmt.Sprintf("concurrent-%d", idx))
			in.Bound = &code.TokenBound{Tokens: 100, Evidence: "max_output_tokens"}
			permit, err := journey.store.Admit(t.Context(), in)
			if err != nil {
				if refusal, ok := errors.AsType[*code.Refusal](err); ok && refusal.Status == http.StatusTooManyRequests && refusal.Code == "code_token_budget_exhausted" {
					refused.Add(1)
					return
				}
				unexpectedErr.CompareAndSwap(nil, err)
				return
			}
			admitted.Add(1)
			if err := journey.store.Settle(t.Context(), permit.Attempt.ID, code.Usage{Total: new(int64(100))}); err != nil {
				unexpectedErr.CompareAndSwap(nil, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if err := unexpectedErr.Load(); err != nil {
		t.Fatalf("unexpected concurrent error: %v", err)
	}
	if admitted.Load() != 5 || refused.Load() != workers-5 {
		t.Fatalf("admitted=%d refused=%d, want admitted=5 refused=%d", admitted.Load(), refused.Load(), workers-5)
	}
}

func BenchmarkCodeTokenBudgetsReserveAndSettle(b *testing.B) {
	setup := func(b *testing.B, dropIndexes bool) (*pgxpool.Pool, *sessions.Store, sessions.Admission, string, string) {
		b.Helper()
		pool, _ := harness.Database(b)
		ctx := b.Context()
		userID := uuid.NewString()
		projectID := uuid.NewString()
		providerID := uuid.NewString()
		credID := uuid.NewString()
		accountID := uuid.NewString()
		keyID := uuid.NewString()
		poolID := uuid.NewString()
		routeID := uuid.NewString()
		revID := uuid.NewString()

		exec := func(sql string, args ...any) {
			b.Helper()
			if _, err := pool.Exec(ctx, sql, args...); err != nil {
				b.Fatalf("%s: %v", sql, err)
			}
		}

		route := code.Route{
			ID: routeID, ProjectID: projectID, Slug: "bench-route", PoolID: poolID,
			Models: []string{"model"}, Enabled: true, RevisionID: revID, Revision: 1, ETag: uuid.NewString(),
		}
		connections := `{"` + providerID + `":{"kind":"plugin","auth_mode":"grant","profile_id":"codex-subscription","profile_revision":"` + strings.Repeat("0", 64) + `"}}`
		exec(`INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1,'bench@example.invalid','Bench','owner',$2)`, userID, uuid.NewString())
		exec(`INSERT INTO olp.projects(id,name,etag,created_by) VALUES($1,'bench-project',$2,$3)`, projectID, uuid.NewString(), userID)
		exec(`INSERT INTO olp.providers(id,project_id,name,kind,state,configuration,etag,slots_etag,created_by) VALUES($1,$2,'bench','plugin','active','{}',$3,$4,$5)`, providerID, projectID, uuid.NewString(), uuid.NewString(), userID)
		exec(`INSERT INTO olp.provider_credentials(id,provider_id,version,principal,plugin_digest,grant_facts,profile_id) VALUES($1,$2,1,'bench-principal',repeat('0',64),'{}','codex-subscription')`, credID, providerID)
		exec(`INSERT INTO olp.provider_grants(credential_id) VALUES($1)`, credID)
		exec(`INSERT INTO olp.code_accounts(id,project_id,provider_id,credential_id,principal,name,models,etag,created_by) VALUES($1,$2,$3,$4,'bench-principal','bench','["model"]',$5,$6)`, accountID, projectID, providerID, credID, uuid.NewString(), userID)
		exec(`INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id) VALUES($1,'bench-lookup','\x00','bench',$2,'{"scopes":["inference"]}',$3,$4)`, keyID, userID, uuid.NewString(), projectID)
		exec(`INSERT INTO olp.code_pools(id,project_id,name,kind,etag,created_by) VALUES($1,$2,'bench-pool','shared',$3,$4)`, poolID, projectID, uuid.NewString(), userID)
		exec(`INSERT INTO olp.code_pool_accounts(pool_id,account_id,weight) VALUES($1,$2,1)`, poolID, accountID)
		exec(`INSERT INTO olp.code_pool_keys(pool_id,api_key_id) VALUES($1,$2)`, poolID, keyID)
		exec(`INSERT INTO olp.code_routes(id,project_id,slug,draft,etag,created_by) VALUES($1,$2,$3,'{}',$4,$5)`, routeID, projectID, route.Slug, uuid.NewString(), userID)
		routeDoc, err := json.Marshal(route)
		if err != nil {
			b.Fatal(err)
		}
		exec(`INSERT INTO olp.code_route_revisions(id,route_id,revision,document,connections,created_by) VALUES($1,$2,1,$3,$4,$5)`, revID, routeID, string(routeDoc), connections, userID)
		exec(`UPDATE olp.code_routes SET latest_revision_id=$2 WHERE id=$1`, routeID, revID)

		// Create 4 overlapping budgets with both daily and monthly caps (8 active windows).
		capDay := int64(10_000_000_000)
		capMonth := int64(100_000_000_000)
		for _, scope := range []struct{ r, k *string }{
			{nil, nil},
			{&routeID, nil},
			{nil, &keyID},
			{&routeID, &keyID},
		} {
			exec(`INSERT INTO olp.code_token_budgets(id,project_id,route_id,api_key_id,daily_tokens,monthly_tokens,enabled,etag,created_by)
				VALUES($1,$2,$3,$4,$5,$6,true,$7,$8)`,
				uuid.NewString(), projectID, scope.r, scope.k, capDay, capMonth, uuid.NewString(), userID)
		}

		store := sessions.New(pool)
		admission := sessions.Admission{
			Route:     route,
			APIKeyID:  keyID,
			Operation: code.Operation{Name: "responses", Model: "model", Identity: code.Identity{Conversation: "bench-conv"}},
			Providers: []string{providerID},
			Bound:     &code.TokenBound{Tokens: 100, Evidence: "max_output_tokens"},
		}
		seedPermit, err := store.Admit(ctx, admission)
		if err != nil {
			b.Fatal(err)
		}
		if err := store.Settle(ctx, seedPermit.Attempt.ID, code.Usage{Total: new(int64(50))}); err != nil {
			b.Fatal(err)
		}

		// Seed 20,000 historical prior-month attempts.
		exec(`INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens,reported_tokens,created_at,finished_at)
			SELECT gen_random_uuid(),$1,$2,$3,$4,$5,$6,'responses','model','settled',100,80,
				date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - ((g % 180 + 1) * interval '1 day'),
				date_trunc('month',now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - ((g % 180 + 1) * interval '1 day') + interval '1 second'
			FROM generate_series(1,20000) AS g`,
			projectID, routeID, revID, keyID, seedPermit.Binding.ID, seedPermit.Account.ID)

		if dropIndexes {
			exec(`DROP INDEX olp.code_attempts_project_created`)
			exec(`DROP INDEX olp.code_token_budgets_project_enabled`)
		}
		exec(`VACUUM ANALYZE olp.code_attempts`)
		exec(`VACUUM ANALYZE olp.code_token_budgets`)
		return pool, store, admission, seedPermit.Binding.ID, seedPermit.Account.ID
	}

	// Baseline simulates the pre-optimization per-window SQL loop without the new indexes.
	baselineCycle := func(ctx context.Context, pool *pgxpool.Pool, adm sessions.Admission, bindingID, accountID string) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		attemptID := uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens)
			VALUES($1,$2,$3,$4,$5,$6,$7,'responses','model','prepared',100)`,
			attemptID, adm.Route.ProjectID, adm.Route.ID, adm.Route.RevisionID, adm.APIKeyID, bindingID, accountID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id::text,daily_tokens,monthly_tokens,route_id::text,api_key_id::text FROM olp.code_token_budgets
			WHERE enabled AND project_id=$1 AND (route_id IS NULL OR route_id=$2) AND (api_key_id IS NULL OR api_key_id=$3)
			ORDER BY id FOR UPDATE`, adm.Route.ProjectID, adm.Route.ID, adm.APIKeyID)
		if err != nil {
			return err
		}
		type bRow struct {
			id         string
			day, month *int64
			route, key *string
		}
		var budgets []bRow
		for rows.Next() {
			var br bRow
			if err := rows.Scan(&br.id, &br.day, &br.month, &br.route, &br.key); err != nil {
				rows.Close()
				return err
			}
			budgets = append(budgets, br)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, br := range budgets {
			for _, w := range []struct {
				p string
				m *int64
			}{{"day", br.day}, {"month", br.month}} {
				if w.m == nil {
					continue
				}
				var start time.Time
				if err := tx.QueryRow(ctx, `SELECT date_trunc($1,now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, w.p).Scan(&start); err != nil {
					return err
				}
				var avail bool
				if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(CASE WHEN state IN ('prepared','uncertain') THEN reserved_tokens ELSE COALESCE(reported_tokens,0) END),0)<=$6::bigint-$7::bigint
					AND NOT COALESCE(bool_or(state IN ('prepared','uncertain') AND reserved_tokens=0),false)
					AND NOT COALESCE(bool_or(state='bound_violation'),false)
					FROM olp.code_attempts WHERE project_id=$1 AND ($2::uuid IS NULL OR route_id=$2) AND ($3::uuid IS NULL OR api_key_id=$3)
					AND created_at >= $4 AND id<>$5`, adm.Route.ProjectID, br.route, br.key, start, attemptID, *w.m, int64(100)).Scan(&avail); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO olp.code_token_windows(budget_id,period,starts_at) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, br.id, w.p, start); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE olp.code_token_windows SET reserved=reserved+$4 WHERE budget_id=$1 AND period=$2 AND starts_at=$3 AND measured+reserved <= $5::bigint-$4::bigint`, br.id, w.p, start, int64(100), *w.m); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO olp.code_token_reservations(attempt_id,budget_id,period,starts_at,tokens) VALUES($1,$2,$3,$4,$5)`, attemptID, br.id, w.p, start, int64(100)); err != nil {
					return err
				}
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		stx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = stx.Rollback(ctx) }()
		resRows, err := stx.Query(ctx, `SELECT budget_id::text,period,starts_at,tokens FROM olp.code_token_reservations WHERE attempt_id=$1 ORDER BY budget_id,period`, attemptID)
		if err != nil {
			return err
		}
		type ch struct {
			b, p string
			s    time.Time
			tok  int64
		}
		var charges []ch
		for resRows.Next() {
			var c ch
			if err := resRows.Scan(&c.b, &c.p, &c.s, &c.tok); err != nil {
				resRows.Close()
				return err
			}
			charges = append(charges, c)
		}
		resRows.Close()
		if err := resRows.Err(); err != nil {
			return err
		}
		for _, c := range charges {
			if _, err := stx.Exec(ctx, `UPDATE olp.code_token_windows SET reserved=reserved-$4,measured=measured+$5 WHERE budget_id=$1 AND period=$2 AND starts_at=$3 AND reserved >= $4`, c.b, c.p, c.s, c.tok, int64(50)); err != nil {
				return err
			}
		}
		if _, err := stx.Exec(ctx, `UPDATE olp.code_attempts SET state='settled',reported_tokens=50,finished_at=now() WHERE id=$1`, attemptID); err != nil {
			return err
		}
		return stx.Commit(ctx)
	}

	b.Run("Baseline_8Windows_20kHistory", func(b *testing.B) {
		pool, _, adm, bindingID, accountID := setup(b, true)
		b.ResetTimer()
		for b.Loop() {
			if err := baselineCycle(b.Context(), pool, adm, bindingID, accountID); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Optimized_8Windows_20kHistory", func(b *testing.B) {
		_, store, adm, _, _ := setup(b, false)
		b.ResetTimer()
		for b.Loop() {
			permit, err := store.Admit(b.Context(), adm)
			if err != nil {
				b.Fatal(err)
			}
			if err := store.Settle(b.Context(), permit.Attempt.ID, code.Usage{Total: new(int64(50))}); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Baseline_Concurrent_8Windows_20kHistory", func(b *testing.B) {
		pool, _, adm, bindingID, accountID := setup(b, true)
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := baselineCycle(b.Context(), pool, adm, bindingID, accountID); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	b.Run("Optimized_Concurrent_8Windows_20kHistory", func(b *testing.B) {
		_, store, adm, _, _ := setup(b, false)
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				permit, err := store.Admit(b.Context(), adm)
				if err != nil {
					b.Fatal(err)
				}
				if err := store.Settle(b.Context(), permit.Attempt.ID, code.Usage{Total: new(int64(50))}); err != nil {
					b.Fatal(err)
				}
			}
		})
	})
}
