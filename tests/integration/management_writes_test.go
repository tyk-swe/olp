//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/settings"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/pricebook/admin"
	"github.com/tyk-swe/olp/internal/usage/rates"
	reportsadmin "github.com/tyk-swe/olp/internal/usage/reports/admin"
	"github.com/tyk-swe/olp/internal/usage/savedviews"
	"github.com/tyk-swe/olp/tests/harness"
)

func projectClient(t *testing.T, pool *pgxpool.Pool, owner string) *managementClient {
	t.Helper()
	return managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		projects.New(server, nil).Register(mux)
	})
}

func blockedRow(t *testing.T, pool *pgxpool.Pool, statement, id string) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), statement, id); err != nil {
		t.Fatal(err)
	}
	return tx
}

func waitForWriters(t *testing.T, pool *pgxpool.Pool, tx pgx.Tx, count int) {
	t.Helper()
	harness.Eventually(t, "blocked writes", 2*time.Second, func() (bool, string) {
		var writers int
		err := pool.QueryRow(t.Context(), `WITH RECURSIVE blocked(pid) AS (
			SELECT $1::int UNION SELECT a.pid FROM pg_stat_activity a JOIN blocked b ON b.pid=ANY(pg_blocking_pids(a.pid))
		) SELECT count(*)-1 FROM blocked`, int32(tx.Conn().PgConn().PID())).Scan(&writers)
		return err == nil && writers >= count, fmt.Sprintf("blocked %d of %d, %v", writers, count, err)
	})
}

func asyncWrite(ctx context.Context, c *managementClient, method, path, etag, body string, key ...string) <-chan apiResult {
	result := make(chan apiResult, 1)
	go func() {
		response, err := c.tryCall(ctx, method, path, etag, body, key...)
		if err != nil {
			result <- apiResult{body: []byte(err.Error())}
			return
		}
		result <- response
	}()
	return result
}

