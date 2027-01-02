//go:build integration

package integration_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accountingadmin "github.com/tyk-swe/olp/internal/mcp/accounting/admin"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/mcp/stdio"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

type catalogFixture struct {
	mu      sync.Mutex
	tools   []upstream.ListedTool
	calls   atomic.Int64
	badAuth atomic.Int64
}

func (f *catalogFixture) set(tools []upstream.ListedTool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tools = tools
}

func (f *catalogFixture) current() []upstream.ListedTool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]upstream.ListedTool{}, f.tools...)
}

func (f *catalogFixture) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			f.badAuth.Add(1)
		}
		var request messages.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Valid() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "fixture-session")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q,"capabilities":{"tools":{}}}}`, request.ID, messages.SupportedProtocols()[0])
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			listing, err := json.Marshal(f.current())
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":%s}}`, request.ID, listing)
		case "tools/call":
			f.calls.Add(1)
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"called"}]}}`, request.ID)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func fixtureTool(name, description, schema string) upstream.ListedTool {
	return upstream.ListedTool{Name: name, Description: description, InputSchema: json.RawMessage(schema)}
}

func catalogManagement(t *testing.T, pool *pgxpool.Pool, ownerID string, policy *egress.Policy) *managementClient {
	t.Helper()
	return managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		registration.New(server, policy, registration.NewExecutables(nil, pool), security.store, nil).Register(mux)
	})
}

type savedRegistration struct {
	etag       string
	revisionID string
	digest     string
	certified  time.Time
	revisions  int
}

func TestMCPReleaseServesAllRegisteredServers(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project := keyOwner(t, pool)
	catalog := registration.SavedCatalog(nil)
	mustExec(t, pool, `WITH servers AS (
		INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by)
		SELECT gen_random_uuid(),$1,'tools-'||i,'streamable_http','https://tools.invalid',true,gen_random_uuid(),gen_random_uuid(),$2
		FROM generate_series(1,$3::int) i RETURNING id,latest_revision_id,endpoint
	)
	INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by)
	SELECT latest_revision_id,id,1,endpoint,$4,'[]',$5,$2 FROM servers`, project, owner, registration.MaxServers-1, catalog.Protocol, catalog.Digest)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := registration.Save(ctx, tx, owner, nil, registration.Definition{
		ProjectID: project, Name: "priced", Endpoint: "https://tools.invalid", Transport: string(routing.MCPStreamableHTTP),
		Enabled: true, Catalog: catalog, ToolPrices: map[string]string{"lookup": "0.25"},
	}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := release.ReadSnapshot(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.MCPServers) != registration.MaxServers {
		t.Fatalf("release included %d of %d servers", len(snapshot.MCPServers), registration.MaxServers)
	}
	snapshot.Generation = routing.Generation{ID: uuid.NewString()}
	if err := snapshot.Compile(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPExecutablePermitRequiresRecentAuthentication(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, _ := keyOwner(t, pool)
	directory := t.TempDir()
	build := []byte("#!/bin/sh\n")
	if err := os.WriteFile(filepath.Join(directory, "tool"), build, 0o700); err != nil {
		t.Fatal(err)
	}
	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		registration.New(server, &egress.Policy{}, registration.NewExecutables(stdio.New(directory), pool), security.store, nil).Register(mux)
	})
	body := fmt.Sprintf(`{"digest":"%x","acknowledge_risk":true}`, sha256.Sum256(build))
	permit := func(want int) {
		t.Helper()
		if got := client.call(t, http.MethodPost, "/api/v1/mcp-executables/tool/permit", "", body); got.status != want {
			t.Fatalf("permit = %d %s, want %d", got.status, got.body, want)
		}
	}
	permit(http.StatusPreconditionRequired)
	var permissions int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM olp.mcp_executable_permissions").Scan(&permissions); err != nil || permissions != 0 {
		t.Fatalf("permissions without recent authentication = %d, %v", permissions, err)
	}
	proof := uuid.NewString()
	mustExec(t, pool, "INSERT INTO olp.recent_auth(digest,session_id,purpose,expires_at) VALUES($1,$2,'mcp_executable_permit',now()+interval '5 minutes')",
		client.auth.Digest(secrets.RecentAuthDigest, proof), client.sessionID)
	client.cookies = []*http.Cookie{{Name: access.RecentCookie, Value: proof}}
	permit(http.StatusCreated)
	permit(http.StatusPreconditionRequired)
}

func TestMCPCatalogReviewApproval(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ctx := t.Context()
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	ownerID, projectID := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO olp.users (id,email,display_name,role,etag) VALUES ($1::uuid,$1::text || '@example.com','Catalog fixture','owner',$1::uuid)`, ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO olp.projects (id,name,etag,created_by) VALUES ($1::uuid,$1::text,$1::uuid,$2)`, projectID, ownerID); err != nil {
		t.Fatal(err)
	}
	fixture := &catalogFixture{}
	fixture.set([]upstream.ListedTool{
		fixtureTool("lookup", "Look up a record", `{"type":"object","properties":{"id":{"type":"string"}}}`),
		fixtureTool("legacy", "Legacy lookup", `{"type":"object","properties":{}}`),
		fixtureTool("status", "Report status", `{"type":"object","properties":{}}`),
	})
	upstreamServer := httptest.NewServer(fixture.handler(t))
	t.Cleanup(upstreamServer.Close)
	keys, installation := notificationKeys(t, pool)
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	if err := access.PrepareInstallation(ctx, pool, installation, auth, keys); err != nil {
		t.Fatal(err)
	}
	certified, err := upstream.CertifyOptions(ctx, policy, upstreamServer.URL, []byte("fixture-token"), upstream.TransportOptions{Transport: routing.MCPStreamableHTTP})
	if err != nil {
		t.Fatal(err)
	}
	credentialID := uuid.NewString()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := keys.Store(ctx, tx, installation, credentialID, secrets.MCPCredential, []byte("fixture-token"), nil); err != nil {
		t.Fatal(err)
	}
	saved, err := registration.Save(ctx, tx, ownerID, nil, registration.Definition{
		ProjectID: projectID, Name: "fixture-tools", Endpoint: upstreamServer.URL, Transport: "streamable_http",
		Enabled: true, Catalog: certified, CredentialID: &credentialID,
		ToolPrices: map[string]string{"lookup": "1.5", "legacy": "2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	publicationID, toolsetRevisionID := uuid.NewString(), uuid.NewString()
	pin := func(name string) agent.Tool {
		return agent.Tool{ServerID: saved.ID, RevisionID: saved.RevisionID, CatalogDigest: certified.Digest, Name: name, Alias: ids.ToolAlias(saved.ID, name)}
	}
	draft := agent.Draft{ProjectID: projectID, Name: "Fixture tools", Toolset: &agent.Toolset{Tools: []agent.Tool{pin("status"), pin("lookup")}}}
	if _, err := tx.Exec(ctx, `INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES($1,$2,'toolset','Fixture tools',$3,$4,$5)`, publicationID, projectID, draft, uuid.NewString(), ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES($1,$2,$3,'toolset',$4,$5,$6)`, toolsetRevisionID, publicationID, projectID, draft, agent.DraftDigest(draft), ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE olp.agent_publications SET latest_revision_id=$2 WHERE id=$1`, publicationID, toolsetRevisionID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	state := func() savedRegistration {
		t.Helper()
		var current savedRegistration
		err := pool.QueryRow(ctx, `SELECT s.etag::text,s.latest_revision_id::text,v.digest,v.certified_at,(SELECT count(*) FROM olp.mcp_server_revisions WHERE server_id=s.id) FROM olp.mcp_servers s JOIN olp.mcp_server_revisions v ON v.id=s.latest_revision_id WHERE s.id=$1`, saved.ID).Scan(&current.etag, &current.revisionID, &current.digest, &current.certified, &current.revisions)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	before := state()
	client := catalogManagement(t, pool, ownerID, policy)
	listed := expectStatus(t, "list servers", client.call(t, "GET", "/api/v1/mcp-servers", "", ""), http.StatusOK)
	got := expectStatus(t, "get server", client.call(t, "GET", "/api/v1/mcp-servers/"+saved.ID, "", ""), http.StatusOK)
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	var detail map[string]json.RawMessage
	if err := json.Unmarshal(listed.body, &page); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got.body, &detail); err != nil {
		t.Fatal(err)
	}
	var catalog upstream.Catalog
	if err := json.Unmarshal(detail["catalog"], &catalog); err != nil || catalog.Digest != certified.Digest || len(catalog.Tools) != len(certified.Tools) {
		t.Fatalf("unexpected detail catalog: %s", detail["catalog"])
	}
	delete(detail, "catalog")
	if len(page.Items) != 1 || !reflect.DeepEqual(page.Items[0], detail) || string(detail["has_credential"]) != "true" {
		t.Fatalf("list = %s, detail = %s", listed.body, got.body)
	}
	previewPath := "/api/v1/mcp-servers/" + saved.ID + "/catalog-preview"
	approvePath := "/api/v1/mcp-servers/" + saved.ID + "/catalog-approval"
	problemType := func(step string, got apiResult) string {
		t.Helper()
		var problem struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(got.body, &problem); err != nil {
			t.Fatalf("%s problem = %s", step, got.body)
		}
		return problem.Type
	}
	currentBody := fmt.Sprintf(`{"protocol_version":%q,"digest":%q}`, certified.Protocol, certified.Digest)
	expectStatus(t, "approve unchanged catalog", client.call(t, "POST", approvePath, fmt.Sprintf("%q", before.etag), currentBody, "approve-unchanged"), http.StatusOK)
	if after := state(); after != before {
		t.Fatalf("unchanged approval changed the registration: before=%+v after=%+v", before, after)
	}
	fixture.set([]upstream.ListedTool{
		fixtureTool("lookup", "Look up a record", `{"type":"object","properties":{"id":{"type":"string"},"verbose":{"type":"boolean"}},"required":["id"]}`),
		fixtureTool("search", "Search records", `{"type":"object","properties":{"q":{"type":"string"}}}`),
		fixtureTool("status", "Report status", `{"type":"object","properties":{}}`),
	})
	previewed := expectStatus(t, "preview", client.call(t, "POST", previewPath, "", ""), http.StatusOK)
	var preview contract.MCPCatalogPreviewResponse
	if err := json.Unmarshal(previewed.body, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.ServerId.String() != saved.ID || preview.Etag.String() != before.etag || preview.SavedDigest != certified.Digest || preview.DiscoveredDigest == certified.Digest {
		t.Fatalf("preview identity = %+v", preview)
	}
	if len(preview.Added) != 1 || preview.Added[0].Name != "search" || len(preview.Removed) != 1 || preview.Removed[0].Name != "legacy" {
		t.Fatalf("preview added/removed = %+v / %+v", preview.Added, preview.Removed)
	}
	if len(preview.Modified) != 1 || preview.Modified[0].Name != "lookup" || len(preview.Modified[0].ChangedFields) != 1 || preview.Modified[0].ChangedFields[0] != "input_schema" {
		t.Fatalf("preview modified = %+v", preview.Modified)
	}
	if len(preview.Toolsets) != 1 || preview.Toolsets[0].Id.String() != publicationID || !slices.Equal(preview.Toolsets[0].Tools, []string{"lookup", "status"}) {
		t.Fatalf("preview toolsets = %+v", preview.Toolsets)
	}
	if after := state(); after != before {
		t.Fatalf("preview changed the registration: before=%+v after=%+v", before, after)
	}
	approvalBody := fmt.Sprintf(`{"protocol_version":%q,"digest":%q}`, string(preview.DiscoveredProtocolVersion), preview.DiscoveredDigest)
	fixture.set([]upstream.ListedTool{
		fixtureTool("lookup", "Look up a record", `{"type":"object","properties":{"id":{"type":"string"},"verbose":{"type":"boolean"}},"required":["id"]}`),
		fixtureTool("search", "Search everything", `{"type":"object","properties":{"q":{"type":"string"}}}`),
		fixtureTool("status", "Report status", `{"type":"object","properties":{}}`),
	})
	conflict := expectStatus(t, "approve changed catalog", client.call(t, "POST", approvePath, previewed.etag, approvalBody, "approve-stale-catalog"), http.StatusConflict)
	if kind := problemType("approve changed catalog", conflict); !strings.HasSuffix(kind, "/mcp_catalog_changed") {
		t.Fatalf("conflict problem = %s", kind)
	}
	if after := state(); after != before {
		t.Fatalf("conflicting approval changed the registration: before=%+v after=%+v", before, after)
	}
	fixture.set([]upstream.ListedTool{
		fixtureTool("lookup", "Look up a record", `{"type":"object","properties":{"id":{"type":"string"},"verbose":{"type":"boolean"}},"required":["id"]}`),
		fixtureTool("search", "Search records", `{"type":"object","properties":{"q":{"type":"string"}}}`),
		fixtureTool("status", "Report status", `{"type":"object","properties":{}}`),
	})
	if _, err := pool.Exec(ctx, `UPDATE olp.mcp_servers SET etag=gen_random_uuid() WHERE id=$1`, saved.ID); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "approve stale etag", client.call(t, "POST", approvePath, previewed.etag, approvalBody, "approve-stale-etag"), http.StatusPreconditionFailed)
	if after := state(); after.revisionID != before.revisionID || after.digest != before.digest || after.revisions != before.revisions {
		t.Fatalf("stale approval changed certification: before=%+v after=%+v", before, after)
	}
	reviewed := expectStatus(t, "preview again", client.call(t, "POST", previewPath, "", ""), http.StatusOK)
	var fresh contract.MCPCatalogPreviewResponse
	if err := json.Unmarshal(reviewed.body, &fresh); err != nil {
		t.Fatal(err)
	}
	freshBody := fmt.Sprintf(`{"protocol_version":%q,"digest":%q}`, string(fresh.DiscoveredProtocolVersion), fresh.DiscoveredDigest)
	approved := expectStatus(t, "approve reviewed catalog", client.call(t, "POST", approvePath, reviewed.etag, freshBody, "approve-reviewed"), http.StatusOK)
	var server contract.MCPServerResponse
	if err := json.Unmarshal(approved.body, &server); err != nil {
		t.Fatal(err)
	}
	if server.Revision != 2 || server.Catalog.Digest != fresh.DiscoveredDigest || string(server.Catalog.ProtocolVersion) != string(fresh.DiscoveredProtocolVersion) {
		t.Fatalf("approved server = %+v", server)
	}
	if len(server.Catalog.Tools) != 3 || server.Catalog.Tools[0].Name != "lookup" || server.Catalog.Tools[1].Name != "search" || server.Catalog.Tools[2].Name != "status" {
		t.Fatalf("approved tools = %+v", server.Catalog.Tools)
	}
	if len(server.ToolPrices) != 1 || server.ToolPrices["lookup"] != "1.5" {
		t.Fatalf("approved tool prices = %v", server.ToolPrices)
	}
	replayed := expectStatus(t, "replay approval", client.call(t, "POST", approvePath, reviewed.etag, freshBody, "approve-reviewed"), http.StatusOK)
	if string(replayed.body) != string(approved.body) {
		t.Fatalf("replay differed: %s", replayed.body)
	}
	if after := state(); after.revisions != 2 || after.digest != fresh.DiscoveredDigest {
		t.Fatalf("final registration = %+v", after)
	}
	if fixture.calls.Load() != 0 {
		t.Fatalf("fixture saw %d tools/call requests", fixture.calls.Load())
	}
	toolPath := "/api/v1/mcp-servers/" + saved.ID + "/tool-tests"
	const live = `{"tool_name":"status","mode":"live","arguments":{}}`
	projectViewer := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Scoped operator','operator','assigned',$1::uuid)`, projectViewer)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'viewer',$3)`, projectID, projectViewer, ownerID)
	expectStatus(t, "project viewer cannot call tools", client.as(t, projectViewer).call(t, "POST", toolPath, "", live), http.StatusForbidden)
	expectStatus(t, "validate arguments", client.call(t, "POST", toolPath, "", `{"tool_name":"status","arguments":{}}`), http.StatusOK)
	if fixture.calls.Load() != 0 {
		t.Fatal("denied or validation-only tool test called upstream")
	}
	called := expectStatus(t, "live tool test", client.call(t, "POST", toolPath, "", live), http.StatusOK)
	if fixture.calls.Load() != 1 || !strings.Contains(string(called.body), `"status":"succeeded"`) {
		t.Fatalf("live tool test = %s, calls = %d", called.body, fixture.calls.Load())
	}
	if fixture.badAuth.Load() != 0 {
		t.Fatalf("fixture saw %d requests without the stored credential", fixture.badAuth.Load())
	}
	expectStatus(t, "retire registration", client.call(t, "DELETE", "/api/v1/mcp-servers/"+saved.ID, fmt.Sprintf("%q", state().etag), ""), http.StatusNoContent)
	if secretStored(t, pool, credentialID) {
		t.Fatal("retiring the registration kept its credential")
	}
}

func TestMCPManualSettlementPreservesPricingState(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		pricing, price string
		expected       int64
	}{{"unpriced", "NULL", 1}, {"free", "0", 0}} {
		t.Run(test.pricing, func(t *testing.T) {
			t.Parallel()
			pricing, price, expected := test.pricing, test.price, test.expected
			pool, _ := harness.Database(t)
			f := newUsageFixture(t, pool)
			ctx := t.Context()
			pub, rev, server, srev, dispatch, call := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			sql := fmt.Sprintf(`
 BEGIN;
 INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES('%[1]s','%[2]s','toolset','audit','{}','%[1]s','%[3]s');
 INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES('%[4]s','%[1]s','%[2]s','toolset','{}',repeat('0',64),'%[3]s');
 INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES('%[5]s','%[2]s','audit','streamable_http','https://example.com/mcp',true,'%[6]s','%[5]s','%[3]s');
 INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by) VALUES('%[6]s','%[5]s',1,'https://example.com/mcp','2025-03-26','[]',repeat('0',64),'%[3]s');
 INSERT INTO olp.execution_debits(id,api_key_id,project_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,state,prepared_until,dispatched_at) VALUES('%[7]s','%[8]s','%[2]s','tool','{}',decode(repeat('00',32),'hex'),'%[7]s','USD',0,0,'outcome_unknown',now(),now());
 INSERT INTO olp.execution_debit_owners(dispatch_id,owner_id,owner_kind,basis,bound,daily_window_id,weekly_window_id,monthly_window_id) VALUES('%[7]s','%[8]s','key','cost',0,0,0,0);
 INSERT INTO olp.mcp_tool_calls(id,dispatch_id,api_key_id,project_id,toolset_id,toolset_revision_id,server_id,server_revision_id,tool_alias,input_digest,status,started_at,pricing_state,currency,unit_price) VALUES('%[9]s','%[7]s','%[8]s','%[2]s','%[1]s','%[4]s','%[5]s','%[6]s','t_'||repeat('0',32)||'_'||repeat('0',32),repeat('0',64),'outcome_unknown',now(),'%[10]s','USD',%[11]s);
 COMMIT;`, pub, f.projectID, f.ownerID, rev, server, srev, dispatch, f.keyID, call, pricing, price)
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			client := managementHTTPAs(t, pool, f.ownerID, func(mux *http.ServeMux, a *access.Server, security managementSecurity) {
				accountingadmin.NewAPI(a).Register(mux)
			})
			for range 2 {
				expectStatus(t, "resolve", client.call(t, http.MethodPost, "/api/v1/mcp-tool-calls/"+call+"/resolve", "", `{"outcome":"settled","evidence_digest":"`+strings.Repeat("a", 64)+`","observed_cost":"0","observed_charge":"0"}`, "audit"), http.StatusOK)
			}
			var attempts, uncharged int64
			if err := pool.QueryRow(ctx, `SELECT unpriced_attempts,uncharged_attempts FROM olp.api_key_cost_windows WHERE api_key_id=$1 AND window_kind='month'`, f.keyID).Scan(&attempts, &uncharged); err != nil {
				t.Fatal(err)
			}
			t.Logf("two resolve requests returned HTTP 200; %s attempts=%d, uncharged=%d", pricing, attempts, uncharged)
			if attempts != expected || uncharged != expected {
				t.Fatalf("pricing=%s: unpriced=%d uncharged=%d, want %d", pricing, attempts, uncharged, expected)
			}
		})
	}
}

func TestMCPLateSettlementAfterOrphanRecovery(t *testing.T) {
	t.Parallel()
	for _, status := range []accounting.Status{accounting.StatusSucceeded, accounting.StatusUpstreamError, accounting.StatusGuardrailBlocked} {
		t.Run(string(status), func(t *testing.T) {
			pool, _ := harness.Database(t)
			f := newUsageFixture(t, pool)
			ctx := t.Context()
			pub, rev, server, srev, dispatch, call := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			sql := fmt.Sprintf(`
 INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES('%[1]s','%[2]s','toolset','late','{}','%[1]s','%[3]s');
 INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES('%[4]s','%[1]s','%[2]s','toolset','{}',repeat('0',64),'%[3]s');
 INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES('%[5]s','%[2]s','late','streamable_http','https://example.com/mcp',true,'%[6]s','%[5]s','%[3]s');
 INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by) VALUES('%[6]s','%[5]s',1,'https://example.com/mcp','2025-03-26','[]',repeat('0',64),'%[3]s');
 INSERT INTO olp.execution_debits(id,api_key_id,project_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,state,prepared_until) VALUES('%[7]s','%[8]s','%[2]s','tool','{}',decode(repeat('00',32),'hex'),'%[7]s','USD',1,1,'ready',now()+interval '1 hour');
 INSERT INTO olp.execution_debit_owners(dispatch_id,owner_id,owner_kind,basis,bound,daily_window_id,weekly_window_id,monthly_window_id) VALUES('%[7]s','%[8]s','key','cost',1,0,0,0);`, pub, f.projectID, f.ownerID, rev, server, srev, dispatch, f.keyID)
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
			price := "1"
			reservation := &accounting.Reservation{DispatchID: dispatch, ClaimID: dispatch, AttemptID: call, APIKeyID: f.keyID, ProjectID: f.projectID, ToolsetID: pub, ToolsetRevisionID: rev, ToolAlias: "t_" + strings.Repeat("0", 32) + "_" + strings.Repeat("0", 32), InputDigest: strings.Repeat("0", 64), CallDigest: strings.Repeat("1", 64), UnitPrice: &price, Currency: "USD"}
			evidence := accounting.AttemptEvidence{ServerID: server, ServerRevisionID: srev, StartedAt: time.Now().UTC(), Status: accounting.StatusDispatched}
			ledger := accounting.NewDurableLedger(pool, nil, nil, nil)
			if err := ledger.MarkDispatched(ctx, reservation, evidence); err != nil {
				t.Fatal(err)
			}
			if n, err := ledger.RecoverOrphanedDispatches(ctx, time.Now().Add(time.Minute), 1); err != nil || n != 1 {
				t.Fatalf("recover = %d, %v", n, err)
			}
			unknown := evidence
			unknown.Status = accounting.StatusOutcomeUnknown
			unknown.ResultDigest = strings.Repeat("3", 64)
			unknown.CompletedAt = time.Now().UTC()
			if err := ledger.MarkUnknown(ctx, reservation, unknown); err != nil {
				t.Fatal(err)
			}
			evidence.Status = status
			evidence.IsError = status == accounting.StatusUpstreamError
			evidence.CompletedAt = time.Now().UTC()
			evidence.ResultDigest = strings.Repeat("2", 64)
			for range 2 {
				if err := ledger.Settle(ctx, reservation, evidence); err != nil {
					t.Fatal(err)
				}
			}
			var callStatus, debitState, resultDigest string
			var chargedOnce bool
			var receipts int
			if err := pool.QueryRow(ctx, `SELECT c.status,d.state,c.result_digest,d.observed_cost=1 AND d.observed_charge=1,(SELECT count(*) FROM olp.execution_debit_results WHERE dispatch_id=d.id) FROM olp.mcp_tool_calls c JOIN olp.execution_debits d ON d.id=c.dispatch_id WHERE c.id=$1`, call).Scan(&callStatus, &debitState, &resultDigest, &chargedOnce, &receipts); err != nil {
				t.Fatal(err)
			}
			t.Logf("call=%s debit=%s charged_once=%t receipts=%d", callStatus, debitState, chargedOnce, receipts)
			if callStatus != string(status) || debitState != "settled" || !chargedOnce || resultDigest != evidence.ResultDigest || receipts != 1 {
				t.Fatalf("late settlement: call=%s debit=%s receipts=%d", callStatus, debitState, receipts)
			}
		})
	}
}

func TestGivingUpOnAToolDispatchMovesOnlyThatDebit(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	ctx := t.Context()
	pub, rev, server, srev, claim := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
 INSERT INTO olp.agent_publications(id,project_id,kind,name,draft,etag,created_by) VALUES('%[1]s','%[2]s','toolset','given-up','{}','%[1]s','%[3]s');
 INSERT INTO olp.agent_publication_revisions(id,publication_id,project_id,kind,definition,digest,created_by) VALUES('%[4]s','%[1]s','%[2]s','toolset','{}',repeat('0',64),'%[3]s');
 INSERT INTO olp.mcp_servers(id,project_id,name,transport,endpoint,enabled,latest_revision_id,etag,created_by) VALUES('%[5]s','%[2]s','given-up','streamable_http','https://example.com/mcp',true,'%[6]s','%[5]s','%[3]s');
 INSERT INTO olp.mcp_server_revisions(id,server_id,revision,endpoint,protocol_version,tools,digest,created_by) VALUES('%[6]s','%[5]s',1,'https://example.com/mcp','2025-03-26','[]',repeat('0',64),'%[3]s');`, pub, f.projectID, f.ownerID, rev, server, srev)); err != nil {
		t.Fatal(err)
	}
	ledger := accounting.NewDurableLedger(pool, nil, nil, nil)
	evidence := accounting.AttemptEvidence{ServerID: server, ServerRevisionID: srev, StartedAt: time.Now().UTC(), Status: accounting.StatusDispatched}
	debit := func(kind, state string) *accounting.Reservation {
		t.Helper()
		id := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.execution_debits(id,api_key_id,project_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,state,prepared_until,dispatched_at,closed_at)
			VALUES($1,$2,$3,$4,'{}',decode(repeat('00',32),'hex'),$5,'USD',1,1,$6::text,now()+interval '1 hour',CASE WHEN $6::text<>'ready' THEN now()-interval '1 hour' END,CASE WHEN $6::text='settled' THEN now() END)`, id, f.keyID, f.projectID, kind, claim, state)
		return &accounting.Reservation{DispatchID: id, ClaimID: claim, AttemptID: uuid.NewString(), APIKeyID: f.keyID, ProjectID: f.projectID, ToolsetID: pub, ToolsetRevisionID: rev, ToolAlias: "t_" + strings.Repeat("0", 32) + "_" + strings.Repeat("0", 32), InputDigest: strings.Repeat("0", 64), CallDigest: strings.Repeat("1", 64)}
	}
	dispatch := func() *accounting.Reservation {
		t.Helper()
		reservation := debit("tool", "ready")
		if err := ledger.MarkDispatched(ctx, reservation, evidence); err != nil {
			t.Fatal(err)
		}
		return reservation
	}
	expect := func(step string, reservation *accounting.Reservation, want string) {
		t.Helper()
		var state string
		if err := pool.QueryRow(ctx, `SELECT state FROM olp.execution_debits WHERE id=$1`, reservation.DispatchID).Scan(&state); err != nil || state != want {
			t.Fatalf("%s: debit=%q error=%v, want %q", step, state, err, want)
		}
	}

	model := debit("model", "dispatched")
	stale := dispatch()
	var cutoff time.Time
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	live := dispatch()
	if recovered, err := ledger.RecoverOrphanedDispatches(ctx, cutoff, 256); err != nil || recovered != 1 {
		t.Fatalf("recovered=%d error=%v, want the one stale tool call", recovered, err)
	}
	expect("recovery of a stale call", stale, "outcome_unknown")
	expect("recovery leaves a recent call", live, "dispatched")
	expect("recovery leaves a model dispatch", model, "dispatched")

	unknown := evidence
	unknown.Status, unknown.ResultDigest, unknown.CompletedAt = accounting.StatusOutcomeUnknown, strings.Repeat("2", 64), time.Now().UTC()
	otherClaim := *live
	otherClaim.ClaimID = uuid.NewString()
	if err := ledger.MarkUnknown(ctx, &otherClaim, unknown); !errors.Is(err, debits.ErrState) {
		t.Fatalf("another claim gave up the call: %v", err)
	}
	expect("another claim", live, "dispatched")
	var callStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM olp.mcp_tool_calls WHERE dispatch_id=$1`, live.DispatchID).Scan(&callStatus); err != nil || callStatus != "dispatched" {
		t.Fatalf("a refused claim recorded call status %q, error=%v", callStatus, err)
	}
	for range 2 {
		if err := ledger.MarkUnknown(ctx, live, unknown); err != nil {
			t.Fatal(err)
		}
		expect("the owning claim", live, "outcome_unknown")
	}
	expect("giving up one call leaves the claim's other dispatch", model, "dispatched")
	settled := debit("tool", "settled")
	if err := ledger.MarkUnknown(ctx, settled, unknown); err != nil {
		t.Fatalf("giving up on a settled call: %v", err)
	}
	expect("a settled call", settled, "settled")
	unsent := debit("tool", "ready")
	if err := ledger.MarkUnknown(ctx, unsent, unknown); !errors.Is(err, debits.ErrState) {
		t.Fatalf("gave up a call that was never sent: %v", err)
	}
	expect("a call that was never sent", unsent, "ready")
}
