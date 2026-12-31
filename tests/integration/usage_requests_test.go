//go:build integration

package integration_test

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/reports"
	reportsadmin "github.com/tyk-swe/olp/internal/usage/reports/admin"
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
	byProject, err := reports.ReadTelemetryBreakdown(ctx, pool, reports.Filters{
		Start: f.observedAt.Add(-time.Minute), End: f.observedAt.Add(time.Minute),
		Projects: filters.Projects,
	}, reports.DimensionProject, 10, time.Now())
	if err != nil || len(byProject.Items) != 1 || byProject.Items[0].Dimension != f.projectID || byProject.Items[0].RequestCount != 2 {
		t.Fatalf("project telemetry = %+v, %v", byProject, err)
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
	exported, err := reports.ReadRequestJSONLExport(ctx, pool, filters, reports.JSONLFormatEvalRecord, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(exported.PayloadReads) != 1 || exported.PayloadReads[0].RequestID != firstID || exported.PayloadReads[0].ProjectID == nil || *exported.PayloadReads[0].ProjectID != f.projectID {
		t.Fatalf("PayloadReads = %+v, want [%s/%s]", exported.PayloadReads, firstID, f.projectID)
	}
	var row struct {
		RequestID string `json:"request_id"`
		Output    string `json:"output"`
		Feedback  struct {
			Entries []reports.FeedbackEntry `json:"entries"`
		} `json:"feedback"`
	}
	if err := json.Unmarshal(exported.Data, &row); err != nil || row.RequestID != firstID || row.Output != "redacted refund approved" || len(row.Feedback.Entries) != 1 || row.Feedback.Entries[0].Value != 2.5 {
		t.Fatalf("filtered export = %q, %v", exported.Data, err)
	}
	metaOnly, err := reports.ReadRequestJSONLExport(ctx, pool, filters, reports.JSONLFormatEvalRecord, false)
	if err != nil || len(metaOnly.PayloadReads) != 0 || !strings.Contains(string(metaOnly.Data), `"payload_available":false`) || strings.Contains(string(metaOnly.Data), "redacted") {
		t.Fatalf("metadata-only export = (%s, %+v, %v)", metaOnly.Data, metaOnly.PayloadReads, err)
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
	expiredExport, err := reports.ReadRequestJSONLExport(ctx, pool, filters, reports.JSONLFormatEvalRecord, true)
	if err != nil || len(expiredExport.PayloadReads) != 0 || !strings.Contains(string(expiredExport.Data), `"payload_available":false`) || strings.Contains(string(expiredExport.Data), "redacted") {
		t.Fatalf("expired capture in export: %s, %+v, %v", expiredExport.Data, expiredExport.PayloadReads, err)
	}
}

func TestRetainedGuardrailAndFeedbackAnalytics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	event := f.event(f.attempt(1))
	event.GuardrailDecisions = []guardrail.Evidence{
		{GuardrailID: "pii", Revision: "v1", Phase: guardrail.Input, Action: guardrail.Block, Outcome: guardrail.Monitored, Categories: []string{"email"}, LatencyMS: 7},
		{GuardrailID: "other", Revision: "v1", Phase: guardrail.Output, Action: guardrail.Block, Outcome: guardrail.Passed, LatencyMS: 3},
	}
	record, err := usage.NewAccountingEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ingest.PersistEvent(ctx, pool, record); err != nil {
		t.Fatal(err)
	}
	target, err := reports.LookupRequestByID(ctx, pool, event.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []reports.ValidatedFeedback{{Value: 4, Weight: 1, Source: "test"}, {Value: -2, Weight: 0.5, Source: "test"}} {
		value.Metadata = json.RawMessage("{}")
		if _, err := reports.InsertFeedback(ctx, pool, target, value, &f.ownerID); err != nil {
			t.Fatal(err)
		}
	}
	filters := reports.Filters{Projects: reports.OnlyProjects(f.projectID), Start: f.observedAt.Add(-time.Minute), End: f.observedAt.Add(time.Minute)}
	now := time.Now()
	fb, err := reports.ReadFeedback(ctx, pool, filters, reports.GranularityHour, now)
	if err != nil || fb.Summary.RatedRequestCount != 1 || fb.Summary.FeedbackCount != 2 || fb.Summary.WeightedScore == nil || *fb.Summary.WeightedScore != 2 || len(fb.Items) != 1 || fb.Distribution.NegativeCount != 1 || fb.Distribution.PositiveCount != 1 {
		t.Fatalf("feedback = %+v, %v", fb, err)
	}
	for _, dimension := range []reports.Dimension{reports.DimensionProject, reports.DimensionModel} {
		result, err := reports.ReadFeedbackBreakdown(ctx, pool, filters, dimension, 10, now)
		if err != nil || len(result.Items) != 1 || result.Items[0].RatedRequestCount != 1 || result.Items[0].FeedbackCount != 2 {
			t.Fatalf("feedback by %s = %+v, %v", dimension, result, err)
		}
	}
	g := reports.GuardrailAnalyticsFilters{Filters: filters}
	report, err := reports.ReadGuardrailAnalytics(ctx, pool, g, reports.GranularityDay, now)
	if err != nil || len(report.Items) != 1 || report.Summary.EvaluatedRequestCount != 1 || report.Summary.DecisionCount != 2 || report.Summary.TriggerRate != 1 || report.Summary.MeanLatencyMS == nil || *report.Summary.MeanLatencyMS != 5 {
		t.Fatalf("decisions = %+v, %v", report, err)
	}
	g.Outcome = new("monitored")
	categories, err := reports.ReadGuardrailAnalyticsBreakdown(ctx, pool, g, reports.GuardrailDimensionCategory, 10, now)
	if err != nil || len(categories.Items) != 1 || categories.Items[0].Dimension != "email" || categories.Items[0].DecisionCount != 1 {
		t.Fatalf("filtered categories = %+v, %v", categories, err)
	}
	// Both predicates must be true of the same decision.
	for id, want := range map[string]int{"pii": 1, "other": 0} {
		rows, _, err := reports.ListRequests(ctx, pool, reports.RequestFilters{Projects: filters.Projects, GuardrailID: &id, GuardrailOutcome: g.Outcome}, nil, 10)
		if err != nil || len(rows) != want {
			t.Fatalf("monitored %s = %+v, %v", id, rows, err)
		}
	}
	g.Projects = reports.OnlyProjects()
	empty, err := reports.ReadGuardrailAnalytics(ctx, pool, g, reports.GranularityHour, now)
	if err != nil || len(empty.Items) != 0 || empty.Summary.DecisionCount != 0 {
		t.Fatalf("empty scope = %+v, %v", empty, err)
	}
}

func TestRequestJSONLExportPayloadGatingAndAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)

	const canary = "PAYLOAD_CANARY_12345"
	withPayload := f.event(f.attempt(1))
	withoutPayload := f.event(f.attempt(1))
	for _, ev := range []*usage.Event{withPayload, withoutPayload} {
		rec, err := usage.NewAccountingEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.PersistEvent(ctx, pool, rec); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(t, pool, `INSERT INTO olp.request_captured_payloads (request_id,input,output,tool_calls,byte_size,expires_at)
		VALUES ($1,$2::jsonb,$3,$4::jsonb,128,now()+interval '5 minutes')`,
		withPayload.RequestID,
		`{"messages":[{"role":"user","content":"prompt `+canary+`"}]}`,
		"assistant "+canary,
		`[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]`,
	)

	viewerID := uuid.NewString()
	developerID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users (id,email,display_name,role,etag) VALUES ($1::uuid,$1::text||'@example.com','Viewer','viewer',$1::uuid)`, viewerID)
	mustExec(t, pool, `INSERT INTO olp.users (id,email,display_name,role,etag) VALUES ($1::uuid,$1::text||'@example.com','Developer','developer',$1::uuid)`, developerID)

	baseClient := managementHTTP(t, pool, func(mux *http.ServeMux, s *access.Server, _ managementSecurity) {
		(&reportsadmin.API{Access: s}).Register(mux)
	})
	ownerClient := baseClient.as(t, f.ownerID)
	developerClient := baseClient.as(t, developerID)
	viewerClient := baseClient.as(t, viewerID)

	identityClient := identityHTTP(t, pool, f.ownerID)
	createToken := func(name string, scopes []string) *managementClient {
		t.Helper()
		body := string(encoded(t, map[string]any{
			"name":       name,
			"scopes":     scopes,
			"expires_at": time.Now().Add(time.Hour),
		}))
		created := expectStatus(t, "create "+name, identityClient.call(t, http.MethodPost, "/api/v1/management-tokens", "", body), http.StatusCreated)
		var tok struct{ Secret string }
		if err := json.Unmarshal(created.body, &tok); err != nil || tok.Secret == "" {
			t.Fatalf("create %s: invalid token response %q: %v", name, created.body, err)
		}
		return &managementClient{server: baseClient.server, bearer: tok.Secret}
	}
	usageOnlyToken := createToken("usage-only-token", []string{"usage"})
	payloadToken := createToken("usage-and-payloads-token", []string{"usage", "read_payloads"})

	auditCount := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM olp.audit WHERE action='request.payload.read' AND resource_id=$1 AND project_id=$2`,
			withPayload.RequestID, f.projectID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Callers without read_payloads: 403 on payload read and search, metadata-only 200 on JSONL export with zero audits.
	for _, tc := range []struct {
		name   string
		client *managementClient
	}{
		{"viewer session", viewerClient},
		{"usage-only token", usageOnlyToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectStatus(t, "payload endpoint", tc.client.call(t, http.MethodGet, "/api/v1/requests/"+withPayload.RequestID+"/payload", "", ""), http.StatusForbidden)
			expectStatus(t, "search jsonl", tc.client.call(t, http.MethodGet, "/api/v1/requests/export.jsonl?search="+canary, "", ""), http.StatusForbidden)
			for _, format := range []string{"eval_record", "openai_messages"} {
				res := expectStatus(t, "export "+format, tc.client.call(t, http.MethodGet, "/api/v1/requests/export.jsonl?has_payload=true&format="+format, "", ""), http.StatusOK)
				body := string(res.body)
				if strings.Contains(body, canary) {
					t.Fatalf("%s format=%s leaked payload canary: %s", tc.name, format, body)
				}
				if !strings.Contains(body, withPayload.RequestID) || !strings.Contains(body, `"payload_available":false`) {
					t.Fatalf("%s format=%s expected metadata row with payload_available:false, got: %s", tc.name, format, body)
				}
				if format == "openai_messages" && !strings.Contains(body, `"messages":[]`) {
					t.Fatalf("%s format=openai_messages expected empty messages, got: %s", tc.name, body)
				}
			}
			if got := auditCount(); got != 0 {
				t.Fatalf("%s unexpectedly recorded %d request.payload.read audits", tc.name, got)
			}
		})
	}

	// Callers with read_payloads receive retained payloads and record request.payload.read audits.
	expectedAudits := 0
	for _, tc := range []struct {
		name   string
		client *managementClient
	}{
		{"developer session", developerClient},
		{"owner session", ownerClient},
		{"usage+read_payloads token", payloadToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, format := range []string{"eval_record", "openai_messages"} {
				res := expectStatus(t, "export "+format, tc.client.call(t, http.MethodGet, "/api/v1/requests/export.jsonl?has_payload=true&format="+format, "", ""), http.StatusOK)
				body := string(res.body)
				if !strings.Contains(body, `"payload_available":true`) || !strings.Contains(body, canary) {
					t.Fatalf("%s format=%s expected retained payload with canary, got: %s", tc.name, format, body)
				}
				expectedAudits++
				if got := auditCount(); got != expectedAudits {
					t.Fatalf("%s format=%s audit count = %d, want %d", tc.name, format, got, expectedAudits)
				}
			}
			// Exporting only requests without retained payloads must not add a spurious audit row.
			noPayloadRes := expectStatus(t, "export has_payload=false", tc.client.call(t, http.MethodGet, "/api/v1/requests/export.jsonl?has_payload=false&format=eval_record", "", ""), http.StatusOK)
			if !strings.Contains(string(noPayloadRes.body), withoutPayload.RequestID) || strings.Contains(string(noPayloadRes.body), canary) {
				t.Fatalf("%s has_payload=false unexpected body: %s", tc.name, noPayloadRes.body)
			}
			if got := auditCount(); got != expectedAudits {
				t.Fatalf("%s has_payload=false added spurious audit: got %d, want %d", tc.name, got, expectedAudits)
			}
		})
	}
}
