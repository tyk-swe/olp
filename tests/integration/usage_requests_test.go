//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/reports"
	reportsadmin "github.com/tyk-swe/olp/internal/usage/reports/admin"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestRequestDetailKeepsTheObservedCacheLookupReason(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	event := fixture.event(fixture.attempt(1))
	event.CacheResult, event.CacheLookupReason = "bypass", usage.CacheLookupUnavailable
	record, err := usage.NewAccountingEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []ingest.PersistOutcome{ingest.PersistOutcomePersisted, ingest.PersistOutcomeDuplicate} {
		if result, err := ingest.PersistEvent(ctx, pool, record); err != nil || result.Outcome != want {
			t.Fatalf("delivery outcome=%v error=%v, want %v", result.Outcome, err, want)
		}
	}
	altered := *event
	altered.CacheLookupReason = usage.CacheLookupNoStore
	conflict, err := usage.NewAccountingEvent(&altered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, conflict); !errors.Is(err, usage.ErrInvalidEvent) {
		t.Fatalf("persisting an altered replay: %v", err)
	}
	legacy := fixture.event(fixture.attempt(1))
	legacy.CacheResult = "bypass"
	old, err := usage.NewAccountingEvent(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, old); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM olp.requests WHERE id=$1", event.RequestID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("requests after replay=%d, error=%v", count, err)
	}
	requestReport := requestReports(t, fixture)
	for _, tc := range []struct {
		token, id string
		status    int
		reason    usage.CacheLookupReason
	}{
		{"owner-session", event.RequestID, http.StatusOK, usage.CacheLookupUnavailable},
		{"owner-session", legacy.RequestID, http.StatusOK, ""},
		{"other-project-session", event.RequestID, http.StatusNotFound, ""},
	} {
		status, body := requestReport(tc.token, "/"+tc.id)
		if status != tc.status {
			t.Fatalf("request detail status=%d, want %d: %s", status, tc.status, body)
		}
		if tc.status == http.StatusOK {
			var detail struct {
				Result string                  `json:"cache_result"`
				Reason usage.CacheLookupReason `json:"cache_lookup_reason"`
			}
			if err := json.Unmarshal(body, &detail); err != nil || detail.Result != "bypass" || detail.Reason != tc.reason {
				t.Fatalf("unexpected cache detail: %s (decode error: %v)", body, err)
			}
		} else if bytes.Contains(body, []byte(usage.CacheLookupUnavailable)) {
			t.Fatalf("another project saw the reason: %s", body)
		}
	}
}

func TestRequestDetailKeepsProviderRequestIDsOnReplayAndWithinProject(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	failed, succeeded := fixture.attempt(1), fixture.attempt(2)
	failureStatus := http.StatusServiceUnavailable
	failed.StatusCode, failed.Committed = &failureStatus, false
	failed.Usage = &usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete}
	failed.ProviderRequestID, succeeded.ProviderRequestID = "req_Unavailable123", "req_Served456"
	event := fixture.event(failed, succeeded)
	requestReport := requestReports(t, fixture)

	record, err := usage.NewAccountingEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []ingest.PersistOutcome{ingest.PersistOutcomePersisted, ingest.PersistOutcomeDuplicate} {
		if result, err := ingest.PersistEvent(t.Context(), pool, record); err != nil || result.Outcome != want {
			t.Fatalf("delivery outcome=%v error=%v, want %v", result.Outcome, err, want)
		}
	}
	altered := *event
	replacement := failed
	replacement.ID, replacement.ProviderRequestID = uuid.NewString(), succeeded.ProviderRequestID
	altered.Attempts = []usage.Attempt{replacement, succeeded}
	conflict, err := usage.NewAccountingEvent(&altered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(t.Context(), pool, conflict); !errors.Is(err, usage.ErrInvalidEvent) {
		t.Fatalf("persisting an altered replay: %v", err)
	}

	status, body := requestReport("owner-session", "/"+event.RequestID)
	var detail reports.RequestDetail
	if err := json.Unmarshal(body, &detail); status != http.StatusOK || err != nil || detail.ID != event.RequestID || len(detail.Attempts) != 2 {
		t.Fatalf("unexpected request detail: %d %s (decode error: %v)", status, body, err)
	}
	for i, want := range []usage.Attempt{failed, succeeded} {
		got := detail.Attempts[i]
		if got.ID != want.ID || got.ProviderRequestID == nil || *got.ProviderRequestID != want.ProviderRequestID {
			t.Fatalf("attempt %d changed after replay: %s", i+1, body)
		}
	}
	for _, tc := range []struct {
		token, path string
		status      int
	}{
		{"other-project-session", "/" + event.RequestID, http.StatusNotFound},
		{"owner-session", "", http.StatusOK},
		{"owner-session", "/export.csv", http.StatusOK},
	} {
		status, body := requestReport(tc.token, tc.path)
		if status != tc.status || bytes.Contains(body, []byte(failed.ProviderRequestID)) || bytes.Contains(body, []byte(succeeded.ProviderRequestID)) {
			t.Fatalf("%s %s returned %d and %s", tc.token, tc.path, status, body)
		}
	}
}

