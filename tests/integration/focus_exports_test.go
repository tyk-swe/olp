//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/export/focus"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/metric"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	workerhealth "github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/retention"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestFocusRetainedHistoryCompleteness(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	oldDay := today.AddDate(0, 0, -2)
	fixture.observedAt = oldDay.Add(12 * time.Hour)
	if _, err := pool.Exec(t.Context(), `UPDATE olp.pricing_revisions SET effective_at=$1`, oldDay.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	event := fixture.event(fixture.attempt(1))
	accepted, err := usage.NewAccountingEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := ingest.PersistEvent(t.Context(), pool, accepted); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
		t.Fatalf("event fixture failed: %+v %v", result, err)
	}
	ledger := newUsageFixture(t, pool)
	ledger.observedAt = fixture.observedAt
	if _, err := pool.Exec(t.Context(), `UPDATE olp.pricing_revisions SET effective_at=$1`, oldDay.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.commitment_schedules
 (provider_id,provider_revision_id,provider_name,provider_kind,amount,currency,period,effective_at,ends_at)
 VALUES($1,$2,'fixture','openai_compatible',10,'USD','day',$3,$4)`, ledger.providerID, uuid.NewString(), oldDay, oldDay.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	ledgerEvent := ledger.event(ledger.attempt(1))
	ledgerEvent.RouteSlug = "ledger-fixture"
	ledgerAccepted, err := usage.NewAccountingEvent(ledgerEvent)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := ingest.PersistEvent(t.Context(), pool, ledgerAccepted); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
		t.Fatalf("ledger fixture failed: %+v %v", result, err)
	}
	partialLedger := newUsageFixture(t, pool)
	partialLedger.observedAt = fixture.observedAt
	if _, err := pool.Exec(t.Context(), `UPDATE olp.pricing_revisions SET effective_at=$1`, oldDay.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.commitment_schedules
 (provider_id,provider_revision_id,provider_name,provider_kind,amount,currency,period,effective_at,ends_at)
 VALUES($1,$2,'partial','openai_compatible',10,'USD','day',$3,$4)`, partialLedger.providerID, uuid.NewString(), oldDay, oldDay.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	upsertEvent := partialLedger.event(partialLedger.attempt(1))
	upsertEvent.RouteSlug = "upsert-fixture"
	upsertAccepted, err := usage.NewAccountingEvent(upsertEvent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(t.Context(), pool, upsertAccepted); err != nil {
		t.Fatal(err)
	}
	for _, incomplete := range []bool{false, true} {
		attempt := partialLedger.attempt(1)
		route := "ledger-unpriced"
		if incomplete {
			route = "ledger-incomplete"
			attempt.Usage.Evidence = usage.EvidenceFrom(attempt.Usage.Evidence.Observed(), false, false)
		} else {
			attempt.UpstreamModel = "unpriced-fixture-model"
		}
		event := partialLedger.event(attempt)
		event.RouteSlug = route
		event.UsageComplete = !incomplete
		accepted, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if result, err := ingest.PersistEvent(t.Context(), pool, accepted); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
			t.Fatalf("partial fixture failed: %+v %v", result, err)
		}
	}
	notBillable := fixture.attempt(1)
	notBillable.Usage = &usage.AttemptUsage{Evidence: usage.EvidenceFrom(false, true, false)}
	notBillableEvent := fixture.event(notBillable)
	notBillableEvent.RouteSlug = "not-billable"
	notBillableAccepted, err := usage.NewAccountingEvent(notBillableEvent)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := ingest.PersistEvent(t.Context(), pool, notBillableAccepted); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
		t.Fatalf("nonbillable fixture failed: %+v %v", result, err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('retention.usage_days','1',gen_random_uuid(),$1) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	report, err := retention.RunMaintenance(t.Context(), pool, today.Add(12*time.Hour), maintenancePurges())
	if err != nil {
		t.Fatal(err)
	}
	var facts, hourly int
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM olp.attempt_usage_facts),(SELECT count(*) FROM olp.attempt_usage_hourly)`).Scan(&facts, &hourly); err != nil {
		t.Fatal(err)
	}
	t.Logf("retention rolled=%d raw facts=%d hourly rows=%d", report.RollupRows, facts, hourly)
	if facts != 0 || hourly != 6 {
		t.Fatal("fixture did not roll up real usage")
	}
	for _, complete := range []bool{false, true} {
		attempt := partialLedger.attempt(1)
		attempt.Usage.Evidence = usage.EvidenceFrom(true, complete, false)
		event := partialLedger.event(attempt)
		event.RouteSlug = "upsert-fixture"
		event.UsageComplete = complete
		accepted, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if result, err := ingest.PersistEvent(t.Context(), pool, accepted); err != nil || result.Outcome != ingest.PersistOutcomePersisted {
			t.Fatalf("late fixture failed: %+v %v", result, err)
		}
		if _, err := retention.RunMaintenance(t.Context(), pool, today.Add(12*time.Hour), maintenancePurges()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.attempt_usage_hourly
 (bucket,budget_bucket,route_slug,provider_id,upstream_model,operation,surface,api_key_id,
 request_count,provider_request_count,model_request_count,target_request_count,
 input_tokens,output_tokens,cached_input_tokens,media_units,estimated_cost,
 request_unpriced_count,provider_unpriced_count,model_unpriced_count,target_unpriced_count,
 request_incomplete_count,provider_incomplete_count,model_incomplete_count,target_incomplete_count)
 SELECT bucket,bucket,'legacy-fixture',provider_id,upstream_model,operation,surface,api_key_id,
 request_count,provider_request_count,model_request_count,target_request_count,
 input_tokens,output_tokens,cached_input_tokens,media_units,estimated_cost,
 request_unpriced_count,provider_unpriced_count,model_unpriced_count,target_unpriced_count,
 request_incomplete_count,provider_incomplete_count,model_incomplete_count,target_incomplete_count
 FROM olp.attempt_usage_hourly WHERE route_slug='usage-fixture'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE olp.settings SET value='3' WHERE key='retention.usage_days'`); err != nil {
		t.Fatal(err)
	}
	worker, credential := focusExportWorker(t, pool, func() time.Time { return today.Add(12 * time.Hour) })

	type uploadedManifest struct {
		Case       string
		ChargeDate string `json:"charge_date"`
		Parts      []struct {
			Rows int64 `json:"rows"`
		} `json:"parts"`
		Completeness struct {
			Included    int64 `json:"included_attempts"`
			Gap         bool  `json:"ingestion_gap"`
			Unavailable bool  `json:"raw_detail_unavailable"`
		} `json:"completeness"`
		Metadata struct {
			Recency struct {
				Complete bool `json:"DatasetInstanceComplete"`
			} `json:"Recency"`
		} `json:"metadata"`
	}
	uploads := make(chan uploadedManifest, 64)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			var m uploadedManifest
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			m.Case = strings.Split(r.URL.Path, "/")[1]
			uploads <- m
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	cases := []struct {
		name, basis, route, project string
		unavailable                 bool
		rows                        bool
	}{
		{"ordinary-cost", "cost", "usage-fixture", "", true, false},
		{"ordinary-charge", "charge", "usage-fixture", "", true, false},
		{"ledger-cost", "cost", "ledger-fixture", "", false, true},
		{"ledger-charge", "charge", "ledger-fixture", "", true, false},
		{"ledger-unpriced", "cost", "ledger-unpriced", "", true, false},
		{"ledger-incomplete", "cost", "ledger-incomplete", "", true, false},
		{"mixed", "cost", "", "", true, true},
		{"nonbillable", "cost", "not-billable", "", false, false},
		{"legacy", "cost", "legacy-fixture", "", true, false},
		{"upsert", "cost", "upsert-fixture", "", true, true},
		{"other-route", "cost", "absent", "", false, false},
		{"other-project", "cost", "", uuid.NewString(), false, false},
	}
	for _, c := range cases {
		raw, _ := json.Marshal(map[string]string{"cost_basis": c.basis, "start_date": oldDay.Format(time.DateOnly)})
		filterValues := map[string]string{}
		if c.route != "" {
			filterValues["route"] = c.route
		}
		if c.project != "" {
			filterValues["project"] = c.project
		}
		filter, _ := json.Marshal(filterValues)
		id := uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,filter,credential_id,enabled,etag,created_by,created_at) VALUES($1,$2,'s3',$3,ARRAY['focus'],'csv_gzip',$4,$5,$6,true,$1,$7,$8)`, id, c.name, receiver.URL+"/"+c.name, raw, filter, credential, fixture.ownerID, today); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := worker.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(uploads)
	seen := map[string]int{}
	for m := range uploads {
		seen[m.Case]++
		var rows int64
		for _, part := range m.Parts {
			rows += part.Rows
		}
		for _, c := range cases {
			if c.name != m.Case {
				continue
			}
			wantUnavailable, wantRows := c.unavailable, c.rows
			if m.ChargeDate != oldDay.Format(time.DateOnly) {
				wantUnavailable, wantRows = false, false
			}
			t.Logf("case=%s day=%s rows=%d included=%d unavailable=%t complete=%t", c.name, m.ChargeDate, rows, m.Completeness.Included, m.Completeness.Unavailable, m.Metadata.Recency.Complete)
			if m.Completeness.Unavailable != wantUnavailable || m.Metadata.Recency.Complete == wantUnavailable {
				t.Errorf("unexpected completeness for %s on %s: %+v", c.name, m.ChargeDate, m)
			}
			if (rows > 0) != wantRows {
				t.Errorf("unexpected exported rows for %s on %s: %d", c.name, m.ChargeDate, rows)
			}
		}
	}
	for _, c := range cases {
		if seen[c.name] != 2 {
			t.Errorf("%s generated %d days, want 2", c.name, seen[c.name])
		}
	}
}

func TestFocusSettlesMultipleAttemptsAndOverlappingCommitmentDays(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.export_sinks
		(id,name,type,destination,streams,format,etag,created_by)
		VALUES ($1,'focus','s3','s3://fixture/focus',ARRAY['focus'],'csv_gzip',$1,$2)`,
		uuid.NewString(), fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	for _, commitment := range []bool{false, true} {
		t.Run(fmt.Sprintf("commitment=%t", commitment), func(t *testing.T) {
			if commitment {
				if _, err := pool.Exec(t.Context(), `INSERT INTO olp.commitment_schedules
					(provider_id,provider_revision_id,provider_name,provider_kind,amount,currency,period,effective_at)
					VALUES ($1,$2,'fixture','openai_compatible',10,'USD','day',$3)`,
					fixture.providerID, uuid.NewString(), fixture.observedAt.Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			var previousVersion int64
			if err := pool.QueryRow(t.Context(), `SELECT coalesce(max(version),0) FROM olp.focus_dirty_days`).Scan(&previousVersion); err != nil {
				t.Fatal(err)
			}
			event := fixture.event(fixture.attempt(1), fixture.attempt(2))
			accepted, err := usage.NewAccountingEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ingest.PersistEvent(t.Context(), pool, accepted)
			if err != nil || result.Outcome != ingest.PersistOutcomePersisted {
				t.Fatalf("settle FOCUS event: outcome=%v error=%v", result.Outcome, err)
			}
			var status string
			var facts, committedFacts int
			if err := pool.QueryRow(t.Context(), `SELECT r.status,count(f.attempt_id),count(f.commitment_period)
				FROM olp.request_metadata_event_receipts r
				JOIN olp.attempt_usage_facts f ON f.event_id=r.event_id
				WHERE r.event_id=$1 GROUP BY r.status`, event.EventID).Scan(&status, &facts, &committedFacts); err != nil {
				t.Fatal(err)
			}
			if status != "fact_persisted" || facts != len(event.Attempts) || (committedFacts == facts) != commitment {
				t.Fatalf("receipt=%s facts=%d committed facts=%d", status, facts, committedFacts)
			}
			var day time.Time
			var days int
			var version int64
			if err := pool.QueryRow(t.Context(), `SELECT count(*),min(day),min(version) FROM olp.focus_dirty_days`).Scan(&days, &day, &version); err != nil {
				t.Fatal(err)
			}
			if days != 1 || !day.Equal(event.ObservedAt.UTC().Truncate(24*time.Hour)) || version <= previousVersion {
				t.Fatalf("dirty days=%d day=%s version=%d previous version=%d", days, day, version, previousVersion)
			}
		})
	}
}

func TestFocusExportsHonorDefaultAndExplicitStartDates(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	worker, credential := focusExportWorker(t, pool, func() time.Time { return today.Add(12 * time.Hour) })
	uploads := make(chan string, 32)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/failure/") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			var manifest struct {
				ChargeDate       string                  `json:"charge_date"`
				CommitmentTotals *focus.CommitmentTotals `json:"commitment_totals"`
			}
			if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if manifest.CommitmentTotals == nil || !manifest.CommitmentTotals.Complete || manifest.CommitmentTotals.Provisional {
				t.Errorf("incomplete FOCUS commitment totals at %s: %+v", r.URL.Path, manifest.CommitmentTotals)
			}
			uploads <- strings.Split(r.URL.Path, "/")[1] + "/" + manifest.ChargeDate
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	yesterday := today.AddDate(0, 0, -1).Format("2006-01-02")
	twoDaysAgo := today.AddDate(0, 0, -2).Format("2006-01-02")
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.commitment_schedules
 (provider_id,provider_revision_id,provider_name,provider_kind,amount,currency,period,effective_at,ends_at)
 VALUES($1,$2,'fixture','openai_compatible',10,'USD','day',$3,$4)`, fixture.providerID, uuid.NewString(), today.AddDate(0, 0, -2), today.AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		created time.Time
		start   string
	}{
		{"new", today, ""},
		{"existing", today.AddDate(0, 0, -1), ""},
		{"backfill", today, twoDaysAgo},
		{"later", today.AddDate(0, 0, -4), yesterday},
	} {
		settings := map[string]string{"cost_basis": "cost"}
		if c.start != "" {
			settings["start_date"] = c.start
		}
		raw, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,credential_id,enabled,etag,created_by,created_at)
 VALUES($1,$2,'s3',$3,ARRAY['focus'],'csv_gzip',$4,$5,true,$1,$6,$7)`, id, c.name, receiver.URL+"/"+c.name, raw, credential, fixture.ownerID, c.created); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := worker.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(uploads)
	expected := map[string]bool{"existing/" + yesterday: true, "backfill/" + twoDaysAgo: true, "backfill/" + yesterday: true, "later/" + yesterday: true}
	for upload := range uploads {
		if !expected[upload] {
			t.Errorf("unexpected FOCUS manifest %s", upload)
		}
		delete(expected, upload)
	}
	if len(expected) != 0 {
		t.Errorf("missing FOCUS manifests %v", expected)
	}
	var delivered int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.focus_datasets WHERE delivered_at IS NOT NULL`).Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if delivered != 4 {
		t.Errorf("delivered %d FOCUS datasets, want 4", delivered)
	}
	failedSink := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,credential_id,enabled,etag,created_by,created_at) VALUES($1,'failure','s3',$2,ARRAY['focus'],'csv_gzip','{"cost_basis":"cost"}',$3,true,$1,$4,$5)`, failedSink, receiver.URL+"/failure", credential, fixture.ownerID, today.AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(t.Context())
	defer stop()
	var deliveryErr error
	workerhealth.Run(runCtx, workerhealth.Loop{Task: workerhealth.TaskFocusExport, Health: pool, Log: worker.Log, Budget: time.Second * 10, Interval: time.Hour, Pass: func(ctx context.Context) (bool, error) {
		progress, err := worker.Pass(ctx)
		deliveryErr = err
		stop()
		return progress, err
	}})
	var sendErr *destination.SendError
	if !errors.As(deliveryErr, &sendErr) {
		t.Errorf("failed destination lost delivery error: %v", deliveryErr)
	}
	var failures, successes int64
	if err := pool.QueryRow(t.Context(), `SELECT failures_total,successes_total FROM olp.worker_task_health WHERE task='focus_export'`).Scan(&failures, &successes); err != nil {
		t.Fatal(err)
	}
	if failures != 1 || successes != 0 {
		t.Errorf("failed export checkpoint failures=%d successes=%d", failures, successes)
	}
	var attempts, failed int
	var retryScheduled bool
	var code string
	if err := pool.QueryRow(t.Context(), `SELECT attempts,failures,next_attempt_at>now(),last_error_code FROM olp.focus_datasets WHERE sink_id=$1`, failedSink).Scan(&attempts, &failed, &retryScheduled, &code); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || failed != 1 || !retryScheduled || code == "" {
		t.Errorf("lost failure/retry state attempts=%d failures=%d scheduled=%t code=%s", attempts, failed, retryScheduled, code)
	}
	t.Logf("failed upload checkpoint failures=%d successes=%d, dataset attempts=%d failures=%d retry_scheduled=%t", failures, successes, attempts, failed, retryScheduled)

}

