//go:build integration

package integration_test

import (
	"encoding/csv"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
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

func TestRequestListExportAndDetailProjections(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	fixture := newUsageFixture(t, pool)

	attempt1 := fixture.attempt(1)
	attempt1.Usage.ContainerSessions = map[string]int64{"1g": 2}
	ev1 := fixture.event(attempt1)
	ev1.Attribution = map[string]string{"session": "sess-alpha", "team": "platform"}
	ev1.GuardrailDecisions = []guardrail.Evidence{{
		GuardrailID: "grd-pii",
		Revision:    "1",
		Phase:       guardrail.Input,
		Action:      guardrail.Block,
		Outcome:     guardrail.Passed,
		LatencyMS:   3,
	}}
	rec1, err := usage.NewAccountingEvent(ev1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, rec1); err != nil {
		t.Fatal(err)
	}

	ev2 := fixture.event(fixture.attempt(1))
	ev2.Attribution = map[string]string{"session": "sess-beta", "team": "billing"}
	rec2, err := usage.NewAccountingEvent(ev2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.PersistEvent(ctx, pool, rec2); err != nil {
		t.Fatal(err)
	}

	// ListRequests filters by attribution in WHERE while returning lean RequestListItem rows.
	items, next, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		AttributionKey:   new("session"),
		AttributionValue: new("sess-alpha"),
		Projects:         reports.AllProjects(),
	}, nil, 50)
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if next != nil || len(items) != 1 || items[0].ID != ev1.RequestID {
		t.Fatalf("ListRequests = %+v (next=%v), want single item %s", items, next, ev1.RequestID)
	}
	rawList, err := json.Marshal(items[0])
	if err != nil {
		t.Fatalf("marshal list item: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawList, &decoded); err != nil {
		t.Fatalf("unmarshal list item: %v", err)
	}
	for _, omitted := range []string{"attribution", "guardrail_decisions", "container_sessions"} {
		if _, exists := decoded[omitted]; exists {
			t.Errorf("ListRequests JSON unexpectedly included %q", omitted)
		}
	}

	// ReadRequestExport + RequestCSV preserves session_id and container_sessions without reading guardrail_decisions.
	exportRows, err := reports.ReadRequestExport(ctx, pool, reports.RequestFilters{
		AttributionKey:   new("session"),
		AttributionValue: new("sess-alpha"),
		Projects:         reports.AllProjects(),
	})
	if err != nil {
		t.Fatalf("ReadRequestExport: %v", err)
	}
	if len(exportRows) != 1 || exportRows[0].SessionID != "sess-alpha" || exportRows[0].ContainerSessions["1g"] != 2 {
		t.Fatalf("ReadRequestExport = %+v", exportRows)
	}
	csvBytes, err := reports.RequestCSV(exportRows)
	if err != nil {
		t.Fatalf("RequestCSV: %v", err)
	}
	parsed, err := csv.NewReader(strings.NewReader(string(csvBytes))).ReadAll()
	if err != nil || len(parsed) != 2 {
		t.Fatalf("parse CSV: rows=%d err=%v", len(parsed), err)
	}
	sessionIdx := slices.Index(parsed[0], "session_id")
	containerIdx := slices.Index(parsed[0], "container_sessions")
	if sessionIdx < 0 || containerIdx < 0 {
		t.Fatalf("missing expected CSV columns in header: %v", parsed[0])
	}
	if parsed[1][sessionIdx] != "sess-alpha" {
		t.Fatalf("CSV session_id = %q, want sess-alpha", parsed[1][sessionIdx])
	}
	if parsed[1][containerIdx] != `{"1g":2}` {
		t.Fatalf("CSV container_sessions = %q, want {\"1g\":2}", parsed[1][containerIdx])
	}

	// GetRequest still returns full attribution, guardrail_decisions, and container_sessions.
	detail, err := reports.GetRequest(ctx, pool, ev1.RequestID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if detail.Attribution["session"] != "sess-alpha" || detail.Attribution["team"] != "platform" {
		t.Fatalf("GetRequest attribution = %+v", detail.Attribution)
	}
	if len(detail.GuardrailDecisions) != 1 || detail.GuardrailDecisions[0].GuardrailID != "grd-pii" {
		t.Fatalf("GetRequest guardrail_decisions = %+v", detail.GuardrailDecisions)
	}
	if detail.ContainerSessions["1g"] != 2 {
		t.Fatalf("GetRequest container_sessions = %+v", detail.ContainerSessions)
	}
}
