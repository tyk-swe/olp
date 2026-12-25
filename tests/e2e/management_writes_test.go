//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestKeyCreationsReplayAfterTheirExpiryPasses(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	expiry := time.Now().UTC().Add(2 * time.Second)
	keyBody := map[string]any{"allow_all_routes": true, "name": "short lived", "scopes": []string{"inference"}, "expires_at": expiry}
	tokenBody := map[string]any{"name": "short lived", "scopes": []string{"keys"}, "expires_at": expiry}
	keyRetry, tokenRetry := harness.Idempotent(), harness.Idempotent()
	key := s.Want(owner, "POST", "/api/v1/api-keys", keyBody, keyRetry, http.StatusCreated)["id"]
	token := s.Want(owner, "POST", "/api/v1/management-tokens", tokenBody, tokenRetry, http.StatusCreated)["id"]
	time.Sleep(time.Until(expiry) + 50*time.Millisecond)
	s.expectStatus(owner, "POST", "/api/v1/api-keys", keyBody, harness.Idempotent(), http.StatusUnprocessableEntity)
	s.expectStatus(owner, "POST", "/api/v1/management-tokens", tokenBody, harness.Idempotent(), http.StatusUnprocessableEntity)
	if replayed := s.Want(owner, "POST", "/api/v1/api-keys", keyBody, keyRetry, http.StatusCreated)["id"]; replayed != key {
		t.Errorf("API key retried after expiry created %v, want replay of %v", replayed, key)
	}
	if replayed := s.Want(owner, "POST", "/api/v1/management-tokens", tokenBody, tokenRetry, http.StatusCreated)["id"]; replayed != token {
		t.Errorf("management token retried after expiry created %v, want replay of %v", replayed, token)
	}
}

func TestNotificationRuleRejectsNullEnabled(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	ownerID := s.Want(owner, "GET", "/api/v1/profile", nil, nil, http.StatusOK)["id"].(string)
	destination := uuid.NewString()
	if _, err := s.Pool.Exec(t.Context(), `INSERT INTO olp.notification_destinations(id,name,url,etag,created_by)
 VALUES($1,'notification validation','https://hooks.example.com/olp',$1,$2)`, destination, ownerID); err != nil {
		t.Fatal(err)
	}
	rule := s.Want(owner, "POST", "/api/v1/notifications/rules", map[string]any{
		"name": "disabled", "event": "provider.grant.lapsed", "destination_id": destination, "enabled": false,
	}, harness.Idempotent(), http.StatusCreated)
	path := "/api/v1/notifications/rules/" + rule["id"].(string)
	current := s.Want(owner, "GET", path, nil, nil, http.StatusOK)
	status, raw := s.Do(owner, "PATCH", path, map[string]any{"enabled": nil}, harness.Idempotent(harness.ETag(current)))
	if status != http.StatusUnprocessableEntity {
		t.Errorf("PATCH enabled=null: %s", describe(status, raw))
	}
	current = s.Want(owner, "GET", path, nil, nil, http.StatusOK)
	if current["enabled"] != false {
		t.Errorf("disabled rule after rejected null patch: enabled=%v", current["enabled"])
	}
	for _, enabled := range []bool{true, false} {
		s.Want(owner, "PATCH", path, map[string]any{"enabled": enabled}, harness.Idempotent(harness.ETag(current)), http.StatusOK)
		current = s.Want(owner, "GET", path, nil, nil, http.StatusOK)
		if current["enabled"] != enabled {
			t.Fatalf("enabled=%v, want %v", current["enabled"], enabled)
		}
	}
}

func TestConcurrentPublicationsPreserveBothEdits(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	caller := s.installationToken(owner, "publisher")
	key := s.Want(owner, "POST", "/api/v1/api-keys", map[string]any{"allow_all_routes": true, "name": "concurrent", "scopes": []string{"inference"}}, harness.Idempotent(), http.StatusCreated)
	apiKey := text(key, "id")
	const prefix = "/api/v1/routing-policies/"
	install := prefix + "installation/" + uuid.Nil.String()
	specific := prefix + "api-key/" + apiKey
	gate, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(t.Context(), "LOCK TABLE olp.runtime_releases IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	write := func(path, strategy string) <-chan error {
		current := s.Want(caller, "GET", path, nil, nil, http.StatusOK)
		headers := harness.Idempotent(harness.ETag(current))
		done := make(chan error, 1)
		go func() {
			status, raw, err := s.TryDo(caller, "PUT", path, map[string]any{"allowed_strategies": []string{strategy}}, headers)
			if err != nil || status != http.StatusOK {
				done <- fmt.Errorf("policy %s: %s %v", path, describe(status, raw), err)
				return
			}
			done <- nil
		}()
		return done
	}
	waitFor := func(n int) {
		t.Helper()
		s.Eventually("concurrent publication", 2*time.Second, func() (bool, string) {
			var blocked int
			err := s.Pool.QueryRow(t.Context(), `WITH RECURSIVE waiting(pid) AS (
				SELECT $1::int UNION SELECT a.pid FROM pg_stat_activity a JOIN waiting w ON w.pid=ANY(pg_blocking_pids(a.pid))
			) SELECT count(*)-1 FROM waiting`, int32(gate.Conn().PgConn().PID())).Scan(&blocked)
			return err == nil && blocked >= n, fmt.Sprintf("%d blocked publications, %v", blocked, err)
		})
	}
	first := write(install, "weighted")
	waitFor(1)
	second := write(specific, "price")
	waitFor(2)
	if err := gate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, done := range []<-chan error{first, second} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	var snapshot routing.Snapshot
	if err := s.Pool.QueryRow(t.Context(), `SELECT snapshot FROM olp.runtime_releases ORDER BY sequence DESC LIMIT 1`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.InstallationPolicy == nil || snapshot.KeyPolicies[apiKey] == nil || !slices.Equal(snapshot.InstallationPolicy.AllowedStrategies, []string{"weighted"}) || !slices.Equal(snapshot.KeyPolicies[apiKey].AllowedStrategies, []string{"price"}) {
		t.Fatalf("last release lost a policy: installation=%v key=%v", snapshot.InstallationPolicy, snapshot.KeyPolicies[apiKey])
	}
}