func TestFocusLateCommitmentUsageDirtiesLaterObservedDay(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	day := fixture.observedAt.UTC().Truncate(24 * time.Hour).Add(-72 * time.Hour)
	if _, err := pool.Exec(t.Context(), `UPDATE olp.pricing_revisions SET effective_at=$1`, day.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.export_sinks (id,name,type,destination,streams,format,etag,created_by) VALUES($1,'focus-midnight','s3','s3://fixture/focus',ARRAY['focus'],'csv_gzip',$1,$2)`, uuid.NewString(), fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO olp.commitment_schedules (provider_id,provider_revision_id,provider_name,provider_kind,amount,currency,period,effective_at) VALUES($1,$2,'fixture','openai_compatible',10,'USD','day',$3)`, fixture.providerID, uuid.NewString(), day); err != nil {
		t.Fatal(err)
	}
	persist := func(started, observed time.Time) string {
		t.Helper()
		f := fixture
		f.observedAt = observed
		attempt := f.attempt(1)
		attempt.StartedAt = started
		event := f.event(attempt)
		event.RequestStartedAt = started
		accepted, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := ingest.PersistEvent(t.Context(), pool, accepted)
		if err != nil || result.Outcome != ingest.PersistOutcomePersisted {
			t.Fatalf("persist outcome=%v error=%v", result.Outcome, err)
		}
		return attempt.ID
	}
	first := persist(day.Add(23*time.Hour+50*time.Minute), day.Add(24*time.Hour+10*time.Minute))
	var initial, revised string
	var before, after int64
	read := func(amount *string, version *int64) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `SELECT a.allocated_cost::text,d.version FROM olp.commitment_allocations a JOIN olp.focus_dirty_days d ON d.day=(a.observed_at AT TIME ZONE 'UTC')::date WHERE a.attempt_id=$1`, first).Scan(amount, version); err != nil {
			t.Fatal(err)
		}
	}
	read(&initial, &before)
	persist(day.Add(12*time.Hour), day.Add(12*time.Hour+time.Minute))
	read(&revised, &after)
	if initial == revised {
		t.Fatalf("late usage did not change allocation %s", initial)
	}
	if after <= before {
		t.Fatalf("allocation changed %s to %s but observed-day dirty version stayed %d -> %d", initial, revised, before, after)
	}
	var updated string
	var updateVersion int64
	if _, err := pool.Exec(t.Context(), `UPDATE olp.commitment_usage SET weight=weight*2 WHERE attempt_id=$1`, first); err != nil {
		t.Fatal(err)
	}
	read(&updated, &updateVersion)
	if updated == revised || updateVersion <= after {
		t.Fatalf("weight update allocation %s -> %s, dirty version %d -> %d", revised, updated, after, updateVersion)
	}
}

