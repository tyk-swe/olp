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
	"github.com/tyk-swe/olp/internal/projects"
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

func TestIndependentProjectWritesAndConflictingETags(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, first := keyOwner(t, pool)
	_, second := keyOwner(t, pool)
	client := projectClient(t, pool, owner)
	held := blockedRow(t, pool, "SELECT id FROM olp.projects WHERE id=$1 FOR UPDATE", first)
	change := func(id, name string) <-chan apiResult {
		return asyncWrite(t.Context(), client, "PATCH", "/api/v1/projects/"+id, `"`+id+`"`, `{"name":"`+name+`"}`)
	}
	one := change(first, "renamed")
	waitForWriters(t, pool, held, 1)
	conflict := change(first, "conflict")
	waitForWriters(t, pool, held, 2)
	select {
	case got := <-change(second, "independent"):
		expectStatus(t, "independent project", got, http.StatusOK)
	case <-time.After(time.Second):
		t.Fatal("unrelated project waited for a blocked edit")
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "original write", <-one, http.StatusOK)
	expectStatus(t, "stale write", <-conflict, http.StatusPreconditionFailed)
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

func TestConcurrentFirstUseOfAKeyForDifferentCreates(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	actor, _ := keyOwner(t, pool)
	client := projectClient(t, pool, actor)
	held, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(t.Context()) }()
	if _, err := held.Exec(t.Context(), "LOCK TABLE olp.projects IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	create := func(body string) <-chan apiResult {
		return asyncWrite(t.Context(), client, "POST", "/api/v1/projects", "", body, key)
	}
	first := create(`{"name":"one"}`)
	waitForWriters(t, pool, held, 1)
	second := create(`{"name":"two"}`)
	waitForWriters(t, pool, held, 2)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, "key owner", <-first, http.StatusCreated)
	conflict := expectStatus(t, "conflicting first submission", <-second, http.StatusConflict)
	if !strings.Contains(string(conflict.body), "/idempotency_conflict") {
		t.Fatalf("conflict: %s", conflict.body)
	}
	var projects, audits int
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM olp.projects WHERE name IN ('one','two')),
		(SELECT count(*) FROM olp.audit WHERE action='project.create')`).Scan(&projects, &audits); err != nil || projects != 1 || audits != 1 {
		t.Fatalf("conflicting request persisted a change: projects=%d audits=%d error=%v", projects, audits, err)
	}
}
