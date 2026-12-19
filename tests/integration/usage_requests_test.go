//go:build integration

package integration_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/tests/harness"
)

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