func focusExportWorker(t *testing.T, pool *pgxpool.Pool, now func() time.Time) (*focus.Worker, string) {
	t.Helper()
	var installation string
	if err := pool.QueryRow(t.Context(), `UPDATE olp.installation SET active_key_version=1 WHERE singleton RETURNING id::text`).Scan(&installation); err != nil {
		t.Fatal(err)
	}
	ring, err := secrets.ParseRingWithUnwrapper(context.Background(), []byte(`{"active_version":1,"keys":[{"version":1,"key":"`+strings.Repeat("42", 32)+`"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	credential := uuid.NewString()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := ring.Store(t.Context(), tx, installation, credential, secrets.SinkCredential, []byte(`{"region":"fixture-region","auth_mode":"static","secret":{"access_key_id":"synthetic-fixture-key-material","secret_access_key":"synthetic-fixture-key-material"}}`), nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	return &focus.Worker{Pool: pool, Keys: ring, Installation: installation, Sender: destination.NewSender(policy, func(string) string { return "" }, installation), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: now}, credential
}

func TestFocusOverlappingWorkersPublishEachDateOnce(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	now := func() time.Time { return today.Add(12 * time.Hour) }
	first, credential := focusExportWorker(t, pool, now)
	second, _ := focusExportWorker(t, pool, now)
	var manifests atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/manifest.json") || manifests.Add(1) != 1 {
			return
		}
		if worked, err := second.Pass(t.Context()); err != nil || !worked {
			t.Errorf("second worker did not deliver the later date: worked=%t err=%v", worked, err)
		}
	}))
	defer receiver.Close()
	id := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,credential_id,etag,created_by,created_at)
 VALUES($1,'overlap','s3',$2,ARRAY['focus'],'csv_gzip','{"cost_basis":"cost"}',$3,$1,$4,$5)`, id, receiver.URL+"/focus", credential, owner, today.AddDate(0, 0, -2))
	if _, err := first.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var attempts, revision int
	if err := pool.QueryRow(t.Context(), `SELECT attempts,revision FROM olp.focus_datasets WHERE sink_id=$1 AND charge_date=$2`, id, today.AddDate(0, 0, -1)).Scan(&attempts, &revision); err != nil {
		t.Fatal(err)
	}
	if got := manifests.Load(); got != 2 || attempts != 1 || revision != 1 {
		t.Fatalf("got %d manifests for two dates, later date attempts=%d revision=%d", got, attempts, revision)
	}
}

func TestFocusRestatesLateChargesAndRetainedGaps(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day := today.AddDate(0, 0, -2)
	fixture.observedAt = day.Add(12 * time.Hour)
	mustExec(t, pool, "UPDATE olp.pricing_revisions SET effective_at=$1", day)
	worker, credential := focusExportWorker(t, pool, func() time.Time { return today.Add(time.Hour) })
	type exported struct {
		Revision     int
		Completeness struct {
			Included int  `json:"included_attempts"`
			Gap      bool `json:"ingestion_gap"`
		}
	}
	manifests := make(chan exported, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			var manifest exported
			if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
				t.Error(err)
				return
			}
			manifests <- manifest
		}
	}))
	defer receiver.Close()
	id := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,credential_id,enabled,etag,created_by,created_at) VALUES($1,'focus','s3',$2,ARRAY['focus'],'csv_gzip','{"cost_basis":"charge"}',$3,true,$1,$4,$5)`, id, receiver.URL+"/focus", credential, fixture.ownerID, day)
	wantManifest := func(revision, included int, gap bool) {
		t.Helper()
		if _, err := worker.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case m := <-manifests:
			if m.Revision != revision || m.Completeness.Included != included || m.Completeness.Gap != gap {
				t.Fatalf("revision %d: %+v", revision, m)
			}
		default:
			t.Fatalf("missing revision %d", revision)
		}
	}
	wantManifest(1, 0, false)
	mustExec(t, pool, "UPDATE olp.focus_datasets SET delivered_at=now()-interval '2 hours'")
	mustExec(t, pool, "UPDATE olp.export_sinks SET enabled=false")
	event, err := usage.NewAccountingEvent(fixture.event(fixture.attempt(1)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(t.Context(), pool, event); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, "UPDATE olp.export_sinks SET enabled=true")
	wantManifest(2, 1, false)
	mustExec(t, pool, "UPDATE olp.focus_datasets SET delivered_at=now()-interval '2 hours'")
	mustExec(t, pool, `INSERT INTO olp.request_metadata_ingestion_gaps(id,gateway_instance,reason,event_count,first_observed_at,last_observed_at,reported_at) VALUES(gen_random_uuid(),'test','fixture',1,$1,$1,$1)`, fixture.observedAt)
	mustExec(t, pool, `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('retention.usage_days','1',gen_random_uuid(),$1) ON CONFLICT(key) DO UPDATE SET value='1'`, fixture.ownerID)
	if _, err := retention.RunMaintenance(t.Context(), pool, today.Add(12*time.Hour), maintenancePurges()); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, "UPDATE olp.settings SET value='3' WHERE key='retention.usage_days'")
	wantManifest(3, 0, true)
}

func TestFocusReportsUncertainBillingWithoutAddingCharges(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day := today.AddDate(0, 0, -1)
	fixture.observedAt = day.Add(time.Hour)
	attempt := fixture.attempt(1)
	attempt.Usage = &usage.AttemptUsage{Evidence: usage.EvidenceUnobservedUncertain}
	event := fixture.event(attempt)
	event.UsageComplete = false
	accepted, err := usage.NewAccountingEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(t.Context(), pool, accepted); err != nil {
		t.Fatal(err)
	}
	type report struct {
		Basis        string `json:"cost_basis"`
		Completeness struct {
			Included   int `json:"included_attempts"`
			Incomplete int `json:"incomplete_attempts"`
		}
		Metadata struct {
			Recency struct {
				Complete bool `json:"DatasetInstanceComplete"`
			}
		}
		Parts []struct{ Rows int }
	}
	manifests := make(chan report, 2)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			var m report
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				t.Error(err)
				return
			}
			manifests <- m
		}
	}))
	defer receiver.Close()
	worker, credential := focusExportWorker(t, pool, func() time.Time { return today.Add(12 * time.Hour) })
	for _, basis := range []string{"cost", "charge"} {
		mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,credential_id,enabled,etag,created_by,created_at)
  VALUES($1,$2,'s3',$3,ARRAY['focus'],'csv_gzip',jsonb_build_object('cost_basis',$2::text),$4,true,$1,$5,$6)`, uuid.NewString(), basis, receiver.URL+"/"+basis, credential, fixture.ownerID, day)
	}
	if _, err := worker.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(manifests)
	if len(manifests) != 2 {
		t.Fatalf("exported %d manifests, want both bases", len(manifests))
	}
	for m := range manifests {
		if m.Completeness.Included != 0 || m.Completeness.Incomplete != 1 || m.Metadata.Recency.Complete || len(m.Parts) != 1 || m.Parts[0].Rows != 0 {
			t.Errorf("%s manifest: %+v", m.Basis, m)
		}
	}
}

