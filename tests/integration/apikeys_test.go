//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/identity/keys"
	keysadmin "github.com/tyk-swe/olp/internal/identity/keys/admin"
	"github.com/tyk-swe/olp/internal/overview"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestOverviewReportsOnlyUsableAPIKeys(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectID := keyOwner(t, pool)
	_, otherProject := keyOwner(t, pool)
	managerID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Project manager','operator','assigned',$1::uuid)`, managerID)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'manager',$3)`, projectID, managerID, ownerID)
	client := managementHTTPAs(t, pool, managerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		(&overview.API{Access: server}).Register(mux)
	})
	addKey := func(project string, paused, expired, revoked bool) {
		t.Helper()
		id := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id,paused_at,expires_at,revoked_at)
			VALUES($1::uuid,$1::text,decode(repeat('00',32),'hex'),$1::text,$2,'{}',$1::uuid,$3,
			CASE WHEN $4 THEN now() END, CASE WHEN $5 THEN now() END, CASE WHEN $6 THEN now() END)`,
			id, ownerID, project, paused, expired, revoked)
	}
	check := func(step string, want bool) {
		t.Helper()
		reply := expectStatus(t, step, client.call(t, "GET", "/api/v1/overview", "", ""), http.StatusOK)
		var overview contract.OverviewResponse
		if err := json.Unmarshal(reply.body, &overview); err != nil {
			t.Fatal(err)
		}
		if overview.UsableApiKey != want {
			t.Errorf("%s: usable_api_key = %t, want %t", step, overview.UsableApiKey, want)
		}
	}
	addKey(otherProject, false, false, false)
	check("out-of-scope key", false)
	addKey(projectID, true, false, false)
	check("paused key", false)
	addKey(projectID, false, true, false)
	check("expired key", false)
	addKey(projectID, false, false, true)
	check("revoked key", false)
	addKey(projectID, false, false, false)
	check("active key", true)
}

func TestRoutingPolicyWritesMoveOnlyTheirKeysETag(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectID := keyOwner(t, pool)
	client := managementHTTPAs(t, pool, ownerID, func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		keysadmin.NewAPI(server, keys.NewOverlapRecorder(pool, slog.New(slog.DiscardHandler)), security.auth).Register(mux)
		(&routes.Server{Access: server}).Register(mux)
	})
	created := func(name string) (string, string) {
		t.Helper()
		reply := expectStatus(t, "create "+name, client.call(t, "POST", "/api/v1/api-keys", "",
			fmt.Sprintf(`{"name":%q,"project_id":%q,"allow_all_routes":true}`, name, projectID)), http.StatusCreated)
		var key struct{ ID string }
		if err := json.Unmarshal(reply.body, &key); err != nil {
			t.Fatal(err)
		}
		return key.ID, reply.etag
	}
	current := func(id string) string {
		t.Helper()
		return expectStatus(t, "read key", client.call(t, "GET", "/api/v1/api-keys/"+id, "", ""), http.StatusOK).etag
	}
	target, before := created("target")
	bystander, untouched := created("bystander")
	policy := "/api/v1/routing-policies/api-key/" + target
	written := expectStatus(t, "write key policy", client.call(t, "PUT", policy, before, `{"allowed_strategies":[]}`), http.StatusOK)
	if got := current(target); got == before || got != written.etag {
		t.Errorf("key ETag after a policy write = %q, was %q, reply %q", got, before, written.etag)
	}
	if got := current(bystander); got != untouched {
		t.Errorf("a policy write moved another key's ETag from %q to %q", untouched, got)
	}
	expectStatus(t, "write with the stale ETag", client.call(t, "PUT", policy, before, `{"allowed_strategies":[]}`), http.StatusPreconditionFailed)
	expectStatus(t, "delete key policy", client.call(t, "DELETE", policy, written.etag, ""), http.StatusNoContent)
	if got := current(target); got == written.etag {
		t.Errorf("deleting the key policy kept ETag %q", got)
	}
}

func keyOwner(t *testing.T, pool *pgxpool.Pool) (string, string) {
	t.Helper()
	ownerID, projectID := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,$1::text||'@example.com','API key owner','owner',$1::uuid)`, ownerID)
	mustExec(t, pool, `INSERT INTO olp.projects(id,name,etag,created_by) VALUES($1::uuid,$1::text,$1::uuid,$2)`, projectID, ownerID)
	return ownerID, projectID
}