func requestReports(t *testing.T, fixture usageFixture) func(string, string) (int, []byte) {
	t.Helper()
	ctx, pool := t.Context(), fixture.pool
	otherUser, otherProject := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO olp.users (id,email,display_name,role,etag,access_scope)
		VALUES ($1::uuid,'other@example.com','Other project','operator',$1::uuid,'assigned')`, otherUser); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO olp.projects (id,name,etag,created_by)
		VALUES ($1::uuid,'other',$1::uuid,$2)`, otherProject, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO olp.project_members (project_id,user_id,role,added_by)
		VALUES ($1,$2,'manager',$3)`, otherProject, otherUser, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	owner := managementHTTPAs(t, pool, fixture.ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		(&reportsadmin.API{Access: server}).Register(mux)
	})
	clients := map[string]*managementClient{
		"owner-session":         owner,
		"other-project-session": owner.as(t, otherUser),
	}
	return func(token, suffix string) (int, []byte) {
		t.Helper()
		res := clients[token].call(t, http.MethodGet, "/api/v1/requests"+suffix, "", "")
		return res.status, res.body
	}
}

func TestRequestTraceIDSurvivesAccountingAndExport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)
	mustExec(t, pool, `INSERT INTO olp.export_sinks (id,name,type,destination,streams,format,etag,created_by) VALUES (gen_random_uuid(),'trace','https','https://example.test','{requests,attempts}','json',gen_random_uuid(),$1)`, fixture.ownerID)
	mustExec(t, pool, `INSERT INTO olp.managed_export_sinks (id,name,type,destination,streams,enabled,etag,created_by) VALUES (gen_random_uuid(),'trace','https','https://example.test','{requests,attempts}',true,gen_random_uuid(),$1)`, fixture.ownerID)
	mustExec(t, pool, `INSERT INTO olp.settings(key,value,etag,updated_by) VALUES ('trace_url_template','https://traces.example.test/{trace_id}',gen_random_uuid(),$1)`, fixture.ownerID)
	for _, traceID := range []string{"240acfc943624c5b864365cdcb072056", ""} {
		event := fixture.event(fixture.attempt(1))
		event.TraceID = traceID
		record, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.PersistEvent(ctx, pool, record); err != nil {
			t.Fatal(err)
		}
		row, err := reports.GetRequest(ctx, pool, event.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		if traceID == "" {
			if row.TraceID != nil || row.TraceURL != nil {
				t.Fatalf("unexpected trace for untraced request: %v, %v", row.TraceID, row.TraceURL)
			}
		} else if row.TraceID == nil || *row.TraceID != traceID || row.TraceURL == nil || *row.TraceURL != "https://traces.example.test/"+traceID {
			t.Fatalf("request lost trace %s: %+v", traceID, row)
		}
		var total, matching int
		err = pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE payload ? 'trace_id' AND (payload->>'trace_id') IS NOT DISTINCT FROM NULLIF($3,''))
			FROM (SELECT payload FROM olp.export_records WHERE source_id IN ($1::uuid,$2::uuid)
			 UNION ALL SELECT payload FROM olp.managed_export_deliveries WHERE payload->>'request_id'=$1::uuid::text) exported`, event.RequestID, event.Attempts[0].ID, traceID).Scan(&total, &matching)
		if err != nil || total != 4 || matching != total {
			t.Fatalf("trace id in %d/%d export payloads: %v", matching, total, err)
		}
	}
}