func TestFocusPendingIncludesUnclaimedDates(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	backfill, recent := uuid.NewString(), uuid.NewString()
	cutoff := time.Date(2026, 5, 7, 2, 0, 0, 0, time.UTC)
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,settings,enabled,etag,created_by,created_at) VALUES
 ($1,'backfill','s3','s3://fixture/data',ARRAY['focus'],'csv_gzip',jsonb_build_object('start_date',$4::date-6),true,$1,$3,$4),
 ($2,'recent','s3','s3://fixture/data',ARRAY['focus'],'csv_gzip','{}',true,$2,$3,$4::date-2),
 (gen_random_uuid(),'disabled','s3','s3://fixture/data',ARRAY['focus'],'csv_gzip','{}',false,gen_random_uuid(),$3,$4::date-6)`, backfill, recent, owner, cutoff)
	check := func(at time.Time, wantBackfill, wantRecent int) {
		t.Helper()
		worker := focus.Worker{Pool: pool, Now: func() time.Time { return at }}
		collector := metric.Collector(func() []prometheus.Metric { return worker.Metrics(t.Context()) })
		want := fmt.Sprintf(`# HELP olp_focus_pending_datasets FOCUS datasets awaiting delivery or restatement per sink.
# TYPE olp_focus_pending_datasets gauge
olp_focus_pending_datasets{sink="%s"} %d
olp_focus_pending_datasets{sink="%s"} %d
`, backfill, wantBackfill, recent, wantRecent)
		if err := testutil.CollectAndCompare(collector, strings.NewReader(want), "olp_focus_pending_datasets"); err != nil {
			t.Errorf("pending at %s: %v", at, err)
		}
	}
	check(cutoff.Add(-time.Second), 5, 1)
	check(cutoff, 6, 2)
	mustExec(t, pool, `INSERT INTO olp.focus_datasets(sink_id,charge_date,delivered_at,revision,dirty_version)
 SELECT $1,$2::date-n,now(),1,0 FROM generate_series(3,6) n`, backfill, cutoff)
	check(cutoff, 2, 2)
	mustExec(t, pool, `INSERT INTO olp.focus_datasets(sink_id,charge_date,last_error_code) VALUES
 ($1,$3::date-2,'failure'),($2,$3::date-1,'failure')`, backfill, recent, cutoff)
	check(cutoff, 2, 2)
	mustExec(t, pool, `INSERT INTO olp.focus_dirty_days(day,version) VALUES($1::date-3,1)`, cutoff)
	check(cutoff.Add(-time.Second), 2, 1)
	mustExec(t, pool, `UPDATE olp.export_sinks SET settings=jsonb_build_object('start_date',$2::date-1) WHERE id=$1`, backfill, cutoff)
	check(cutoff, 1, 2)
	mustExec(t, pool, `UPDATE olp.export_sinks SET enabled=false WHERE id=$1`, backfill)
	check(cutoff, 2, 2)
}

func TestFocusHistoryAndPendingMetricsAcrossRetentionChanges(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day := today.AddDate(0, 0, -3)
	sink := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,enabled,etag,created_by,created_at) VALUES($1,'focus','s3','s3://fixture/data',ARRAY['focus'],'csv_gzip',true,$1,$2,$3::date-1)`, sink, fixture.ownerID, day)
	mustExec(t, pool, `INSERT INTO olp.focus_dirty_days(day,version) VALUES($1,7),($1::date-1,8)`, day)
	mustExec(t, pool, `INSERT INTO olp.focus_datasets(sink_id,charge_date,delivered_at,revision,dirty_version) VALUES($1,$2,now(),1,7),($1,$2::date-1,now(),1,5)`, sink, day)
	client := managementHTTPAs(t, pool, fixture.ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		focus.NewAPI(server).Register(mux)
	})
	worker := focus.Worker{Pool: pool, Now: func() time.Time { return today.Add(12 * time.Hour) }}
	check := func(pending int64, latestCurrent bool) {
		t.Helper()
		result := expectStatus(t, "list FOCUS history", client.call(t, http.MethodGet, "/api/v1/observability/sinks/"+sink+"/focus-datasets", "", ""), http.StatusOK)
		var list struct{ Items []struct{ Current bool } }
		if err := json.Unmarshal(result.body, &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 2 || list.Items[0].Current != latestCurrent || list.Items[1].Current {
			t.Fatalf("unexpected dataset statuses: %s", result.body)
		}
		samples := worker.Metrics(t.Context())
		var total float64
		for _, sample := range samples {
			var value dto.Metric
			if err := sample.Write(&value); err != nil {
				t.Fatal(err)
			}
			total += value.GetGauge().GetValue()
		}
		if total != float64(pending) {
			t.Errorf("pending=%g, want %d", total, pending)
		}
	}
	check(3, true)
	mustExec(t, pool, `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('retention.usage_days','1',gen_random_uuid(),$1) ON CONFLICT(key) DO UPDATE SET value='1'`, fixture.ownerID)
	if _, err := worker.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(0, true)
	mustExec(t, pool, "UPDATE olp.settings SET value='10' WHERE key='retention.usage_days'")
	check(3, true)

	schedule := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.commitment_schedules(id,provider_id,provider_revision_id,provider_name,provider_kind,amount,currency,period,effective_at)
 VALUES($1,$2,gen_random_uuid(),'fixture','openai_compatible',10,'USD','month',$3)`, schedule, fixture.providerID, day)
	mustExec(t, pool, `INSERT INTO olp.commitment_periods(schedule_id,bucket_start,bucket_end,amount)
 VALUES($1,$2,now()-interval '1 hour',10)`, schedule, day)
	mustExec(t, pool, `UPDATE olp.focus_datasets fd SET commitment_totals='{"provisional":true}',dirty_version=dd.version
 FROM olp.focus_dirty_days dd WHERE fd.charge_date=dd.day AND fd.sink_id=$1 AND fd.charge_date=$2`, sink, day)
	check(3, true)
	mustExec(t, pool, `UPDATE olp.commitment_periods SET bucket_end=now()-interval '2 hours' WHERE schedule_id=$1`, schedule)
	check(4, false)
	mustExec(t, pool, `UPDATE olp.export_sinks SET settings=jsonb_build_object('start_date',$2::date+1) WHERE id=$1`, sink, day)
	check(2, true)
	mustExec(t, pool, `UPDATE olp.export_sinks SET enabled=false,settings='{}' WHERE id=$1`, sink)
	check(1, true)
}
