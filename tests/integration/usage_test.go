//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/measurements"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/internal/usage/retention"
	"github.com/tyk-swe/olp/internal/usage/signals"
	"github.com/tyk-swe/olp/tests/harness"
	"github.com/tyk-swe/olp/tests/harness/vendor"
)

func TestRegionalMetadataCompleteness(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	now := time.Now().UTC()
	stranded := now.Add(-2 * time.Minute)
	checkpoint := func(region string, lag int64, oldest *time.Time, checkedAt time.Time) {
		t.Helper()
		if err := completeness.ReportConsumerHealth(ctx, pool, region, 0, lag, nil, oldest, checkedAt); err != nil {
			t.Fatal(err)
		}
	}
	requireBlocked := func() {
		t.Helper()
		if err := completeness.CheckBudgetAccounting(ctx, pool, nil); !errors.Is(err, completeness.ErrIncompleteBudgetAccounting) {
			t.Fatalf("budget accounting accepted an incomplete region: %v", err)
		}
	}
	checkpoint("east", 0, nil, now)
	epoch := completeness.Snapshot{ProcessEpoch: uuid.NewString(), StartedAt: now, Region: "west"}
	if _, err := completeness.CheckpointEpoch(ctx, pool, "west-gateway", epoch, false); err != nil {
		t.Fatal(err)
	}
	requireBlocked()
	checkpoint("west", 4, &stranded, now)
	checkpoint("east", 0, nil, time.Now())
	requireBlocked()
	status, err := completeness.ReadConsumerStatus(ctx, pool, time.Now())
	if err != nil || status.State != completeness.ConsumerBacklogged || status.LagEvents != 4 {
		t.Fatalf("consumer status masked an independent backlog: %+v, %v", status, err)
	}
	checkpoint("west", 0, nil, time.Now())
	if err := completeness.CheckBudgetAccounting(ctx, pool, nil); err != nil {
		t.Fatalf("budget accounting remained blocked after both regions drained: %v", err)
	}
	closed := completeness.Snapshot{ProcessEpoch: epoch.ProcessEpoch, StartedAt: epoch.StartedAt, Region: "west", Accepted: 1, Persisted: 1, Closed: true}
	if _, err := completeness.CheckpointEpoch(ctx, pool, "west-gateway", closed, true); err != nil {
		t.Fatal(err)
	}
	requireBlocked()
	checkpoint("west", 0, nil, time.Now())
	if err := completeness.CheckBudgetAccounting(ctx, pool, nil); err != nil {
		t.Fatalf("budget accounting remained blocked after the final regional checkpoint: %v", err)
	}
}

func TestAcknowledgedLossStillBlocksCostAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	actor, _ := keyOwner(t, pool)
	epoch := completeness.Snapshot{ProcessEpoch: uuid.NewString(), Region: "east", StartedAt: time.Now().UTC()}
	if _, err := completeness.CheckpointEpoch(ctx, pool, "gateway", epoch, false); err != nil {
		t.Fatal(err)
	}
	previous := epoch.ProcessEpoch
	epoch.ProcessEpoch = uuid.NewString()
	if _, err := completeness.CheckpointEpoch(ctx, pool, "gateway", epoch, false); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if ack, err := completeness.AcknowledgeGatewayEpoch(ctx, tx, previous, actor); err != nil || ack == nil {
		t.Fatalf("acknowledge: %v, %v", ack, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := completeness.ReportConsumerHealth(ctx, pool, "east", 0, 0, nil, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	h, err := completeness.ReadBudgetHealth(ctx, pool, nil)
	if err != nil || h.Status != "accounting_gap" || h.Window == nil || h.Until == nil || !h.Until.After(time.Now()) {
		t.Fatalf("accounting diagnostic: %+v, %v", h, err)
	}
	if !errors.Is(completeness.CheckBudgetAccounting(ctx, pool, nil), completeness.ErrIncompleteBudgetAccounting) {
		t.Fatal("acknowledgement restored missing evidence")
	}
}

func TestWorkflowAttemptBalances(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	g, _ := newToolGateway(t, fixture, &toolModel{turns: map[string]int{}}, false)
	key := g.runtime.keys["owner"].ID
	account := limits.KeyRouteBudgetID(key, g.plan.slug)
	mustExec(t, pool, `INSERT INTO olp.aggregate_budget_accounts(id,api_key_id,route_slug) VALUES($1,$2,$3)`, account, key, g.plan.slug)

	g.send(t, "POST", "/v1/chat/completions", map[string]string{"Authorization": "Bearer owner", "Content-Type": "application/json"},
		`{"model":"tools","messages":[{"role":"user","content":"lookup"}]}`, http.StatusOK)

	var balanced bool
	err := pool.QueryRow(t.Context(), `WITH facts AS (
		SELECT count(*) AS attempts, count(DISTINCT event_id) AS events, sum(estimated_cost) AS cost, sum(charge) AS charge
		FROM olp.attempt_usage_facts WHERE api_key_id=$1
	), key_balance AS (
		SELECT sum(accrued) AS accrued, sum(charged) AS charged
		FROM olp.api_key_cost_windows WHERE api_key_id=$1 AND window_kind='day'
	), route_balance AS (
		SELECT sum(accrued) AS accrued, sum(charged) AS charged
		FROM olp.aggregate_cost_windows WHERE account_id=$2 AND window_kind='day'
	) SELECT attempts=2 AND events=1 AND cost>0 AND charge>0
		AND k.accrued=cost AND k.charged=charge AND a.accrued=cost AND a.charged=charge
		FROM facts, key_balance k, route_balance a`, key, account).Scan(&balanced)
	if err != nil || !balanced {
		t.Fatalf("workflow key and route balances do not match both attempts: %v", err)
	}
}

func TestConcurrentUsageRedelivery(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	for _, tc := range []struct {
		name   string
		finish func(pgx.Tx, context.Context) error
		want   ingest.PersistOutcome
	}{
		{"commit", pgx.Tx.Commit, ingest.PersistOutcomeDuplicate},
		{"rollback", pgx.Tx.Rollback, ingest.PersistOutcomePersisted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			event := fixture.event(fixture.attempt(1))
			event.APIKeyID = uuid.NewString()
			fixture.addKey(t, event.APIKeyID)
			record, err := usage.NewAccountingEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if result, err := ingest.PersistEventTx(ctx, tx, record); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
				t.Fatalf("initial delivery outcome=%v error=%v", result.Outcome, err)
			}
			type delivery struct {
				outcome ingest.PersistOutcome
				err     error
			}
			done := make(chan delivery, 1)
			go func() {
				defer close(done)
				result, err := ingest.PersistEvent(ctx, pool, record)
				done <- delivery{result.Outcome, err}
			}()
			t.Cleanup(func() { <-done })
			waitForWriters(t, pool, tx, 1)
			if err := tc.finish(tx, ctx); err != nil {
				t.Fatal(err)
			}
			if got := <-done; got.err != nil || got.outcome != tc.want {
				t.Fatalf("redelivery outcome=%v error=%v, want %v", got.outcome, got.err, tc.want)
			}
			requireUsageTotals(t, fixture, event.APIKeyID, 1, 1)
		})
	}
}