func TestAPIKeyListSearchAndFilters(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectA := keyOwner(t, pool)
	otherOwnerID, projectB := keyOwner(t, pool)

	managerID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Project A manager','operator','assigned',$1::uuid)`, managerID)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'manager',$3)`, projectA, managerID, ownerID)

	register := func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		keysadmin.NewAPI(server, keys.NewOverlapRecorder(pool, slog.New(slog.DiscardHandler)), security.auth).Register(mux)
	}
	ownerClient := managementHTTPAs(t, pool, ownerID, register)
	managerClient := managementHTTPAs(t, pool, managerID, register)

	insertKey := func(name, lookupID, creator string, project *string, paused, expired, revoked bool) string {
		t.Helper()
		id := uuid.NewString()
		mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id,paused_at,expires_at,revoked_at)
			VALUES($1::uuid,$2,decode(repeat('00',32),'hex'),$3,$4,'{"scopes":["inference"],"allowed_routes":[]}',$1::uuid,$5,
			CASE WHEN $6 THEN now() END, CASE WHEN $7 THEN now()-interval '1 minute' END, CASE WHEN $8 THEN now() END)`,
			id, lookupID, name, creator, project, paused, expired, revoked)
		return id
	}

	kActiveA := insertKey("prod-checkout-gateway", "lk_prod_100%_a", ownerID, &projectA, false, false, false)
	kPausedA := insertKey("prod-checkout-paused", "lk_paused_a", ownerID, &projectA, true, false, false)
	kExpiredPausedA := insertKey("prod-checkout-expired", "lk_expired_a", ownerID, &projectA, true, true, false)
	kRevokedExpiredA := insertKey("prod-checkout-revoked", "lk_revoked_a", otherOwnerID, &projectA, true, true, true)
	kActiveB := insertKey("prod-search-worker", "lk_search_b", otherOwnerID, &projectB, false, false, false)
	kInstall := insertKey("global-ops-key", "lk_global_01", ownerID, nil, false, false, false)

	listIDs := func(client *managementClient, path string) ([]string, *string) {
		t.Helper()
		reply := expectStatus(t, "list "+path, client.call(t, http.MethodGet, path, "", ""), http.StatusOK)
		var page struct {
			Items      []struct{ ID string } `json:"items"`
			NextCursor *string               `json:"next_cursor"`
		}
		if err := json.Unmarshal(reply.body, &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(page.Items))
		for i, item := range page.Items {
			ids[i] = item.ID
		}
		return ids, page.NextCursor
	}

	hasOnly := func(t *testing.T, label string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %d keys (%v), want %d (%v)", label, len(got), got, len(want), want)
		}
		set := make(map[string]bool, len(got))
		for _, id := range got {
			set[id] = true
		}
		for _, id := range want {
			if !set[id] {
				t.Fatalf("%s: missing expected key %s in %v", label, id, got)
			}
		}
	}

	// Wildcard escaping on q against lookup_id and case-insensitive name match
	got, _ := listIDs(ownerClient, "/api/v1/api-keys?q=100%25")
	hasOnly(t, "q wildcard escaped", got, kActiveA)

	got, _ = listIDs(ownerClient, "/api/v1/api-keys?q=CHECKOUT")
	hasOnly(t, "q case-insensitive name", got, kActiveA, kPausedA, kExpiredPausedA, kRevokedExpiredA)

	// Status precedence: revoked > expired > paused > active
	got, _ = listIDs(ownerClient, "/api/v1/api-keys?status=active")
	hasOnly(t, "status=active", got, kActiveA, kActiveB, kInstall)
	got, _ = listIDs(ownerClient, "/api/v1/api-keys?status=paused")
	hasOnly(t, "status=paused", got, kPausedA)
	got, _ = listIDs(ownerClient, "/api/v1/api-keys?status=expired")
	hasOnly(t, "status=expired", got, kExpiredPausedA)
	got, _ = listIDs(ownerClient, "/api/v1/api-keys?status=revoked")
	hasOnly(t, "status=revoked", got, kRevokedExpiredA)

	// Project filter (UUID and installation sentinel)
	got, _ = listIDs(ownerClient, "/api/v1/api-keys?project_id=installation")
	hasOnly(t, "project_id=installation", got, kInstall)
	got, _ = listIDs(ownerClient, "/api/v1/api-keys?project_id="+projectB)
	hasOnly(t, "project_id=projectB", got, kActiveB)

	// Combined filters + cursor pagination
	page1, next := listIDs(ownerClient, "/api/v1/api-keys?q=prod-checkout&project_id="+projectA+"&created_by="+ownerID+"&limit=2")
	if len(page1) != 2 || next == nil {
		t.Fatalf("expected 2 items and next_cursor, got %d items, next=%v", len(page1), next)
	}
	page2, next2 := listIDs(ownerClient, "/api/v1/api-keys?q=prod-checkout&project_id="+projectA+"&created_by="+ownerID+"&limit=2&cursor="+*next)
	if len(page2) != 1 || next2 != nil {
		t.Fatalf("expected 1 item on page 2 and nil next_cursor, got %d items, next=%v", len(page2), next2)
	}
	hasOnly(t, "paginated combined filters", append(page1, page2...), kActiveA, kPausedA, kExpiredPausedA)

	// Principal project scope enforcement
	got, _ = listIDs(managerClient, "/api/v1/api-keys?project_id="+projectB)
	hasOnly(t, "scoped manager requesting other project", got)
	got, _ = listIDs(managerClient, "/api/v1/api-keys?project_id=installation")
	hasOnly(t, "scoped manager requesting installation", got)
	got, _ = listIDs(managerClient, "/api/v1/api-keys?status=active")
	hasOnly(t, "scoped manager active keys", got, kActiveA)
}

func TestAPIKeyBulkLifecycle(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	ownerID, projectA := keyOwner(t, pool)
	_, projectB := keyOwner(t, pool)

	managerID := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag) VALUES($1::uuid,$1::text||'@example.com','Project A manager','operator','assigned',$1::uuid)`, managerID)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by) VALUES($1,$2,'manager',$3)`, projectA, managerID, ownerID)

	register := func(mux *http.ServeMux, server *access.Server, security managementSecurity) {
		keysadmin.NewAPI(server, keys.NewOverlapRecorder(pool, slog.New(slog.DiscardHandler)), security.auth).Register(mux)
	}
	ownerClient := managementHTTPAs(t, pool, ownerID, register)
	managerClient := managementHTTPAs(t, pool, managerID, register)

	createKey := func(name, project string) (string, string) {
		t.Helper()
		reply := expectStatus(t, "create "+name, ownerClient.call(t, http.MethodPost, "/api/v1/api-keys", "",
			fmt.Sprintf(`{"name":%q,"project_id":%q,"allow_all_routes":true}`, name, project)), http.StatusCreated)
		var out struct{ ID string }
		if err := json.Unmarshal(reply.body, &out); err != nil {
			t.Fatal(err)
		}
		return out.ID, reply.etag
	}

	k1, etag1 := createKey("bulk-1", projectA)
	k2, etag2 := createKey("bulk-2", projectA)
	kStale, _ := createKey("bulk-stale", projectA)
	kForbidden, etagForbidden := createKey("bulk-other-project", projectB)
	kMissing := uuid.NewString()

	// Pass an explicit empty key because the test client generates one by default.
	expectStatus(t, "missing idempotency key", managerClient.call(t, http.MethodPost, "/api/v1/api-keys/bulk", "",
		fmt.Sprintf(`{"action":"pause","items":[{"id":%q,"etag":%q}]}`, k1, etag1), ""), http.StatusBadRequest)

	var seqBefore int64
	if err := pool.QueryRow(t.Context(), `SELECT sequence FROM olp.runtime_authority WHERE singleton`).Scan(&seqBefore); err != nil {
		t.Fatal(err)
	}

	pauseBody := fmt.Sprintf(`{"action":"pause","items":[{"id":%q,"etag":%q},{"id":%q,"etag":%q},{"id":%q,"etag":%q},{"id":%q,"etag":%q},{"id":%q,"etag":%q}]}`,
		k1, etag1, k2, etag2, kStale, uuid.NewString(), kForbidden, etagForbidden, kMissing, uuid.NewString())
	pauseRes := expectStatus(t, "bulk pause mixed", managerClient.call(t, http.MethodPost, "/api/v1/api-keys/bulk", "", pauseBody, "bulk-pause-1"), http.StatusOK)

	var bulkReply struct {
		Action    string `json:"action"`
		Succeeded []struct {
			ID       string  `json:"id"`
			ETag     string  `json:"etag"`
			PausedAt *string `json:"paused_at"`
		} `json:"succeeded"`
		Failed []struct {
			ID     string `json:"id"`
			Status int    `json:"status"`
			Code   string `json:"code"`
		} `json:"failed"`
		RuntimeGeneration *struct {
			ID       string `json:"id"`
			Sequence int64  `json:"sequence"`
		} `json:"runtime_generation"`
	}
	if err := json.Unmarshal(pauseRes.body, &bulkReply); err != nil {
		t.Fatal(err)
	}
	if len(bulkReply.Succeeded) != 2 || len(bulkReply.Failed) != 3 {
		t.Fatalf("expected 2 succeeded and 3 failed, got %+v", bulkReply)
	}
	if bulkReply.RuntimeGeneration == nil || bulkReply.RuntimeGeneration.Sequence != seqBefore+1 {
		t.Fatalf("expected exactly one authority advance to %d, got %+v", seqBefore+1, bulkReply.RuntimeGeneration)
	}

	// Verify per-key audit rows were written
	var auditCount int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM olp.audit WHERE action='api_key.pause' AND resource_id IN ($1,$2)`, k1, k2).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 2 {
		t.Fatalf("expected 2 api_key.pause audit events, got %d", auditCount)
	}

	// Replaying with the same Idempotency-Key returns the cached response without advancing authority
	replayRes := expectStatus(t, "bulk pause replay", managerClient.call(t, http.MethodPost, "/api/v1/api-keys/bulk", "", pauseBody, "bulk-pause-1"), http.StatusOK)
	if string(replayRes.body) != string(pauseRes.body) {
		t.Fatalf("replay response differed:\ngot:  %s\nwant: %s", replayRes.body, pauseRes.body)
	}
	var seqAfterReplay int64
	if err := pool.QueryRow(t.Context(), `SELECT sequence FROM olp.runtime_authority WHERE singleton`).Scan(&seqAfterReplay); err != nil {
		t.Fatal(err)
	}
	if seqAfterReplay != seqBefore+1 {
		t.Fatalf("replay advanced authority sequence to %d, want %d", seqAfterReplay, seqBefore+1)
	}

	// Bulk resume using updated ETags
	resumeBody := fmt.Sprintf(`{"action":"resume","items":[{"id":%q,"etag":%q},{"id":%q,"etag":%q}]}`,
		bulkReply.Succeeded[0].ID, bulkReply.Succeeded[0].ETag, bulkReply.Succeeded[1].ID, bulkReply.Succeeded[1].ETag)
	resumeRes := expectStatus(t, "bulk resume", managerClient.call(t, http.MethodPost, "/api/v1/api-keys/bulk", "", resumeBody, "bulk-resume-1"), http.StatusOK)
	if err := json.Unmarshal(resumeRes.body, &bulkReply); err != nil {
		t.Fatal(err)
	}
	if len(bulkReply.Succeeded) != 2 || len(bulkReply.Failed) != 0 {
		t.Fatalf("expected 2 resumed and 0 failed, got %+v", bulkReply)
	}

	// Bulk revoke using updated ETags
	revokeBody := fmt.Sprintf(`{"action":"revoke","items":[{"id":%q,"etag":%q},{"id":%q,"etag":%q}]}`,
		bulkReply.Succeeded[0].ID, bulkReply.Succeeded[0].ETag, bulkReply.Succeeded[1].ID, bulkReply.Succeeded[1].ETag)
	revokeRes := expectStatus(t, "bulk revoke", managerClient.call(t, http.MethodPost, "/api/v1/api-keys/bulk", "", revokeBody, "bulk-revoke-1"), http.StatusOK)
	if err := json.Unmarshal(revokeRes.body, &bulkReply); err != nil {
		t.Fatal(err)
	}
	if len(bulkReply.Succeeded) != 2 || len(bulkReply.Failed) != 0 {
		t.Fatalf("expected 2 revoked and 0 failed, got %+v", bulkReply)
	}
}