func TestConcurrentCreationReplaysOnce(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	client := projectClient(t, pool, owner)
	key := uuid.NewString()
	write := func(name string) <-chan apiResult {
		return asyncWrite(t.Context(), client, "POST", "/api/v1/projects", "", `{"name":"`+name+`"}`, key)
	}
	first, second := write("same"), write("same")
	a := expectStatus(t, "create", <-first, http.StatusCreated)
	b := expectStatus(t, "replay", <-second, http.StatusCreated)
	if a.location == "" || a.location != b.location || a.etag != b.etag {
		t.Fatalf("different results: %s and %s", a.body, b.body)
	}
	expectStatus(t, "key reused with different target", <-write("different"), http.StatusConflict)
	var rows, audits, replays int
	err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM olp.projects WHERE name='same'),
		(SELECT count(*) FROM olp.audit WHERE action='project.create'),(SELECT count(*) FROM olp.replays WHERE actor=$1 AND key=$2)`, owner, key).Scan(&rows, &audits, &replays)
	if err != nil || rows != 1 || audits != 1 || replays != 1 {
		t.Fatalf("projects=%d audits=%d replays=%d, %v", rows, audits, replays, err)
	}
}

func TestPricingWorkersWaitForManualPublication(t *testing.T) {
	t.Parallel()
	for _, job := range []string{"bootstrap", "sync"} {
		t.Run(job, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, _ := harness.Database(t)
			owner, _ := keyOwner(t, pool)
			signed, err := catalog.Embedded()
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if job == "sync" {
				// On an initialized installation only the revision number races.
				mustExec(t, pool, "INSERT INTO olp.pricing_currency(singleton,currency) VALUES(true,'USD')")
				mustExec(t, pool, `INSERT INTO olp.pricing_sources(id,name,format,etag,sync_interval_seconds,auto_publish)
					VALUES(gen_random_uuid(),'test','catalog',gen_random_uuid(),60,true)`)
				want = 2
			}
			// Hold the same transaction lock as POST /pricing/revisions and
			// leave its first revision invisible until the worker is waiting.
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := database.Acquire(ctx, tx, database.Root("pricing_revisions", "", database.Exclusive)); err != nil {
				t.Fatal(err)
			}
			normalizer := pricebook.NewNormalizer(vendors.Kind)
			prices := []rates.Price{{ProviderKind: "openai", Model: "manual", Operation: "generation", Currency: "USD", PerRequest: new("1")}}
			if _, err := pricebook.CreateRevision(ctx, tx, owner, time.Now(), prices, normalizer); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if job == "bootstrap" {
					_, err := admin.BootstrapCatalog(ctx, pool, signed, normalizer, nil)
					done <- err
					return
				}
				worker := admin.SyncWorker{Pool: pool, Catalog: signed, Normalizer: normalizer}
				_, err := worker.RunOnce(ctx)
				done <- err
			}()
			waitForWriters(t, pool, tx, 1)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var got int
			if err := pool.QueryRow(ctx, "SELECT max(revision) FROM olp.pricing_revisions").Scan(&got); err != nil || got != want {
				t.Fatalf("latest revision = %d, %v, want %d", got, err, want)
			}
		})
	}
}

func TestRevocationPrecedesWaitingWrite(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	admin, _ := identityOwner(t, pool)
	actor, project := keyOwner(t, pool)
	manager := identityHTTP(t, pool, admin)
	client := projectClient(t, pool, actor)
	_, other := keyOwner(t, pool)
	input := string(encoded(t, map[string]any{"name": "project automation", "scopes": []string{"manage_projects"}, "expires_at": time.Now().Add(time.Hour)}))
	created := expectStatus(t, "create management token", manager.as(t, actor).call(t, "POST", "/api/v1/management-tokens", "", input), http.StatusCreated)
	var token struct{ Secret string }
	if err := json.Unmarshal(created.body, &token); err != nil || token.Secret == "" {
		t.Fatal("expected a management token")
	}
	machine := &managementClient{server: client.server, bearer: token.Secret}
	held := blockedRow(t, pool, "SELECT id FROM olp.users WHERE id=$1 FOR UPDATE", actor)
	revoke := asyncWrite(t.Context(), manager, "PATCH", "/api/v1/users/"+actor, `"`+actor+`"`, `{"active":false}`)
	waitForWriters(t, pool, held, 1)
	write := asyncWrite(t.Context(), client, "PATCH", "/api/v1/projects/"+project, `"`+project+`"`, `{"name":"stale"}`)
	delegated := asyncWrite(t.Context(), machine, "PATCH", "/api/v1/projects/"+other, `"`+other+`"`, `{"name":"stale-delegation"}`)
	waitForWriters(t, pool, held, 3)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "revoke", <-revoke, http.StatusOK)
	expectStatus(t, "revoked actor", <-write, http.StatusUnauthorized)
	expectStatus(t, "revoked token creator", <-delegated, http.StatusUnauthorized)
}

func TestCrossedPermissionChangesKeepAnOwner(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	first, _ := identityOwner(t, pool)
	second, _ := identityOwner(t, pool)
	client := identityHTTP(t, pool, first)
	other := client.as(t, second)
	etag := func(id string) string {
		return expectStatus(t, "profile", client.call(t, "GET", "/api/v1/users/"+id, "", ""), http.StatusOK).etag
	}
	one, two := etag(first), etag(second)
	a := asyncWrite(t.Context(), client, "PATCH", "/api/v1/users/"+second, two, `{"active":false}`)
	b := asyncWrite(t.Context(), other, "PATCH", "/api/v1/users/"+first, one, `{"active":false}`)
	left, right := <-a, <-b
	statuses := []int{left.status, right.status}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{http.StatusOK, http.StatusUnauthorized}) {
		t.Fatalf("crossed permission updates: %d %s, %d %s", left.status, left.body, right.status, right.body)
	}
}

func TestWriteLockTimeoutReturnsRetryableProblem(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project := keyOwner(t, pool)
	config := pool.Config()
	config.ConnConfig.RuntimeParams["lock_timeout"] = "100ms"
	limited, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(limited.Close)
	client := projectClient(t, limited, owner)
	held := blockedRow(t, pool, "SELECT id FROM olp.projects WHERE id=$1 FOR UPDATE", project)
	edit := func() apiResult {
		return client.call(t, "PATCH", "/api/v1/projects/"+project, `"`+project+`"`, `{"name":"eventually"}`)
	}
	failed := expectStatus(t, "lock timeout", edit(), http.StatusServiceUnavailable)
	if !strings.Contains(string(failed.body), "/management_write_busy") {
		t.Fatalf("lock failure: %s", failed.body)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "retry", edit(), http.StatusOK)
}

func TestGuardrailPublicationLockFailureIsRetryable(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	config := pool.Config()
	config.ConnConfig.RuntimeParams["lock_timeout"] = "100ms"
	limited, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(limited.Close)
	client := managementHTTPAs(t, limited, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		settings.NewAPI(server, "", func(ctx context.Context, tx pgx.Tx, actor string) error {
			_, err := release.Publish(ctx, tx, actor)
			return err
		}, nil).Register(mux)
	})
	etag := uuid.NewString()
	mustExec(t, pool, "INSERT INTO olp.settings(key,value,etag,updated_by) VALUES('guardrails.stream_window_bytes','65536',$1,$2)", etag, owner)
	held := blockedRow(t, pool, "SELECT sequence FROM olp.runtime_publication WHERE singleton=$1::text::boolean FOR UPDATE", "true")
	write := func() apiResult {
		return client.call(t, "PUT", "/api/v1/settings/guardrails.stream_window_bytes", `"`+etag+`"`, `{"value":"4096"}`)
	}
	failed := expectStatus(t, "publication contention", write(), http.StatusServiceUnavailable)
	if !strings.Contains(string(failed.body), "/management_write_busy") || failed.retryAfter == "" {
		t.Fatalf("retry header %q, response %s", failed.retryAfter, failed.body)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	mustExec(t, pool, `WITH definition AS (
	INSERT INTO olp.guardrails(id,name,type,latest_revision_id,active_revision_id,etag,created_by)
	VALUES($1,'invalid','builtin.keywords',$1,$1,$1,$2) RETURNING id)
	INSERT INTO olp.guardrail_revisions(id,guardrail_id,revision,created_by,configuration,timeout_ms,on_error)
	SELECT id,id,1,$2,'{}',100,'fail_closed' FROM definition`, id, owner)
	invalid := expectStatus(t, "incompatible guardrail", write(), http.StatusUnprocessableEntity)
	if !strings.Contains(string(invalid.body), `"value"`) {
		t.Fatalf("missing setting field error: %s", invalid.body)
	}
	mustExec(t, pool, "UPDATE olp.guardrails SET active_revision_id=NULL WHERE id=$1", id)
	expectStatus(t, "retry with the original version", write(), http.StatusOK)
}

// A stored project filter is checked again when its view moves, even though the
// edit does not resend it.
func TestSavedViewMoveRequiresAccessToStoredProjectFilter(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	other, manager := uuid.NewString(), uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.projects (id,name,etag,created_by) VALUES ($1::uuid,$1::text,$1::uuid,$2)`, other, f.ownerID)
	mustExec(t, pool, `INSERT INTO olp.users (id,email,display_name,role,etag,access_scope) VALUES ($1::uuid,$1::text||'@example.com','Manager','owner',$1::uuid,'assigned')`, manager)
	for _, project := range []string{f.projectID, other} {
		mustExec(t, pool, `INSERT INTO olp.project_members (project_id,user_id,role,added_by) VALUES ($1,$2,'manager',$3)`, project, manager, f.ownerID)
	}
	client := managementHTTP(t, pool, func(mux *http.ServeMux, s *access.Server, _ managementSecurity) {
		(&reportsadmin.API{Access: s}).Register(mux)
	}).as(t, manager)
	created := expectStatus(t, "create", client.call(t, http.MethodPost, "/api/v1/saved-views", "",
		`{"name":"Mine","scope":"usage","visibility":"personal","filters":{"project_id":"`+f.projectID+`"}}`), http.StatusCreated)
	var view savedviews.SavedView
	if err := json.Unmarshal(created.body, &view); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `DELETE FROM olp.project_members WHERE project_id=$1 AND user_id=$2`, f.projectID, manager)

	expectStatus(t, "move", client.call(t, http.MethodPatch, "/api/v1/saved-views/"+view.ID, created.etag,
		`{"visibility":"project","project_id":"`+other+`"}`), http.StatusNotFound)
	expectStatus(t, "rename", client.call(t, http.MethodPatch, "/api/v1/saved-views/"+view.ID, created.etag,
		`{"name":"Renamed"}`), http.StatusOK)
}