func requireUsageTotals(t *testing.T, fixture usageFixture, key string, wantRequests, wantAttempts int) {
	t.Helper()
	summary, err := reports.ReadSummary(t.Context(), fixture.pool, reports.Filters{
		Start: fixture.observedAt.Add(-time.Minute), End: fixture.observedAt.Add(time.Minute),
		APIKey: &key, Projects: reports.AllProjects(),
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if summary.RequestCount != int64(wantRequests) || summary.InputTokens != strconv.Itoa(wantRequests*vendor.InputTokens) ||
		summary.OutputTokens != strconv.Itoa(wantRequests*vendor.OutputTokens) {
		t.Fatalf("usage for %d successful calls: %+v", wantRequests, summary.Totals)
	}
	var requests, attempts, facts int
	var balanced bool
	err = fixture.pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM olp.requests WHERE api_key_id=$1),
		(SELECT count(*) FROM olp.attempts a JOIN olp.requests r ON r.id=a.request_id WHERE r.api_key_id=$1),
		count(*), sum(estimated_cost)>0 AND sum(estimated_cost)=$2::numeric AND sum(estimated_cost)=
			(SELECT accrued FROM olp.api_key_cost_windows WHERE api_key_id=$1 AND window_kind='day')
		FROM olp.attempt_usage_facts WHERE api_key_id=$1`, key, summary.EstimatedCost).
		Scan(&requests, &attempts, &facts, &balanced)
	if err != nil || requests != wantRequests || attempts != wantAttempts || facts != wantAttempts || !balanced {
		t.Fatalf("requests=%d attempts=%d facts=%d balanced=%v error=%v", requests, attempts, facts, balanced, err)
	}
}

func TestConsumerSettlesAroundBlockedReceipt(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	failed, succeeded := fixture.attempt(1), fixture.attempt(2)
	failureStatus := http.StatusServiceUnavailable
	failed.StatusCode, failed.Committed = &failureStatus, false
	failed.Usage = &usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete}
	first := fixture.event(failed, succeeded)
	second := fixture.event(fixture.attempt(1))
	firstPayload, err := usage.Encode(first)
	if err != nil {
		t.Fatal(err)
	}
	secondPayload, err := usage.Encode(second)
	if err != nil {
		t.Fatal(err)
	}
	thirdPayload, err := usage.Encode(fixture.event(fixture.attempt(1)))
	if err != nil {
		t.Fatal(err)
	}
	client := harness.Valkey(t)
	stream := "service:usage:" + uuid.NewString()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := client.Do(ctx, "DEL", stream); err != nil {
			t.Errorf("delete usage stream: %v", err)
		}
	})
	for _, payload := range [][]byte{firstPayload, secondPayload, thirdPayload, firstPayload} {
		if _, err := client.Do(t.Context(), "XADD", stream, "*", "event", string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	barrier, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = barrier.Rollback(context.Background()) }()
	digest := sha256.Sum256(secondPayload)
	if _, err := barrier.Exec(t.Context(), `INSERT INTO olp.request_metadata_event_receipts
		(event_id,request_id,event_sha256,status,observed_at) VALUES($1,$2,$3,'pending',$4)`, second.EventID, second.RequestID, digest[:], second.ObservedAt); err != nil {
		t.Fatal(err)
	}
	consumerContext, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- (ingest.Consumer{Pool: pool, Client: client, Stream: stream, Name: "service-consumer", Region: "service-region", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Run(consumerContext)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("consumer: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("consumer did not stop")
		}
	})
	harness.Eventually(t, "consumer reaching the blocked event", 5*time.Second, func() (bool, string) {
		var blocked bool
		err := pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
			WHERE $1::integer=ANY(pg_blocking_pids(pid)))`, int32(barrier.Conn().PgConn().PID())).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked, "consumer has not reached the receipt barrier"
	})
	// The first event and its duplicate, and the distinct event behind the
	// locked receipt, must all settle independently while the lock is held.
	harness.Eventually(t, "only blocked event remains pending", 5*time.Second, func() (bool, string) {
		length, err := client.Do(t.Context(), "XLEN", stream)
		return err == nil && length == int64(1), fmt.Sprintf("length=%v error=%v", length, err)
	})
	var settled bool
	if err := pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM olp.request_metadata_event_receipts r
		WHERE r.event_id=$1 AND r.status='fact_persisted'
		AND (SELECT count(*) FROM olp.attempt_usage_facts WHERE event_id=r.event_id)=2
		AND EXISTS(SELECT 1 FROM olp.attempt_usage_facts WHERE event_id=r.event_id AND attempt_id=$3 AND charge_status='not_billable')
		AND EXISTS(SELECT 1 FROM olp.api_key_cost_windows w WHERE w.api_key_id=$2 AND w.window_kind='day'
		AND w.accrued=(SELECT coalesce(sum(estimated_cost),0) FROM olp.attempt_usage_facts WHERE api_key_id=$2)))`, first.EventID, first.APIKeyID, failed.ID).Scan(&settled); err != nil || !settled {
		t.Fatalf("independent event did not commit while receipt was blocked: settled=%v error=%v", settled, err)
	}
	if err := barrier.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	harness.Eventually(t, "all events acknowledged", 5*time.Second, func() (bool, string) {
		length, err := client.Do(t.Context(), "XLEN", stream)
		return err == nil && length == int64(0), fmt.Sprintf("length=%v error=%v", length, err)
	})
	if _, err := client.Do(t.Context(), "XADD", stream, "*", "event", string(firstPayload)); err != nil {
		t.Fatal(err)
	}
	harness.Eventually(t, "replayed event acknowledged", 5*time.Second, func() (bool, string) {
		length, err := client.Do(t.Context(), "XLEN", stream)
		return err == nil && length == int64(0), fmt.Sprintf("length=%v error=%v", length, err)
	})
	requireUsageTotals(t, fixture, first.APIKeyID, 3, 4)
}

func TestCleanupPreservesRetainedAndActiveEvidence(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	t.Run("anchor retention", func(t *testing.T) { testAnchorRetention(t, fixture) })
	t.Run("expiring records skip locked rows", func(t *testing.T) { testExpiringRecordsSkipLockedRows(t, fixture) })
	t.Run("identity expiry", func(t *testing.T) { testIdentityExpiry(t, fixture) })
	t.Run("expired identity and grant records", func(t *testing.T) { testExpiredIdentityAndGrantRecords(t, fixture) })
	t.Run("expired secrets and audit", func(t *testing.T) { testExpiredSecretsAndAudit(t, fixture) })
	t.Run("workflow recovery", func(t *testing.T) { testWorkflowRecovery(t, fixture) })
	t.Run("retained settlement failure", func(t *testing.T) { testRetainedSettlementPollFailure(t, fixture) })
	t.Run("session admission after usage retention", func(t *testing.T) { testSessionAdmissionAfterUsageRetention(t, fixture) })
}

func testSessionAdmissionAfterUsageRetention(t *testing.T, fixture usageFixture) {
	t.Helper()
	store := debits.NewStore(fixture.pool)
	session := func(complete bool) (string, usage.AccountingEvent) {
		key, dispatch := uuid.NewString(), uuid.NewString()
		if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.api_keys (id,lookup_id,digest,name,created_by,policy,etag,project_id)
			VALUES ($1::uuid,$1::text,decode(repeat('00',32),'hex'),'Session fixture',$2,'{}',$1::uuid,$3)`, key, fixture.ownerID, fixture.projectID); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.execution_debits(id,api_key_id,project_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,state,prepared_until,dispatched_at)
			VALUES($1,$2,$3,'api',jsonb_build_object('release_id',$4::text,'revision_id',''),decode(repeat('00',32),'hex'),gen_random_uuid(),'USD',1,1,'dispatched',now(),now())`, dispatch, key, fixture.projectID, fixture.generationID); err != nil {
			t.Fatal(err)
		}
		attempt := fixture.attempt(1)
		attempt.UpstreamModel = "unpriced-session-model"
		attempt.Usage.Evidence = usage.EvidenceFrom(attempt.Usage.Evidence.Observed(), complete, false)
		attempt.Execution = &usage.ExecutionReference{DispatchID: dispatch}
		event := fixture.event(attempt)
		event.APIKeyID, event.UsageComplete = key, complete
		accepted, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if result, err := ingest.PersistEvent(t.Context(), fixture.pool, accepted); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
			t.Fatalf("persist session: outcome=%v error=%v", result.Outcome, err)
		}
		return key, accepted
	}
	cleanKey, clean := session(true)
	incompleteKey, _ := session(false)
	admission := func(stage string) {
		t.Helper()
		for key, want := range map[string]bool{cleanKey: false, incompleteKey: true} {
			held, err := store.HasUnknownDebit(t.Context(), key, time.Hour)
			if err != nil || held != want {
				t.Fatalf("%s: key %s held=%v, want %v, error=%v", stage, key, held, want, err)
			}
		}
	}
	admission("before retention")
	if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.settings(key,value,etag,updated_by)
		VALUES ('retention.usage_days','1',gen_random_uuid(),$1) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	if report, err := retention.RunMaintenance(t.Context(), fixture.pool, time.Now().Add(72*time.Hour), maintenancePurges()); err != nil || !report.LockAcquired {
		t.Fatalf("maintenance: lock=%v error=%v", report.LockAcquired, err)
	}
	var facts int
	if err := fixture.pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.attempt_usage_facts WHERE api_key_id=ANY($1::uuid[])`, []string{cleanKey, incompleteKey}).Scan(&facts); err != nil || facts != 0 {
		t.Fatalf("retention kept %d session facts, error=%v", facts, err)
	}
	admission("after retention")
	if result, err := ingest.PersistEvent(t.Context(), fixture.pool, clean); err != nil || result.Outcome != ingest.PersistOutcomeDuplicate {
		t.Fatalf("replay after retention: outcome=%v error=%v", result.Outcome, err)
	}
	admission("after replay")
}

