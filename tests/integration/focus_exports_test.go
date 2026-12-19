//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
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
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/export/focus"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/metric"
	"github.com/tyk-swe/olp/internal/platform/secrets"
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
