//go:build integration

package integration_test

import (
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/audit"
	"github.com/tyk-swe/olp/internal/identity/keys"
	keysadmin "github.com/tyk-swe/olp/internal/identity/keys/admin"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestAuditDiffsFiltersAndExports(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectID := keyOwner(t, pool)

	// Verify partial indexes exist from migration 0018.
	for _, idx := range []string{"audit_actor_management_token_id_idx", "audit_source_ip_idx"} {
		var indexDef string
		if err := pool.QueryRow(t.Context(),
			`SELECT indexdef FROM pg_indexes WHERE schemaname='olp' AND tablename='audit' AND indexname=$1`, idx).Scan(&indexDef); err != nil {
			t.Fatalf("expected partial index %s: %v", idx, err)
		}
		if !strings.Contains(indexDef, "WHERE") {
			t.Fatalf("index %s is not a partial index: %s", idx, indexDef)
		}
	}

	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		audit.NewAPI(server).Register(mux)
		keysadmin.NewAPI(server, keys.NewOverlapRecorder(pool, slog.New(slog.DiscardHandler)), security.auth).Register(mux)
		budgets.NewAPI(server, security.store.Installation).Register(mux)
	})

	// 1. Tier-1 API key creation + pause should persist redacted diffs without leaking raw secret.
	createdKeyReply := expectStatus(t, "create api key", client.call(t, http.MethodPost, "/api/v1/api-keys", "",
		fmt.Sprintf(`{"name":"Compliance Key","project_id":%q,"allow_all_routes":true}`, projectID)), http.StatusCreated)
	var createdKey struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(createdKeyReply.body, &createdKey); err != nil {
		t.Fatalf("decode created key: %v", err)
	}
	if createdKey.Secret == "" || !strings.HasPrefix(createdKey.Secret, "olp_") {
		t.Fatalf("expected raw olp_ secret in create response")
	}
	expectStatus(t, "pause api key", client.call(t, http.MethodPost, "/api/v1/api-keys/"+createdKey.ID+"/pause", createdKeyReply.etag, ""), http.StatusOK)

	// 2. Tier-1 budget group creation + update should persist before/after diffs.
	createdGroupReply := expectStatus(t, "create budget group", client.call(t, http.MethodPost, "/api/v1/budget-groups", "",
		fmt.Sprintf(`{"name":"Team Alpha","project_id":%q,"daily_cost_limit":"50"}`, projectID)), http.StatusCreated)
	var createdGroup struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createdGroupReply.body, &createdGroup); err != nil {
		t.Fatalf("decode budget group: %v", err)
	}
	expectStatus(t, "update budget group", client.call(t, http.MethodPatch, "/api/v1/budget-groups/"+createdGroup.ID, createdGroupReply.etag,
		`{"daily_cost_limit":"125"}`), http.StatusOK)

	// Verify stored audit rows have redacted diffs and never contain raw secret.
	var keyAfter, pauseBefore, pauseAfter, groupBefore, groupAfter []byte
	if err := pool.QueryRow(t.Context(), `SELECT after_value FROM olp.audit WHERE action='api_key.create' AND resource_id=$1`, createdKey.ID).Scan(&keyAfter); err != nil {
		t.Fatalf("query api_key.create audit: %v", err)
	}
	if len(keyAfter) == 0 || strings.Contains(string(keyAfter), createdKey.Secret) || !strings.Contains(string(keyAfter), "Compliance Key") {
		t.Fatalf("unexpected api_key.create after_value: %s", string(keyAfter))
	}
	if err := pool.QueryRow(t.Context(), `SELECT before_value, after_value FROM olp.audit WHERE action='api_key.pause' AND resource_id=$1`, createdKey.ID).Scan(&pauseBefore, &pauseAfter); err != nil {
		t.Fatalf("query api_key.pause audit: %v", err)
	}
	if !strings.Contains(string(pauseBefore), `"paused": false`) || !strings.Contains(string(pauseAfter), `"paused": true`) {
		t.Fatalf("unexpected api_key.pause diff: before=%s after=%s", string(pauseBefore), string(pauseAfter))
	}
	if err := pool.QueryRow(t.Context(), `SELECT before_value, after_value FROM olp.audit WHERE action='budget_group.update' AND resource_id=$1`, createdGroup.ID).Scan(&groupBefore, &groupAfter); err != nil {
		t.Fatalf("query budget_group.update audit: %v", err)
	}
	if !strings.Contains(string(groupBefore), "50") || !strings.Contains(string(groupAfter), "125") {
		t.Fatalf("unexpected budget_group.update diff: before=%s after=%s", string(groupBefore), string(groupAfter))
	}

	// 3. Seed management-token and system audit rows with specific source_ip and formula characters.
	tokenID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.management_tokens(id,lookup_id,digest,name,scopes,all_projects,project_ids,created_by,etag,expires_at)
		VALUES($1,$2,decode(repeat('11',32),'hex'),'=EVIL_TOKEN','["read"]'::jsonb,true,'[]'::jsonb,$3,$1,now()+interval '1 day')`,
		tokenID, "tok_"+tokenID[:8], ownerID)
	tokenEventID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.audit(id,actor_management_token_id,action,resource_type,resource_id,outcome,source_ip,user_agent_family,before_value,after_value)
		VALUES($1,$2,'budget_group.update','budget_group',$3,'success','198.51.100.42','curl','{"daily_cost_limit":"10"}'::jsonb,'{"daily_cost_limit":"99"}'::jsonb)`,
		tokenEventID, tokenID, createdGroup.ID)
	systemEventID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.audit(id,action,resource_type,resource_id,outcome,source_ip,user_agent_family)
		VALUES($1,'retention.purge','audit','batch-1','success','203.0.113.9','other')`,
		systemEventID)

	// 4. Verify GET /api/v1/audit filters accurately by actor_type, actor_management_token_id, and source_ip.
	tokenFilterReply := expectStatus(t, "filter by management_token and source_ip",
		client.call(t, http.MethodGet, "/api/v1/audit?actor_type=management_token&actor_management_token_id="+tokenID+"&source_ip=198.51.100.42", "", ""),
		http.StatusOK)
	var listResp struct {
		Items []struct {
			ID          string          `json:"id"`
			ActorType   string          `json:"actor_type"`
			SourceIP    *string         `json:"source_ip"`
			BeforeValue json.RawMessage `json:"before_value"`
			AfterValue  json.RawMessage `json:"after_value"`
		} `json:"items"`
	}
	if err := json.Unmarshal(tokenFilterReply.body, &listResp); err != nil {
		t.Fatalf("decode audit list: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].ID != tokenEventID || listResp.Items[0].ActorType != "management_token" {
		t.Fatalf("unexpected filtered audit items: %+v", listResp.Items)
	}
	if !strings.Contains(string(listResp.Items[0].BeforeValue), "10") || !strings.Contains(string(listResp.Items[0].AfterValue), "99") {
		t.Fatalf("missing diff payloads in API response: %+v", listResp.Items[0])
	}

	// Verify system actor_type filter.
	sysReply := expectStatus(t, "filter by system actor_type",
		client.call(t, http.MethodGet, "/api/v1/audit?actor_type=system&source_ip=203.0.113.9", "", ""),
		http.StatusOK)
	var sysResp struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(sysReply.body, &sysResp); err != nil {
		t.Fatalf("decode system audit list: %v", err)
	}
	if len(sysResp.Items) != 1 || sysResp.Items[0].ID != systemEventID {
		t.Fatalf("unexpected system audit items: %+v", sysResp.Items)
	}

	// Verify invalid filters are rejected with 400 or 422.
	for _, bad := range []string{
		"/api/v1/audit?actor_type=invalid",
		"/api/v1/audit?actor_management_token_id=not-a-uuid",
		"/api/v1/audit?source_ip=not-an-ip",
	} {
		resp := client.call(t, http.MethodGet, bad, "", "")
		if resp.status != http.StatusBadRequest && resp.status != http.StatusUnprocessableEntity {
			t.Fatalf("GET %s = %d, want 400 or 422", bad, resp.status)
		}
	}

	// 5. Verify streaming gzip CSV export honors filters and sanitizes formula cells.
	csvReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, client.server.URL+"/api/v1/audit/export.csv?actor_management_token_id="+tokenID, nil)
	if err != nil {
		t.Fatal(err)
	}
	csvReq.AddCookie(&http.Cookie{Name: access.SessionCookie, Value: client.token})
	csvReq.Header.Set("Accept-Encoding", "gzip")
	csvResp, err := http.DefaultClient.Do(csvReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = csvResp.Body.Close() }()
	if csvResp.StatusCode != http.StatusOK {
		t.Fatalf("CSV export status = %d, want 200", csvResp.StatusCode)
	}
	if !strings.Contains(csvResp.Header.Get("Content-Disposition"), "olp-audit.csv") {
		t.Fatalf("CSV export Content-Disposition = %q, want olp-audit.csv", csvResp.Header.Get("Content-Disposition"))
	}
	if csvResp.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("CSV export Vary = %q, want Accept-Encoding", csvResp.Header.Get("Vary"))
	}
	var csvReader io.Reader = csvResp.Body
	if csvResp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(csvResp.Body)
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		defer func() { _ = gz.Close() }()
		csvReader = gz
	}
	csvBytes, err := io.ReadAll(csvReader)
	if err != nil {
		t.Fatalf("read CSV: %v", err)
	}
	records, err := csv.NewReader(strings.NewReader(string(csvBytes))).ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected header + 1 CSV row, got %d", len(records))
	}
	if records[1][6] != "'=EVIL_TOKEN" {
		t.Fatalf("expected sanitized actor_label '=EVIL_TOKEN, got %q", records[1][6])
	}
	if !strings.Contains(records[1][13], "10") || !strings.Contains(records[1][14], "99") {
		t.Fatalf("expected before/after diffs in CSV, got %q / %q", records[1][13], records[1][14])
	}

	// 6. Verify streaming JSONL export honors filters.
	jsonlReply := expectStatus(t, "export jsonl",
		client.call(t, http.MethodGet, "/api/v1/audit/export.jsonl?actor_management_token_id="+tokenID, "", ""),
		http.StatusOK)
	lines := strings.Split(strings.TrimSpace(string(jsonlReply.body)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 JSONL line, got %d: %s", len(lines), string(jsonlReply.body))
	}
	if !strings.Contains(lines[0], tokenEventID) || !strings.Contains(lines[0], `"daily_cost_limit"`) {
		t.Fatalf("unexpected JSONL line: %s", lines[0])
	}

	// 7. Verify 10,000-row cap returns HTTP 422 export_too_large.
	mustExec(t, pool, `INSERT INTO olp.audit(id,action,resource_type,outcome,source_ip)
		SELECT gen_random_uuid(),'bulk.event','audit','success','198.51.100.99' FROM generate_series(1, 10001)`)
	for _, path := range []string{
		"/api/v1/audit/export.csv?source_ip=198.51.100.99",
		"/api/v1/audit/export.jsonl?source_ip=198.51.100.99",
	} {
		over := expectStatus(t, "over 10000 rows "+path, client.call(t, http.MethodGet, path, "", ""), http.StatusUnprocessableEntity)
		if !strings.Contains(string(over.body), "export_too_large") {
			t.Fatalf("%s returned %s, want export_too_large", path, string(over.body))
		}
	}
}