func testAnchorRetention(t *testing.T, fixture usageFixture) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Hour).Add(37 * time.Minute)
	for _, windows := range []struct{ requests, usage string }{{"1", "3"}, {"3", "1"}} {
		t.Run("requests="+windows.requests+" usage="+windows.usage, func(t *testing.T) {
			if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.settings(key,value,etag,updated_by)
				VALUES ('retention.requests_days',$1,gen_random_uuid(),$3),('retention.usage_days',$2,gen_random_uuid(),$3)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value`, windows.requests, windows.usage, fixture.ownerID); err != nil {
				t.Fatal(err)
			}
			anchors := []struct {
				id       string
				started  time.Time
				retained bool
			}{
				{uuid.NewString(), now.Add(-96 * time.Hour), false},
				{uuid.NewString(), now.Add(-48 * time.Hour), true},
				{uuid.NewString(), now.Add(-72 * time.Hour).Truncate(time.Hour).Add(time.Minute), true},
				{uuid.NewString(), now.Add(-96 * time.Hour), true},
			}
			for _, anchor := range anchors {
				if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.usage_request_anchors(request_id,request_started_at) VALUES($1,$2)`, anchor.id, anchor.started); err != nil {
					t.Fatal(err)
				}
			}
			locked, err := fixture.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = locked.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := locked.Exec(t.Context(), `SELECT request_id FROM olp.usage_request_anchors WHERE request_id=$1 FOR UPDATE`, anchors[3].id); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			report, err := retention.RunMaintenance(ctx, fixture.pool, now, maintenancePurges())
			if err != nil || !report.LockAcquired {
				t.Fatalf("maintenance did not finish while an anchor was locked: lock=%v error=%v", report.LockAcquired, err)
			}
			for _, anchor := range anchors {
				var retained bool
				if err := fixture.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM olp.usage_request_anchors WHERE request_id=$1)`, anchor.id).Scan(&retained); err != nil {
					t.Fatal(err)
				}
				if retained != anchor.retained {
					t.Errorf("anchor started at %s retained=%v, want %v", anchor.started, retained, anchor.retained)
				}
			}
		})
	}
}

func testExpiringRecordsSkipLockedRows(t *testing.T, fixture usageFixture) {
	t.Helper()
	now := time.Now().UTC()
	sessions := []struct {
		id       string
		expires  time.Time
		retained bool
	}{
		{uuid.NewString(), now.Add(-time.Hour), false},
		{uuid.NewString(), now.Add(-time.Hour), false},
		{uuid.NewString(), now.Add(-time.Hour), true},
		{uuid.NewString(), now.Add(time.Hour), true},
	}
	for _, session := range sessions {
		digest := sha256.Sum256([]byte(session.id))
		if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.sessions(id,user_id,digest,expires_at,browser_hint)
			VALUES($1,$2,$3,$4,'test')`, session.id, fixture.ownerID, digest[:], session.expires); err != nil {
			t.Fatal(err)
		}
	}
	locked, err := fixture.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := locked.Exec(t.Context(), `SELECT id FROM olp.sessions WHERE id=$1 FOR UPDATE`, sessions[2].id); err != nil {
		t.Fatal(err)
	}
	retained := func() {
		t.Helper()
		for _, session := range sessions {
			var exists bool
			if err := fixture.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM olp.sessions WHERE id=$1)`, session.id).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists != session.retained {
				t.Errorf("session expiring at %s retained=%v, want %v", session.expires, exists, session.retained)
			}
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	report, err := retention.RunMaintenance(ctx, fixture.pool, now, maintenancePurges())
	if err != nil || !report.LockAcquired {
		t.Fatalf("maintenance did not finish while an expired session was locked: lock=%v error=%v", report.LockAcquired, err)
	}
	if report.SessionRows != 2 {
		t.Fatalf("maintenance purged %d expired sessions, want the 2 unlocked ones", report.SessionRows)
	}
	retained()
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	sessions[2].retained = false
	report, err = retention.RunMaintenance(t.Context(), fixture.pool, now, maintenancePurges())
	if err != nil || !report.LockAcquired {
		t.Fatalf("maintenance after unlock: lock=%v error=%v", report.LockAcquired, err)
	}
	if report.SessionRows != 1 {
		t.Fatalf("maintenance after unlock purged %d expired sessions, want the previously locked one", report.SessionRows)
	}
	retained()
}

func testExpiredIdentityAndGrantRecords(t *testing.T, fixture usageFixture) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	session, slot := uuid.NewString(), uuid.NewString()
	mustExec(t, fixture.pool, `INSERT INTO olp.sessions(id,user_id,digest,expires_at,browser_hint)
		VALUES($1::text::uuid,$2,sha256(convert_to($1::text,'UTF8')),$3,'test')`, session, fixture.ownerID, now.Add(time.Hour))
	mustExec(t, fixture.pool, `INSERT INTO olp.provider_slots(id,provider_id,is_default,position,name,enabled,priority,weight,restrictions,limits)
		VALUES($1,$2,true,0,'default',true,0,1,'{}','{}')`, slot, fixture.providerID)

	mustExec(t, fixture.pool, `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('retention.requests_days','3',gen_random_uuid(),$1)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fixture.ownerID)
	requestsCutoff := now.Add(-3 * 24 * time.Hour)

	const byID, byDigest = `id::text=$1`, `digest=sha256(convert_to($1,'UTF8'))`
	invitation := `INSERT INTO olp.invitations(id,email,role,digest,invited_by,expires_at)
		VALUES($1::text::uuid,$1::text||'@example.com','viewer',sha256(convert_to($1::text,'UTF8')),$3,$2)`
	span := `INSERT INTO olp.trace_spans(id,project_id,api_key_id,principal_digest,trace_id,span_id,started_nanos,ended_nanos,category,status,attributes,received_at)
		VALUES($1::text::uuid,$3,$4,sha256(convert_to($1::text,'UTF8')),decode(repeat('01',16),'hex'),decode(repeat('02',8),'hex'),0,0,'chat',0,'{}',$2)`
	spanArgs := []any{fixture.projectID, fixture.keyID}
	tables := []struct {
		name, match, insert string
		args                []any
		cutoff              time.Time
	}{
		{"invitations", byID, invitation, []any{fixture.ownerID}, now},
		{"saml_flows", byID, `INSERT INTO olp.saml_flows(id,state_digest,cookie_digest,configuration_etag,request_id,expires_at)
			VALUES($1::text::uuid,convert_to($1::text,'UTF8'),'\x00',$1::text::uuid,$1::text,$2)`, nil, now},
		{"saml_assertion_replays", byDigest, `INSERT INTO olp.saml_assertion_replays(digest,expires_at)
			VALUES(sha256(convert_to($1::text,'UTF8')),$2)`, nil, now},
		{"oidc_flows", byID, `INSERT INTO olp.oidc_flows(id,state_digest,cookie_digest,configuration_etag,expires_at)
			VALUES($1::text::uuid,convert_to($1::text,'UTF8'),'\x00',$1::text::uuid,$2)`, nil, now},
		{"mfa_challenges", byID, `INSERT INTO olp.mfa_challenges(id,digest,user_id,user_etag,mfa_revision,purpose,data,expires_at)
			VALUES($1::text::uuid,sha256(convert_to($1::text,'UTF8')),$3,$1::text::uuid,$1::text::uuid,'login','{}',$2)`, []any{fixture.ownerID}, now},
		{"recent_auth", byDigest, `INSERT INTO olp.recent_auth(digest,session_id,purpose,expires_at)
			VALUES(sha256(convert_to($1::text,'UTF8')),$3,'mfa_manage',$2)`, []any{session}, now},
		{"grant_enrollments", byID, `INSERT INTO olp.grant_enrollments(id,provider_id,slot_id,plugin_digest,profile_id,started_by,expires_at)
			VALUES($1::text::uuid,$3,$4,'digest','profile',$5,$2)`, []any{fixture.providerID, slot, fixture.ownerID}, now.Add(-time.Hour)},
		{"replays", `key=$1`, `INSERT INTO olp.replays(actor,key,fingerprint,expires_at)
			VALUES($3,$1::text,'\x00',$2)`, []any{fixture.ownerID}, now},
		{"trace_spans", byID, span, spanArgs, requestsCutoff.Add(-time.Microsecond)},
	}
	type record struct{ table, match, key, fate string }
	var records []record
	var sealed []string
	defer func() { mustExec(t, fixture.pool, "DELETE FROM olp.secrets WHERE id=ANY($1::uuid[])", sealed) }()
	holder, err := fixture.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	seed := func(table, match, insert string, args []any, fate string, expires time.Time) string {
		t.Helper()
		key := uuid.NewString()
		if table == "saml_flows" || table == "oidc_flows" {
			key = placeholderSecret(t, fixture.pool, secrets.OIDCFlow)
			sealed = append(sealed, key)
		}
		mustExec(t, fixture.pool, insert, append([]any{key, expires}, args...)...)
		records = append(records, record{table, match, key, fate})
		return key
	}
	for _, table := range tables {
		seed(table.name, table.match, table.insert, table.args, "due", table.cutoff)
		seed(table.name, table.match, table.insert, table.args, "live", table.cutoff.Add(30*time.Minute))
		held := seed(table.name, table.match, table.insert, table.args, "held", table.cutoff.Add(-time.Hour))
		if _, err := holder.Exec(t.Context(), "SELECT 1 FROM olp."+table.name+" WHERE "+table.match+" FOR UPDATE", held); err != nil {
			t.Fatal(err)
		}
	}
	for _, closed := range []string{"accepted_at", "revoked_at"} {
		key := seed("invitations", byID, invitation, []any{fixture.ownerID}, "live", now.Add(-time.Hour))
		mustExec(t, fixture.pool, "UPDATE olp.invitations SET "+closed+"=now() WHERE id=$1", key)
	}
	seed("trace_spans", byID, span, spanArgs, "live", requestsCutoff)

	pass := func(stage string, purged ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		report, err := retention.RunMaintenance(ctx, fixture.pool, now, maintenancePurges())
		if err != nil || !report.LockAcquired {
			t.Fatalf("%s: lock=%v error=%v", stage, report.LockAcquired, err)
		}
		if report.InvitationRows != 1 || report.OIDCFlowRows != 3 || report.GrantEnrollmentRows != 1 || report.ReplayRows != 1 {
			t.Fatalf("%s: invitations=%d flows=%d enrollments=%d replays=%d, want 1, 3, 1 and 1", stage, report.InvitationRows, report.OIDCFlowRows, report.GrantEnrollmentRows, report.ReplayRows)
		}
		for _, row := range records {
			var exists bool
			if err := fixture.pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM olp."+row.table+" WHERE "+row.match+")", row.key).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists == slices.Contains(purged, row.fate) {
				t.Errorf("%s: %s %s row exists=%v", stage, row.fate, row.table, exists)
			}
		}
	}
	pass("while rows are locked", "due")
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	pass("after unlock", "due", "held")
}

