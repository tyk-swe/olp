//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	accountingadmin "github.com/tyk-swe/olp/internal/mcp/accounting/admin"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestMCPToolCallsFiltersLatencyAndAnalytics(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ctx := t.Context()

	fA := newUsageFixture(t, pool)
	fB := newUsageFixture(t, pool)

	projectAViewer := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Project A Viewer','viewer','assigned',$1::uuid)`, projectAViewer)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'viewer',$3)`, fA.projectID, projectAViewer, fA.ownerID)

	pubA, revA := uuid.NewString(), uuid.NewString()
	pubB, revB := uuid.NewString(), uuid.NewString()
	serverBilling, srevBilling := uuid.NewString(), uuid.NewString()
	serverSearch, srevSearch := uuid.NewString(), uuid.NewString()
	serverHidden, srevHidden := uuid.NewString(), uuid.NewString()

	aliasCharge := "t_" + strings.Repeat("1", 32) + "_" + strings.Repeat("a", 32)
	aliasLookup := "t_" + strings.Repeat("2", 32) + "_" + strings.Repeat("b", 32)
	aliasSecret := "t_" + strings.Repeat("3", 32) + "_" + strings.Repeat("c", 32)

	setupSQL := fmt.Sprintf(`
BEGIN;
INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES('%[1]s','%[2]s','toolset','ts-a','{}','%[1]s','%[3]s');
INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES('%[4]s','%[1]s','%[2]s','toolset','{}',repeat('0',64),'%[3]s');
INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES('%[5]s','%[6]s','toolset','ts-b','{}','%[5]s','%[7]s');
INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES('%[8]s','%[5]s','%[6]s','toolset','{}',repeat('0',64),'%[7]s');
INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES('%[9]s','%[2]s','Billing MCP','streamable_http','https://billing.example.com/mcp',true,'%[10]s','%[9]s','%[3]s');
INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by) VALUES('%[10]s','%[9]s',1,'https://billing.example.com/mcp','2025-03-26','[]',repeat('0',64),'%[3]s');
INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES('%[11]s','%[2]s','Search MCP','streamable_http','https://search.example.com/mcp',true,'%[12]s','%[11]s','%[3]s');
INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by) VALUES('%[12]s','%[11]s',1,'https://search.example.com/mcp','2025-03-26','[]',repeat('0',64),'%[3]s');
INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES('%[13]s','%[6]s','Hidden MCP','streamable_http','https://hidden.example.com/mcp',true,'%[14]s','%[13]s','%[7]s');
INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by) VALUES('%[14]s','%[13]s',1,'https://hidden.example.com/mcp','2025-03-26','[]',repeat('0',64),'%[7]s');
COMMIT;`,
		pubA, fA.projectID, fA.ownerID, revA,
		pubB, fB.projectID, fB.ownerID, revB,
		serverBilling, srevBilling,
		serverSearch, srevSearch,
		serverHidden, srevHidden,
	)
	if _, err := pool.Exec(ctx, setupSQL); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)

	type seedCall struct {
		projectID, keyID, pubID, revID, serverID, srevID string
		alias, status                                    string
		isError                                          bool
		startedAt                                        time.Time
		durationMS                                       *int64
	}
	ms := func(v int64) *int64 { return &v }
	seeds := []seedCall{
		// Project A, Billing MCP, hour 10: 100ms succeeded, 400ms upstream_error
		{fA.projectID, fA.keyID, pubA, revA, serverBilling, srevBilling, aliasCharge, "succeeded", false, base.Add(5 * time.Minute), ms(100)},
		{fA.projectID, fA.keyID, pubA, revA, serverBilling, srevBilling, aliasCharge, "upstream_error", true, base.Add(15 * time.Minute), ms(400)},
		// Project A, Search MCP, hour 11: 200ms succeeded, 1000ms guardrail_blocked, plus pending call (nil duration)
		{fA.projectID, fA.keyID, pubA, revA, serverSearch, srevSearch, aliasLookup, "succeeded", false, base.Add(65 * time.Minute), ms(200)},
		{fA.projectID, fA.keyID, pubA, revA, serverSearch, srevSearch, aliasLookup, "guardrail_blocked", false, base.Add(75 * time.Minute), ms(1000)},
		{fA.projectID, fA.keyID, pubA, revA, serverSearch, srevSearch, aliasLookup, "dispatched", false, base.Add(80 * time.Minute), nil},
		// Project B, Hidden MCP, hour 10: 5000ms upstream_error (must never leak to Project A viewer)
		{fB.projectID, fB.keyID, pubB, revB, serverHidden, srevHidden, aliasSecret, "upstream_error", true, base.Add(10 * time.Minute), ms(5000)},
	}

	for _, sc := range seeds {
		dispatchID, callID := uuid.NewString(), uuid.NewString()
		var completedAt *time.Time
		if sc.durationMS != nil {
			ct := sc.startedAt.Add(time.Duration(*sc.durationMS) * time.Millisecond)
			completedAt = &ct
		}
		if _, err := pool.Exec(ctx, `INSERT INTO olp.execution_debits(id,api_key_id,project_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,state,prepared_until,dispatched_at,closed_at) VALUES($1,$2,$3,'tool','{}',decode(repeat('00',32),'hex'),$1,'USD',0,0,'settled',now(),now(),now())`, dispatchID, sc.keyID, sc.projectID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO olp.mcp_tool_calls(id,dispatch_id,api_key_id,project_id,toolset_id,toolset_revision_id,server_id,server_revision_id,tool_alias,input_digest,status,is_error,started_at,completed_at,pricing_state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,repeat('0',64),$10,$11,$12,$13,'unpriced')`,
			callID, dispatchID, sc.keyID, sc.projectID, sc.pubID, sc.revID, sc.serverID, sc.srevID, sc.alias, sc.status, sc.isError, sc.startedAt, completedAt); err != nil {
			t.Fatal(err)
		}
	}

	ownerClient := managementHTTPAs(t, pool, fA.ownerID, func(mux *http.ServeMux, a *access.Server, _ managementSecurity) {
		accountingadmin.NewAPI(a).Register(mux)
	})
	viewerClient := ownerClient.as(t, projectAViewer)

	type listResp struct {
		Items      []accountingadmin.ToolCall `json:"items"`
		NextCursor *string                    `json:"next_cursor"`
	}

	// 1. Project A viewer sees only Project A calls, with server_name and duration_ms (null for pending).
	res := expectStatus(t, "viewer list all", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls", "", ""), http.StatusOK)
	var allA listResp
	if err := json.Unmarshal(res.body, &allA); err != nil {
		t.Fatal(err)
	}
	if len(allA.Items) != 5 {
		t.Fatalf("viewer saw %d calls, want 5", len(allA.Items))
	}
	var sawPending, sawBilling bool
	for _, item := range allA.Items {
		if item.ProjectID != fA.projectID {
			t.Fatalf("viewer saw cross-project call %s", item.ProjectID)
		}
		if item.ServerName == "Billing MCP" {
			sawBilling = true
		}
		if item.Status == "dispatched" {
			sawPending = true
			if item.DurationMS != nil {
				t.Fatalf("pending call duration_ms = %d, want nil", *item.DurationMS)
			}
		} else if item.DurationMS == nil {
			t.Fatalf("completed call %s had nil duration_ms", item.ID)
		}
	}
	if !sawPending || !sawBilling {
		t.Fatalf("expected pending call and Billing MCP server_name, got pending=%t billing=%t", sawPending, sawBilling)
	}

	// 2. Filter combinations: server_id + is_error + status + tool_alias + started_after/started_before.
	q := url.Values{
		"server_id":      {serverBilling},
		"tool_alias":     {aliasCharge},
		"status":         {"upstream_error"},
		"is_error":       {"true"},
		"started_after":  {base.Add(10 * time.Minute).Format(time.RFC3339)},
		"started_before": {base.Add(30 * time.Minute).Format(time.RFC3339)},
	}
	res = expectStatus(t, "combined filters", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls?"+q.Encode(), "", ""), http.StatusOK)
	var filtered listResp
	if err := json.Unmarshal(res.body, &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].DurationMS == nil || *filtered.Items[0].DurationMS != 400 || filtered.Items[0].ServerName != "Billing MCP" {
		t.Fatalf("unexpected combined filter result: %+v", filtered.Items)
	}

	// 3. Cursor pagination works with filters.
	page1Res := expectStatus(t, "page 1", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls?limit=2", "", ""), http.StatusOK)
	var page1 listResp
	if err := json.Unmarshal(page1Res.body, &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Items) != 2 || page1.NextCursor == nil {
		t.Fatalf("expected 2 items + next_cursor, got %d items, cursor=%v", len(page1.Items), page1.NextCursor)
	}
	page2Res := expectStatus(t, "page 2", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls?limit=2&cursor="+url.QueryEscape(*page1.NextCursor), "", ""), http.StatusOK)
	var page2 listResp
	if err := json.Unmarshal(page2Res.body, &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Items) != 2 || page2.Items[0].ID == page1.Items[0].ID || page2.Items[0].ID == page1.Items[1].ID {
		t.Fatalf("unexpected page 2 items: %+v", page2.Items)
	}

	// 4. Invalid list filter inputs return 400; unauthorized project returns 404.
	for _, badQuery := range []string{
		"server_id=not-a-uuid",
		"status=unknown_status",
		"is_error=maybe",
		"started_after=not-a-date",
		"started_after=2026-03-15T12:00:00Z&started_before=2026-03-15T10:00:00Z",
	} {
		expectStatus(t, "bad list query "+badQuery, viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls?"+badQuery, "", ""), http.StatusBadRequest)
	}
	expectStatus(t, "unauthorized project list", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls?project_id="+fB.projectID, "", ""), http.StatusNotFound)

	// 5. Analytics endpoint: exact counts, error rate, p50, p95, and hourly buckets scoped to Project A.
	// Completed durations in Project A: [100, 200, 400, 1000] ms.
	// mean = 425, p50 = percentile_cont(0.50) = 300, p95 = 400 + 0.85*(1000-400) = 910.
	// Total calls = 5 (including pending), errors = 2 (upstream_error + guardrail_blocked), error_rate = 0.4.
	analyticsQuery := url.Values{
		"start":       {base.Format(time.RFC3339)},
		"end":         {base.Add(2 * time.Hour).Format(time.RFC3339)},
		"granularity": {"hour"},
	}
	analyticsRes := expectStatus(t, "viewer analytics", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls/analytics?"+analyticsQuery.Encode(), "", ""), http.StatusOK)
	var report accountingadmin.ToolCallAnalyticsReport
	if err := json.Unmarshal(analyticsRes.body, &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.CallCount != 5 || report.Summary.ErrorCount != 2 || math.Abs(report.Summary.ErrorRate-0.4) > 1e-6 {
		t.Fatalf("unexpected analytics summary counts: %+v", report.Summary)
	}
	if report.Summary.MeanLatencyMS == nil || math.Abs(*report.Summary.MeanLatencyMS-425) > 1e-3 {
		t.Fatalf("mean_latency_ms = %v, want 425", report.Summary.MeanLatencyMS)
	}
	if report.Summary.P50LatencyMS == nil || math.Abs(*report.Summary.P50LatencyMS-300) > 1e-3 {
		t.Fatalf("p50_latency_ms = %v, want 300", report.Summary.P50LatencyMS)
	}
	if report.Summary.P95LatencyMS == nil || math.Abs(*report.Summary.P95LatencyMS-910) > 1e-3 {
		t.Fatalf("p95_latency_ms = %v, want 910", report.Summary.P95LatencyMS)
	}
	if len(report.Items) != 2 || report.Items[0].CallCount != 2 || report.Items[1].CallCount != 3 {
		t.Fatalf("unexpected hourly buckets: %+v", report.Items)
	}

	// 6. Analytics breakdown across all 5 dimensions.
	for _, dim := range []string{"server", "tool_alias", "status", "project", "api_key"} {
		bq := url.Values{
			"start":     {base.Format(time.RFC3339)},
			"end":       {base.Add(2 * time.Hour).Format(time.RFC3339)},
			"dimension": {dim},
		}
		bres := expectStatus(t, "breakdown "+dim, viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls/analytics/breakdown?"+bq.Encode(), "", ""), http.StatusOK)
		var breport accountingadmin.ToolCallBreakdownReport
		if err := json.Unmarshal(bres.body, &breport); err != nil {
			t.Fatal(err)
		}
		if string(breport.Dimension) != dim || len(breport.Items) == 0 {
			t.Fatalf("breakdown %s returned unexpected payload: %+v", dim, breport)
		}
		if dim == "server" {
			if len(breport.Items) != 2 {
				t.Fatalf("server breakdown items = %d, want 2", len(breport.Items))
			}
			labels := map[string]bool{}
			for _, item := range breport.Items {
				labels[item.Label] = true
			}
			if !labels["Billing MCP"] || !labels["Search MCP"] {
				t.Fatalf("server breakdown missing labels: %+v", breport.Items)
			}
		}
	}

	// 7. Analytics validation bounds (> 30 days, inverted, missing) and project RBAC.
	expectStatus(t, "analytics > 30d", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls/analytics?start=2026-01-01T00:00:00Z&end=2026-03-01T00:00:00Z", "", ""), http.StatusBadRequest)
	expectStatus(t, "analytics unauthorized project", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls/analytics?"+analyticsQuery.Encode()+"&project_id="+fB.projectID, "", ""), http.StatusNotFound)
	expectStatus(t, "breakdown bad dimension", viewerClient.call(t, http.MethodGet, "/api/v1/mcp-tool-calls/analytics/breakdown?"+analyticsQuery.Encode()+"&dimension=invalid", "", ""), http.StatusBadRequest)
}