func TestOrganizationMemberWritesRejectStaleETag(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	member := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1::uuid,$1::text||'@example.com','Member','operator',$1::uuid)`, member)
	client := managementHTTPAs(t, pool, owner, func(mux *http.ServeMux, server *access.Server, _ managementSecurity) {
		projects.New(server, nil).Register(mux)
	})
	created := expectStatus(t, "create organization", client.call(t, http.MethodPost, "/api/v1/organizations", "", `{"name":"Stale members"}`), http.StatusCreated)
	var organization struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.body, &organization); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/organizations/" + organization.ID + "/members/" + member
	added := expectStatus(t, "add member", client.call(t, http.MethodPut, path, created.etag, `{"role":"viewer"}`), http.StatusNoContent)
	expectStatus(t, "stale promotion", client.call(t, http.MethodPut, path, created.etag, `{"role":"manager"}`), http.StatusPreconditionFailed)
	expectStatus(t, "stale removal", client.call(t, http.MethodDelete, path, created.etag, ""), http.StatusPreconditionFailed)
	var role string
	if err := pool.QueryRow(t.Context(), `SELECT role FROM olp.organization_members WHERE organization_id=$1 AND user_id=$2`, organization.ID, member).Scan(&role); err != nil || role != "viewer" {
		t.Fatalf("stale writes changed the membership: role=%q err=%v", role, err)
	}
	expectStatus(t, "current removal", client.call(t, http.MethodDelete, path, added.etag, ""), http.StatusNoContent)
}

func TestSavedViewRejectsStaleMutations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	view, err := savedviews.Create(ctx, pool, savedviews.CreateParams{
		Name: "Personal", Scope: savedviews.ScopeHistory, OwnerUserID: f.ownerID,
		Visibility: savedviews.VisibilityPersonal, Filters: savedviews.Filters{HasFeedback: new(false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	edit := savedviews.UpdateParams{ID: view.ID, ETag: view.ETag, Name: "Shared", Visibility: savedviews.VisibilityProject, ProjectID: &f.projectID, Filters: view.Filters}
	changed, err := savedviews.Update(ctx, pool, edit)
	if err != nil || changed.Filters.HasFeedback == nil || *changed.Filters.HasFeedback || changed.ETag == view.ETag {
		t.Fatalf("updated view: %+v, %v", changed, err)
	}
	if _, err := savedviews.Update(ctx, pool, edit); err == nil {
		t.Fatal("stale update applied")
	}
	if err := savedviews.Delete(ctx, pool, view.ID, view.ETag); err == nil {
		t.Fatal("stale delete applied")
	}
	if err := savedviews.Delete(ctx, pool, changed.ID, changed.ETag); err != nil {
		t.Fatal(err)
	}
}
