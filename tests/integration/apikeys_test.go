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
