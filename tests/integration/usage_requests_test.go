//go:build integration

package integration_test

import (
	"encoding/csv"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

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
		var enriched int
		err = pool.QueryRow(ctx, `SELECT count(*) FROM olp.export_records
            WHERE source_id IN ($1::uuid,$2::uuid)
            AND payload->>'provider_kind'='openai_compatible'
            AND payload->>'operation'='generation'
            AND (payload->>'input_tokens')::bigint=$3
            AND (payload->>'output_tokens')::bigint=$4`,
			event.RequestID, event.Attempts[0].ID, event.InputTokens, event.OutputTokens).Scan(&enriched)
		if err != nil || enriched != 2 {
			t.Fatalf("enriched %d/2 request and attempt payloads: %v", enriched, err)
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
	if next != nil || len(items) != 1 || items[0].ID != ev1.RequestID || items[0].SessionID == nil || *items[0].SessionID != "sess-alpha" {
		t.Fatalf("ListRequests = %+v (next=%v), want single item %s with session sess-alpha", items, next, ev1.RequestID)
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
	if len(exportRows) != 1 || exportRows[0].SessionID == nil || *exportRows[0].SessionID != "sess-alpha" || exportRows[0].ContainerSessions["1g"] != 2 {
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

func TestSessionTagsAndFeedbackExport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	var firstID string
	for _, session := range []string{"east", "west"} {
		event := f.event(f.attempt(1))
		event.Attribution = map[string]string{"team": "ops", "session": session}
		record, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.PersistEvent(ctx, pool, record); err != nil {
			t.Fatal(err)
		}
		if session == "east" {
			firstID = event.RequestID
		}
	}
	filters := reports.RequestFilters{
		Projects:         reports.OnlyProjects(f.projectID),
		Attributions:     []reports.AttributionFilter{{Key: "team", Value: new("ops")}, {Key: "region"}},
		AttributionMatch: reports.AttributionMatchAny,
	}
	summary, err := reports.ReadSessionSummary(ctx, pool, "east", filters)
	if err != nil || summary.RequestCount != 1 {
		t.Fatalf("session summary included another session or failed: %+v, %v", summary, err)
	}
	telemetry, err := reports.ReadTelemetry(ctx, pool, reports.Filters{
		Start: f.observedAt.Add(-time.Minute), End: f.observedAt.Add(time.Minute),
		Projects: filters.Projects, SessionID: new("east"), Attributions: filters.Attributions, AttributionMatch: filters.AttributionMatch,
	}, reports.GranularityHour, time.Now())
	if err != nil || telemetry.Summary.RequestCount != 1 || len(telemetry.Items) != 1 {
		t.Fatalf("session telemetry = %+v, %v", telemetry, err)
	}
	target, err := reports.LookupRequestByID(ctx, pool, firstID)
	if err != nil {
		t.Fatal(err)
	}
	input, err := (reports.CreateFeedbackInput{Value: new(2.5)}).Validate()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reports.InsertFeedback(ctx, pool, target, input, &f.ownerID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO olp.request_captured_payloads (request_id,input,output,tool_calls,byte_size,expires_at) VALUES ($1,$2::jsonb,'redacted refund approved',$3::jsonb,64,now()+interval '1 minute')`,
		firstID, `{"messages":[{"role":"user","content":"please issue a refund"}]}`, `[{"name":"lookup_invoice","arguments":{"id":"inv-42"}}]`)

	detail, err := reports.GetRequest(ctx, pool, firstID)
	if err != nil || !detail.LocalPayloadAvailable || detail.LocalPayloadExpiresAt == nil {
		t.Fatalf("GetRequest with active local payload = (%+v, %v), want LocalPayloadAvailable=true", detail, err)
	}
	payload, err := reports.ReadRequestPayload(ctx, pool, firstID)
	if err != nil || payload.RequestID != firstID || payload.Output == nil || *payload.Output != "redacted refund approved" {
		t.Fatalf("ReadRequestPayload = (%+v, %v)", payload, err)
	}
	searched, _, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		Projects: reports.OnlyProjects(f.projectID),
		Search:   new("refund"),
	}, nil, 10)
	if err != nil || len(searched) != 1 || searched[0].ID != firstID {
		t.Fatalf("ListRequests search=refund = (%+v, %v), want [%s]", searched, err, firstID)
	}
	toolSearched, _, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		Projects: reports.OnlyProjects(f.projectID),
		Search:   new("lookup_invoice"),
	}, nil, 10)
	if err != nil || len(toolSearched) != 1 || toolSearched[0].ID != firstID {
		t.Fatalf("ListRequests search=lookup_invoice = (%+v, %v), want [%s]", toolSearched, err, firstID)
	}
	withPayload, _, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		Projects:   reports.OnlyProjects(f.projectID),
		HasPayload: new(true),
	}, nil, 10)
	if err != nil || len(withPayload) != 1 || withPayload[0].ID != firstID {
		t.Fatalf("ListRequests has_payload=true = (%+v, %v), want [%s]", withPayload, err, firstID)
	}

	filters.FeedbackMin = new(2.0)
	data, err := reports.ReadRequestJSONLExport(ctx, pool, filters, reports.JSONLFormatEvalRecord)
	if err != nil {
		t.Fatal(err)
	}
	var row struct {
		RequestID string `json:"request_id"`
		Output    string `json:"output"`
		Feedback  struct {
			Entries []reports.FeedbackEntry `json:"entries"`
		} `json:"feedback"`
	}
	if err := json.Unmarshal(data, &row); err != nil || row.RequestID != firstID || row.Output != "redacted refund approved" || len(row.Feedback.Entries) != 1 || row.Feedback.Entries[0].Value != 2.5 {
		t.Fatalf("filtered export = %q, %v", data, err)
	}
	mustExec(t, pool, `UPDATE olp.request_captured_payloads SET expires_at = now() - interval '1 second' WHERE request_id=$1`, firstID)
	expiredDetail, err := reports.GetRequest(ctx, pool, firstID)
	if err != nil || expiredDetail.LocalPayloadAvailable || expiredDetail.LocalPayloadExpiresAt == nil {
		t.Fatalf("GetRequest with expired payload = (%+v, %v), want LocalPayloadAvailable=false with expiry timestamp", expiredDetail, err)
	}
	if _, err := reports.ReadRequestPayload(ctx, pool, firstID); err == nil {
		t.Fatalf("ReadRequestPayload returned an expired payload")
	}
	expiredSearch, _, err := reports.ListRequests(ctx, pool, reports.RequestFilters{
		Projects: reports.OnlyProjects(f.projectID),
		Search:   new("refund"),
	}, nil, 10)
	if err != nil || len(expiredSearch) != 0 {
		t.Fatalf("ListRequests search returned expired payload: %+v, %v", expiredSearch, err)
	}
	data, err = reports.ReadRequestJSONLExport(ctx, pool, filters, reports.JSONLFormatEvalRecord)
	if err != nil || !strings.Contains(string(data), `"payload_available":false`) || strings.Contains(string(data), "redacted") {
		t.Fatalf("expired capture in export: %s, %v", data, err)
	}
}