func TestRequestExportWaitsForRetainedHTTPCompletion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,etag,created_by)
		VALUES(gen_random_uuid(),'completed','https','https://example.test','{requests}','json',gen_random_uuid(),$1)`, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.managed_export_sinks(id,name,type,destination,streams,enabled,etag,created_by)
		VALUES(gen_random_uuid(),'completed','https','https://example.test','{requests}',true,gen_random_uuid(),$1)`, f.ownerID)
	e := f.event(f.attempt(1))
	for _, outcome := range []string{"success", "failure", ""} {
		mustExec(t, pool, `INSERT INTO olp.export_sinks(id,name,type,destination,streams,format,filter,etag,created_by)
			VALUES(gen_random_uuid(),'financial-'||$2,'https','https://example.test','{metering,usage_rollups}','json',
			CASE WHEN $2='' THEN '{}'::jsonb ELSE jsonb_build_object('outcome',$2::text) END,gen_random_uuid(),$1)`, f.ownerID, outcome)
	}
	e.HTTPOutcomePending, e.Committed, e.Attempts[0].Committed, e.StatusCode = true, false, false, nil
	record, err := usage.NewAccountingEvent(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, record); err != nil {
		t.Fatal(err)
	}
	financialCounts := func(wantPending, wantSuccess int) {
		t.Helper()
		var pending, successful, total int
		err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE NOT s.filter?'outcome' AND COALESCE(p.resolved_outcome,r.outcome)='pending'),
			count(*) FILTER (WHERE s.filter->>'outcome'='success' AND COALESCE(p.resolved_outcome,r.outcome)='success'),count(*)
			FROM olp.export_records r JOIN olp.export_pending p ON p.record_id=r.id JOIN olp.export_sinks s ON s.id=p.sink_id
			WHERE r.stream IN ('usage_rollups','metering')`).Scan(&pending, &successful, &total)
		if err != nil || pending != wantPending || successful != wantSuccess || total != wantPending+wantSuccess {
			t.Fatalf("financial exports pending=%d success=%d total=%d: %v", pending, successful, total, err)
		}
	}
	financialCounts(2, 0)
	a := e.Attempts[0]
	completion := usage.HTTPCompletion{
		EventID: e.EventID, RequestID: e.RequestID, APIKeyID: e.APIKeyID, RequestStartedAt: e.RequestStartedAt,
		CompletedAt: e.RequestStartedAt.Add(time.Second), StatusCode: new(http.StatusOK), LatencyMS: 1000,
		Attempt: usage.HTTPAttemptCompletion{ID: a.ID, Ordinal: 1, ProviderID: a.ProviderID, UpstreamModel: a.UpstreamModel,
			StartedAt: a.StartedAt, CompletedAt: a.StartedAt.Add(time.Second), StatusCode: new(http.StatusOK), Committed: true, LatencyMS: 1000},
	}
	for range 2 {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := ingest.CompleteRequestHTTPTx(ctx, tx, completion); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	financialCounts(2, 2)
	var exports, successful int
	err = pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status='200' AND outcome='success') FROM (
		SELECT payload->>'status_code' AS status,outcome FROM olp.export_records WHERE source_id=$1
		UNION ALL SELECT payload->>'status_code','success' FROM olp.managed_export_deliveries WHERE payload->>'request_id'=$1::uuid::text
	) records`, e.RequestID).Scan(&exports, &successful)
	if err != nil || exports != 2 || successful != exports {
		t.Fatalf("final request exports: %d successful of %d, error %v", successful, exports, err)
	}
}