func cleanupPublication(t *testing.T, fixture usageFixture, kind string) (string, string) {
	t.Helper()
	publication, revision := uuid.NewString(), uuid.NewString()
	if _, err := fixture.pool.Exec(t.Context(), `WITH publication AS (
		INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by)
		VALUES($1::uuid,$3,$5,($1::uuid)::text,'{}',gen_random_uuid(),$4) RETURNING id
	) INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by)
		SELECT $2,id,$3,$5,'{}',repeat('a',64),$4 FROM publication`, publication, revision, fixture.projectID, fixture.ownerID, kind); err != nil {
		t.Fatal(err)
	}
	return publication, revision
}

func testIdentityExpiry(t *testing.T, fixture usageFixture) {
	t.Helper()
	publication, revision := cleanupPublication(t, fixture, "toolset")
	const batchSize = 256
	const expiredCount = 2*batchSize + 7
	if _, err := fixture.pool.Exec(t.Context(), `WITH candidates AS (
		SELECT gen_random_uuid() AS id, ordinal FROM generate_series(0,$5::int) ordinal
	), debits AS (
		INSERT INTO olp.execution_debits(id,api_key_id,project_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,prepared_until)
		SELECT id,$1,$2,'tool','{}',decode(repeat('00',32),'hex'),gen_random_uuid(),'USD',0,0,now() FROM candidates RETURNING id
	) INSERT INTO olp.mcp_call_identities(api_key_id,project_id,call_digest,dispatch_id,attempt_id,toolset_id,toolset_revision_id,tool_alias,input_digest,created_at,expires_at)
		SELECT $1,$2,repeat(replace(d.id::text,'-',''),2),d.id,gen_random_uuid(),$3,$4,'t_'||repeat('0',32)||'_'||repeat('1',32),repeat('2',64),now()-interval '2 hours',
			CASE WHEN c.ordinal=0 THEN now()+interval '1 hour' ELSE now()-interval '1 hour'+c.ordinal*interval '1 millisecond' END
		FROM debits d JOIN candidates c ON c.id=d.id`, fixture.keyID, fixture.projectID, publication, revision, expiredCount); err != nil {
		t.Fatal(err)
	}
	locked, err := fixture.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback(context.WithoutCancel(t.Context())) }()
	var lockedDigest string
	if err := locked.QueryRow(t.Context(), `SELECT call_digest FROM olp.mcp_call_identities WHERE api_key_id=$1 AND expires_at<now() ORDER BY expires_at LIMIT 1 FOR UPDATE`, fixture.keyID).Scan(&lockedDigest); err != nil {
		t.Fatal(err)
	}
	ledger := accounting.NewDurableLedger(fixture.pool, debits.NewStore(fixture.pool), nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	first, err := ledger.ExpireCallIdentities(ctx, batchSize)
	if err != nil || first != batchSize {
		t.Fatalf("one expiry batch deleted %d, want %d, error=%v", first, batchSize, err)
	}
	drained, err := ledger.DrainExpiredCallIdentities(ctx, batchSize)
	if err != nil || first+drained != expiredCount-1 {
		t.Fatalf("expiry deleted %d of %d unlocked identities, error=%v", first+drained, expiredCount-1, err)
	}
	var future, expired int
	if err := fixture.pool.QueryRow(t.Context(), `SELECT count(*) FILTER(WHERE expires_at>now()),count(*) FILTER(WHERE expires_at<=now()) FROM olp.mcp_call_identities WHERE api_key_id=$1`, fixture.keyID).Scan(&future, &expired); err != nil {
		t.Fatal(err)
	}
	if future != 1 || expired != 1 {
		t.Fatalf("remaining identities future=%d expired=%d, want one of each", future, expired)
	}
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	last, err := ledger.DrainExpiredCallIdentities(ctx, batchSize)
	if err != nil || last != 1 {
		t.Fatalf("expiry after unlock deleted %d, want 1, error=%v", last, err)
	}
	var futureRetained bool
	if err := fixture.pool.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(expires_at>now()) FROM olp.mcp_call_identities WHERE api_key_id=$1`, fixture.keyID).Scan(&futureRetained); err != nil || !futureRetained {
		t.Fatalf("future identity was not preserved: retained=%v error=%v", futureRetained, err)
	}
}

func testExpiredSecretsAndAudit(t *testing.T, fixture usageFixture) {
	t.Helper()
	expired, locked, live := placeholderSecret(t, fixture.pool, secrets.MutationReplay), placeholderSecret(t, fixture.pool, secrets.MutationReplay), placeholderSecret(t, fixture.pool, secrets.MutationReplay)
	defer mustExec(t, fixture.pool, "DELETE FROM olp.secrets WHERE id=ANY($1::uuid[])", []string{expired, locked, live})
	mustExec(t, fixture.pool, "UPDATE olp.secrets SET expires_at=now()-interval '1 minute' WHERE id=ANY($1::uuid[])", []string{expired, locked})
	stale, recent := uuid.NewString(), uuid.NewString()
	mustExec(t, fixture.pool, `INSERT INTO olp.audit(id,action,resource_type,outcome,occurred_at)
		VALUES($1,'fixture.stale','fixture','success',now()-interval '4000 days'),($2,'fixture.recent','fixture','success',now())`, stale, recent)
	holder, err := fixture.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `SELECT id FROM olp.secrets WHERE id=$1 FOR UPDATE`, locked); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	report, err := retention.RunMaintenance(ctx, fixture.pool, time.Now().UTC(), maintenancePurges())
	if err != nil || !report.LockAcquired || report.AuditRows != 1 {
		t.Fatalf("maintenance with an expired audit row: lock=%v audit rows=%d error=%v", report.LockAcquired, report.AuditRows, err)
	}
	if secretStored(t, fixture.pool, expired) || !secretStored(t, fixture.pool, locked) || !secretStored(t, fixture.pool, live) {
		t.Fatal("maintenance must purge only the expired secret that nothing holds")
	}
	var kept []string
	if err := fixture.pool.QueryRow(t.Context(), "SELECT array_agg(id::text) FROM olp.audit WHERE id=ANY($1::uuid[])", []string{stale, recent}).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, []string{recent}) {
		t.Fatalf("maintenance kept audit rows %v, want only the recent one", kept)
	}
}

func testWorkflowRecovery(t *testing.T, fixture usageFixture) {
	t.Helper()
	_, revision := cleanupPublication(t, fixture, "agent")
	runID := uuid.NewString()
	if _, err := fixture.pool.Exec(t.Context(), `INSERT INTO olp.agent_runs(id,api_key_id,project_id,revision_id,principal_digest) VALUES($1,$2,$3,$4,decode(repeat('00',32),'hex'))`, runID, fixture.keyID, fixture.projectID, revision); err != nil {
		t.Fatal(err)
	}
	store := debits.NewStore(fixture.pool)
	leases := []struct {
		id, claim string
		expiresIn time.Duration
	}{{uuid.NewString(), uuid.NewString(), -time.Hour}, {uuid.NewString(), uuid.NewString(), time.Hour}}
	for ordinal, lease := range leases {
		if _, err := fixture.pool.Exec(t.Context(), `WITH debit AS (
			INSERT INTO olp.execution_debits(id,api_key_id,project_id,run_id,step_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,state,prepared_until)
			VALUES($1,$2,$3,$4,$5,'model','{}',decode(repeat('00',32),'hex'),$6,'USD',0,0,'ready',now()+interval '1 hour') RETURNING id
		) INSERT INTO olp.agent_steps(id,run_id,dispatch_id,ordinal) SELECT $5,$4,id,$7 FROM debit`, lease.id, fixture.keyID, fixture.projectID, runID, uuid.NewString(), lease.claim, ordinal); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkWorkflowModelDispatched(t.Context(), lease.id, lease.claim); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.pool.Exec(t.Context(), `UPDATE olp.workflow_model_leases SET expires_at=now()+make_interval(secs=>$2) WHERE dispatch_id=$1`, lease.id, lease.expiresIn.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	recovered, err := store.RecoverOrphanedWorkflowModels(t.Context(), 256)
	if err != nil || recovered != 1 {
		t.Fatalf("recovered %d workflow models, want 1, error=%v", recovered, err)
	}
	var expiredState, liveState string
	if err := fixture.pool.QueryRow(t.Context(), `SELECT (SELECT state FROM olp.execution_debits WHERE id=$1),(SELECT state FROM olp.execution_debits WHERE id=$2)`, leases[0].id, leases[1].id).Scan(&expiredState, &liveState); err != nil {
		t.Fatal(err)
	}
	if expiredState != string(debits.Unknown) || liveState != string(debits.Dispatched) {
		t.Fatalf("workflow states expired=%s live=%s", expiredState, liveState)
	}
	if err := store.MarkNotSent(t.Context(), leases[0].id, leases[0].claim); err != nil {
		t.Fatalf("late not-sent proof was rejected: %v", err)
	}
	var proved bool
	if err := fixture.pool.QueryRow(t.Context(), `SELECT d.state='not_accepted' AND d.closed_at IS NOT NULL AND EXISTS(SELECT 1 FROM olp.workflow_model_nonacceptance_proofs p WHERE p.dispatch_id=d.id AND p.claim_id=d.claim_id) FROM olp.execution_debits d WHERE d.id=$1`, leases[0].id).Scan(&proved); err != nil || !proved {
		t.Fatalf("late not-sent proof did not close recovered exposure: proved=%v error=%v", proved, err)
	}
}

func TestRoutingLatencyUsesDispatchedAttempts(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	mode := "unary"
	providerRevision := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
 VALUES($1,$2,1,'Latency fixture','{}','[]','[]',$1,$3)`, providerRevision, fixture.providerID, fixture.ownerID)
	persist := func(cache *usage.CacheEvidence, latency int64) {
		t.Helper()
		attempt := fixture.attempt(1)
		attempt.Routing = &usage.Routing{Mode: &mode, Cache: cache, ProviderRevisionID: providerRevision}
		attempt.LatencyMS = latency
		event, err := usage.NewAccountingEvent(fixture.event(attempt))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.PersistEvent(t.Context(), pool, event); err != nil {
			t.Fatal(err)
		}
	}
	for range signals.PerformanceMinSamples {
		persist(&usage.CacheEvidence{Result: "hit"}, 0)
	}
	for range signals.PerformanceMinSamples {
		persist(nil, 120)
	}
	now := time.Now()
	inputs, err := measurements.Load(t.Context(), pool, now)
	if err != nil {
		t.Fatal(err)
	}
	perf := inputs.Metrics(fixture.providerID, fixture.attempt(1).UpstreamModel, "generation", mode, now)
	if perf == nil || perf.SampleCount != signals.PerformanceMinSamples || perf.LatencyMS != 120 {
		t.Fatalf("provider latency samples included cache replays: %+v", perf)
	}
}

