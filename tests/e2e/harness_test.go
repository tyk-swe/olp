//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/tests/harness"
)

type service struct{ *harness.Service }

func (s *service) withT(t *testing.T) *service {
	return &service{s.Service.WithT(t)}
}

func startService(t *testing.T) *service {
	t.Helper()
	pool, databaseURL := harness.Database(t)
	env := harness.NewEnvironment(t, databaseURL, "Service test")
	return &service{harness.StartProcess(t, pool, env)}
}

func sameJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (s *service) expectStatus(c *harness.Caller, method, path string, body any, headers map[string]string, want int) {
	s.T.Helper()
	if status, raw := s.Do(c, method, path, body, headers); status != want {
		s.T.Fatalf("%s %s: %s, want %d", method, path, describe(status, raw), want)
	}
}

func (s *service) assignProjectMember(owner *harness.Caller, email, userRole, projectID, projectRole string) (*harness.Caller, string) {
	s.T.Helper()
	invited := s.Invite(owner, email, userRole)
	profile := s.Want(invited, "GET", "/api/v1/profile", nil, nil, http.StatusOK)
	userID := profile["id"].(string)
	s.Want(owner, "PATCH", "/api/v1/users/"+userID, map[string]any{"access_scope": "assigned"}, harness.ETag(profile), http.StatusOK)
	if projectID != "" {
		project := s.Want(owner, "GET", "/api/v1/projects/"+projectID, nil, nil, http.StatusOK)
		s.Want(owner, "PUT", "/api/v1/projects/"+projectID+"/members/"+userID, map[string]any{"role": projectRole}, harness.ETag(project), http.StatusOK)
	}
	return s.Login(email), userID
}

func auditActions(t *testing.T, s *service, resource string) []string {
	t.Helper()
	rows, err := s.Pool.Query(t.Context(), `SELECT action COLLATE "C" FROM olp.audit WHERE resource_id::text=$1 ORDER BY 1`, resource)
	if err != nil {
		t.Fatal(err)
	}
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return actions
}

func TestStartupPortCollision(t *testing.T) {
	t.Parallel()
	pool, databaseURL := harness.Database(t)
	env := harness.NewEnvironment(t, databaseURL, "Service test")
	occupied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer occupied.Close()
	attempts := 0
	addresses := func(t *testing.T) (string, string) {
		attempts++
		public, private := harness.FreeAddresses(t)
		if attempts == 1 {
			private = strings.TrimPrefix(occupied.URL, "http://")
		}
		return public, private
	}
	s := harness.StartProcessAttempt(t, pool, env, addresses, time.Now().Add(harness.StartupLimit), 3)
	if attempts < 2 || attempts > 3 {
		t.Fatalf("startup attempts = %d, want 2 or 3", attempts)
	}
	s.Owner()
}

func describe(status int, raw []byte) string { return fmt.Sprintf("status %d: %s", status, raw) }

func TestStartupDeadlineIncludesRuntimeRefresh(t *testing.T) {
	t.Parallel()
	pool, databaseURL := harness.Database(t)
	env := harness.NewEnvironment(t, databaseURL, "Startup deadline")
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "LOCK TABLE olp.runtime_releases IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	public, private := harness.FreeAddresses(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, harness.Required(t, "OLP_TEST_BINARY"), "gateway", "--startup-timeout=1s")
	cmd.Env = env.List(map[string]string{"OLP_LISTEN_ADDR": public, "OLP_OBSERVABILITY_LISTEN_ADDR": private, "OLP_PUBLIC_ORIGIN": "http://" + public})
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	harness.Eventually(t, "runtime refresh waiting for the release", 2*time.Second, func() (bool, string) {
		var blocked bool
		err := pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1::integer=ANY(pg_blocking_pids(pid)))", int32(tx.Conn().PgConn().PID())).Scan(&blocked)
		return err == nil && blocked, fmt.Sprint(err)
	})
	if err := <-done; err == nil || ctx.Err() != nil || !strings.Contains(logs.String(), context.DeadlineExceeded.Error()) {
		t.Fatalf("gateway did not stop at the startup deadline, exit=%v limit=%v logs=%s", err, ctx.Err(), logs.String())
	}
}