func TestRegionalStreamGaps(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	for _, region := range []string{"east", "west"} {
		client := harness.Valkey(t)
		stream := "service:usage:" + uuid.NewString()
		for _, entry := range [][3]string{{"1-0", "other", "missing"}, {"2-0", "deleted_pending_id", "1-0"}, {"3-0", "event", "{"}} {
			if _, err := client.Do(t.Context(), "XADD", stream, entry[0], entry[1], entry[2]); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- (ingest.Consumer{Pool: pool, Client: client, Stream: stream, Name: "worker-" + region, Region: region, Log: slog.New(slog.DiscardHandler)}).Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("stop consumer: %v", err)
			}
			if _, err := client.Do(context.Background(), "DEL", stream); err != nil {
				t.Errorf("clean up stream: %v", err)
			}
		})
		harness.Eventually(t, "loss markers acknowledged", 5*time.Second, func() (bool, string) {
			length, err := client.Do(t.Context(), "XLEN", stream)
			return err == nil && length == int64(0), fmt.Sprintf("length=%v error=%v", length, err)
		})
	}
	var missing, malformed int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE reason='missing_stream_event'),
		count(*) FILTER (WHERE reason='malformed_stream_event') FROM olp.request_metadata_ingestion_gaps`).Scan(&missing, &malformed); err != nil {
		t.Fatal(err)
	}
	if missing != 2 || malformed != 2 {
		t.Fatalf("wanted one gap per loss per region, got missing=%d malformed=%d", missing, malformed)
	}
}

func TestUnpricedUsageWithTotalBudgets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	const model = "unpriced-model"
	account := limits.KeyModelBudgetID(f.keyID, model)
	const route = "team/chat/*"
	routeAccount := limits.KeyRouteBudgetID(f.keyID, route)
	mustExec(t, pool, `INSERT INTO olp.aggregate_budget_accounts(id,api_key_id,route_slug,initialized) VALUES($1,$2,$3,true)`, routeAccount, f.keyID, route)
	mustExec(t, pool, `UPDATE olp.api_keys SET policy='{"total_cost_limit":"5","route_limits":{"team/chat/*":{"total_cost_limit":"3"}},"model_limits":{"unpriced-model":{"total_cost_limit":"2","budget_duration":"1h"}}}' WHERE id=$1`, f.keyID)
	mustExec(t, pool, `INSERT INTO olp.aggregate_budget_accounts(id,api_key_id,upstream_model,initialized) VALUES($1,$2,$3,true)`, account, f.keyID, model)
	f.observedAt = time.Now().UTC()
	attempt := f.attempt(1)
	attempt.UpstreamModel = model
	request := f.event(attempt)
	request.RouteSlug = route
	event, err := usage.NewAccountingEvent(request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ingest.PersistEvent(ctx, pool, event)
	if err != nil {
		t.Fatal(err)
	}
	check := func(stage string, snapshots []limits.Snapshot) {
		t.Helper()
		for _, owner := range []string{f.keyID, account, routeAccount} {
			for _, basis := range []limits.Basis{limits.BasisCost, limits.BasisCharge} {
				if !slices.ContainsFunc(snapshots, func(s limits.Snapshot) bool {
					return s.OwnerID == owner && s.Basis == basis && s.Windows.HasTotal && s.UnpricedAttempts == 1
				}) {
					t.Fatalf("%s: missing total window or monthly missing-price count for %s (%s): %+v", stage, owner, basis, snapshots)
				}
			}
		}
	}
	check("ingestion", result.CostSnapshots)
	mustExec(t, pool, `DELETE FROM olp.api_key_cost_windows WHERE api_key_id=$1`, f.keyID)
	mustExec(t, pool, `DELETE FROM olp.aggregate_cost_windows WHERE account_id IN ($1,$2)`, account, routeAccount)
	rebuilt, err := ledger.Snapshots(ctx, pool, f.observedAt)
	if err != nil {
		t.Fatal(err)
	}
	check("reconciliation", rebuilt)
}

func TestRetentionPreservesMidHourBudgetBoundaries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	at := func(minute int) time.Time { return hour.Add(time.Duration(minute) * time.Minute) }
	const route = "usage-fixture"
	routeID := limits.KeyRouteBudgetID(f.keyID, route)
	modelID := limits.KeyModelBudgetID(f.keyID, vendor.Model)
	mustExec(t, pool, `UPDATE olp.pricing_revisions SET effective_at=$1`, hour)
	mustExec(t, pool, `UPDATE olp.api_keys SET created_at=$2, spend_reset_at=$3,
		policy='{"total_cost_limit":"1","route_limits":{"usage-fixture":{"total_cost_limit":"1","budget_duration":"10m"}}}'
		WHERE id=$1`, f.keyID, hour, at(5))
	mustExec(t, pool, `INSERT INTO olp.aggregate_budget_accounts(id,api_key_id,route_slug,upstream_model,spend_reset_at)
		VALUES ($1,$2,$3,NULL,$4), ($5,$2,NULL,$6,$7)`, routeID, f.keyID, route, at(5), modelID, vendor.Model, at(27))
	mustExec(t, pool, `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('retention.usage_days','1',gen_random_uuid(),$1)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, f.ownerID)
	for _, minutes := range [][]int{{2, 7, 28, 36}, {37}} {
		for _, minute := range minutes {
			f.observedAt = at(minute)
			event, err := usage.NewAccountingEvent(f.event(f.attempt(1)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ingest.PersistEvent(ctx, pool, event); err != nil {
				t.Fatal(err)
			}
		}
		if report, err := retention.RunMaintenance(ctx, pool, hour.Add(48*time.Hour), maintenancePurges()); err != nil || report.UsageRows != int64(len(minutes)) {
			t.Fatalf("roll up %v: %+v, %v", minutes, report, err)
		}
	}
	mustExec(t, pool, `DELETE FROM olp.api_key_cost_windows WHERE api_key_id=$1`, f.keyID)
	mustExec(t, pool, `DELETE FROM olp.aggregate_cost_windows WHERE account_id IN ($1,$2)`, routeID, modelID)
	if _, err := ledger.Snapshots(ctx, pool, at(39)); err != nil {
		t.Fatal(err)
	}
	var valid bool
	err := pool.QueryRow(ctx, `WITH hourly AS (
		SELECT min(bucket) AS first_hour,max(bucket) AS last_hour,sum(request_count) AS requests,sum(estimated_cost)/5 AS unit_cost
		FROM olp.attempt_usage_hourly WHERE api_key_id=$1
	) SELECT first_hour=$2 AND last_hour=$2 AND requests=5 AND unit_cost>0
		AND (SELECT accrued FROM olp.api_key_cost_windows WHERE api_key_id=$1 AND window_kind='total')=4*unit_cost
		AND (SELECT accrued FROM olp.aggregate_cost_windows WHERE account_id=$3 AND window_kind='day')=3*unit_cost
		AND (SELECT accrued FROM olp.aggregate_cost_windows WHERE account_id=$4 AND window_kind='total')=2*unit_cost
		FROM hourly`, f.keyID, hour, modelID, routeID).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("expected 5 hourly requests, 4 after key reset, 3 after model reset and 2 in current route window: %v", err)
	}
}
