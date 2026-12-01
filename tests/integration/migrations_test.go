//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/codesessions/codeaccounts"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/plugin/abi"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestMigrationsApplyConcurrentlyAndRefuseChangedHistory(t *testing.T) {
	t.Parallel()
	pool, _ := harness.EmptyDatabase(t)
	var group sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		group.Go(func() { failures <- database.Migrate(t.Context(), pool) })
	}
	group.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	first, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	second, err := database.Installation(t.Context(), pool)
	if err != nil || first != second {
		t.Fatalf("installation identity changed from %s to %s: %v", first, second, err)
	}
	if _, err = pool.Exec(t.Context(), "UPDATE olp.migrations SET checksum='changed'"); err != nil {
		t.Fatal(err)
	}
	if database.Migrate(t.Context(), pool) == nil {
		t.Fatal("migrate accepted a changed checksum")
	}
	if _, err := database.Installation(t.Context(), pool); err == nil {
		t.Fatal("installation accepted a changed checksum")
	}
	if _, err = pool.Exec(t.Context(), "DELETE FROM olp.migrations; INSERT INTO olp.migrations(version,checksum) VALUES('0168_retire_allowance_ordering.sql','old')"); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(t.Context(), pool); err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("migrate upgraded a pre-baseline history: %v", err)
	}
	if _, err := database.Installation(t.Context(), pool); err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("installation accepted a pre-baseline history: %v", err)
	}
}

func TestMigrationsIgnoreSessionStatementAndLockTimeouts(t *testing.T) {
	t.Parallel()
	const statementTimeout = time.Second
	const lockTimeout = 100 * time.Millisecond
	holder, address := harness.EmptyDatabase(t)
	config, err := database.Configuration(address, 2, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["statement_timeout"] = statementTimeout.String()
	config.ConnConfig.RuntimeParams["lock_timeout"] = lockTimeout.String()
	pool, err := database.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx, err := holder.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), "SELECT pg_advisory_xact_lock(726419823071)"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- database.Migrate(ctx, pool) }()
	holderPID := int32(tx.Conn().PgConn().PID())
	harness.Eventually(t, "migration waiting for the advisory lock", 5*time.Second, func() (bool, string) {
		select {
		case err := <-result:
			t.Fatalf("migration returned before its lock wait was observed: %v", err)
		default:
		}
		var blocked bool
		if err := holder.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, holderPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, "PostgreSQL has not reported the migration blocked by the lock holder"
	})
	select {
	case err := <-result:
		t.Fatalf("migration returned while the advisory lock was held: %v", err)
	case <-time.After(statementTimeout + lockTimeout):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestPluginUpgradeRetiresIncompatibleRoutesAndKeepsPublicationWorking(t *testing.T) {
	t.Parallel()
	pool := prePluginUpgradeDatabase(t)
	ctx := t.Context()

	userID, projectID := keyOwner(t, pool)
	mustExec(t, pool, "INSERT INTO olp.installation(id,authority_id) VALUES($1,$2)", ids.New(), ids.New())
	const manifest = `{"name":"chat","version":"1.0.0","origins":["https://api.example.test"],"profiles":[{"id":"plugin-chat","label":"Plugin chat","dialect":"openai-chat","hosting":{"address":"https://api.example.test/v1","headers":{"Authorization":"Bearer {credential}"}}}]}`
	builds := []struct {
		route, digest, credential string
		version                   int
		executable                *string
		module                    []byte
	}{
		{"native-chat", strings.Repeat("a", 64), ids.New(), 1, new("legacy-native"), nil},
		{"abi-v1-chat", strings.Repeat("b", 64), ids.New(), 1, nil, []byte("legacy-wasm")},
		{"current-chat", strings.Repeat("c", 64), ids.New(), abi.Version, nil, []byte("current-wasm")},
	}
	legacyRefreshToken := ids.New()
	for _, build := range builds {
		mustExec(t, pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,executable,size_bytes,etag,installed_by,approved_by,approved_at)
			VALUES($1,$2,$3,$4,$5,128,$6,$7,$7,now())`, build.digest, build.version, manifest, build.module, build.executable, ids.New(), userID)
		providerID, providerRevisionID, routeID, routeRevisionID := ids.New(), ids.New(), ids.New(), ids.New()
		cfg := `{"kind":"plugin","auth_mode":"static_credential","profile_id":"plugin-chat","profile_revision":"` + build.digest + `"}`
		mustExec(t, pool, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,draft_dirty,active_revision,active_revision_id,created_by,project_id)
			VALUES($1,$2,'plugin','active',$3,$4,$4,false,1,$5,$6,$7)`, providerID, build.route, cfg, ids.New(), providerRevisionID, userID, projectID)
		mustExec(t, pool, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
			VALUES($1,$2,1,$3,$4,'[]','[]',$5,$6)`, providerRevisionID, providerID, build.route, cfg, ids.New(), userID)
		mustExec(t, pool, `INSERT INTO olp.routes(id,slug,created_by,latest_revision,latest_revision_id,etag,project_id)
			VALUES($1,$2,$3,1,$4,$5,$6)`, routeID, build.route, userID, routeRevisionID, ids.New(), projectID)
		targets := encoded(t, []routing.PublishedTarget{{
			ID: ids.New(), ProviderModelID: ids.New(), ProviderID: providerID, ProviderModel: "chat", Weight: 1, TimeoutMS: 1000,
		}})
		mustExec(t, pool, `INSERT INTO olp.route_revisions(id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity)
			VALUES($1,$2,1,$3,'["generation"]',1000,1,$4,$5,$6,'{}','{"mode":"transformed"}')`, routeRevisionID, routeID, build.route, targets, ids.New(), userID)
		mustExec(t, pool, `INSERT INTO olp.provider_credentials(id,provider_id,version,plugin_digest,principal,grant_facts,profile_id)
			VALUES($1,$2,1,$3,'pasted-key','{}','plugin-chat')`, build.credential, providerID, build.digest)
		mustExec(t, pool, "INSERT INTO olp.provider_grants(credential_id) VALUES($1)", build.credential)
		if build.route == "abi-v1-chat" {
			refreshable := ids.New()
			mustExec(t, pool, `INSERT INTO olp.secrets(id,purpose,key_version,ciphertext) VALUES($1,'provider_grant_refresh',1,'\x00')`, legacyRefreshToken)
			mustExec(t, pool, `INSERT INTO olp.provider_credentials(id,provider_id,version,plugin_digest,principal,grant_facts,profile_id)
				VALUES($1,$2,2,$3,'refreshable','{}','plugin-chat')`, refreshable, providerID, build.digest)
			mustExec(t, pool, "INSERT INTO olp.provider_grants(credential_id,refresh_token_id) VALUES($1,$2)", refreshable, legacyRefreshToken)
		}
	}

	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := release.Publish(ctx, tx, userID)
		return err
	}); err != nil {
		t.Fatalf("publish before plugin upgrade: %v", err)
	}
	var before int64
	if err := pool.QueryRow(ctx, "SELECT max(sequence) FROM olp.runtime_releases").Scan(&before); err != nil {
		t.Fatal(err)
	}

	if err := database.MigrateWithReleasePublisher(ctx, pool, release.RepublishAfterMigration); err != nil {
		t.Fatalf("upgrade plugins: %v", err)
	}
	var after int64
	var slugs []string
	if err := pool.QueryRow(ctx, "SELECT sequence, ARRAY(SELECT json_object_keys(snapshot->'routes')) FROM olp.runtime_releases ORDER BY sequence DESC LIMIT 1").Scan(&after, &slugs); err != nil {
		t.Fatal(err)
	}
	if after <= before || len(slugs) != 1 || slugs[0] != "current-chat" {
		t.Fatalf("release after upgrade = %d %v, want a new release with only current-chat", after, slugs)
	}
	for _, build := range builds {
		_, eligible, err := codeaccounts.ReadGranted(ctx, pool, build.route, projectID, build.credential)
		if want := build.version == abi.Version; err != nil || eligible != want {
			t.Fatalf("code account grant for %s after upgrade eligible = %t, error = %v, want eligibility %t", build.route, eligible, err, want)
		}
	}
	if secretStored(t, pool, legacyRefreshToken) {
		t.Fatal("upgrade kept the incompatible grant's refresh token")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := release.Publish(ctx, tx, userID); err != nil {
		t.Fatalf("publish after plugin upgrade: %v", err)
	}
	snapshot, err := release.ReadSnapshot(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := snapshot.Routes["current-chat"]; !ok || len(snapshot.Routes) != 1 {
		t.Fatalf("routes after upgrade = %v, want only current-chat", snapshot.Routes)
	}
	profiles, err := plugins.Profiles(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 || profiles[0].Revision != builds[2].digest {
		t.Fatalf("profiles after upgrade = %v, want only the current plugin profile", profiles)
	}
	_, err = plugins.Profile(ctx, tx, builds[1].digest, "plugin-chat")
	if refusal, ok := errors.AsType[*problem.Problem](err); !ok || refusal.Code != plugins.CodeABIUnsupported {
		t.Fatalf("outdated plugin profile returned %v, want %s", err, plugins.CodeABIUnsupported)
	}
}

func TestPluginUpgradeRefusesGuardrailPoliciesThatNeedIncompatibleBuilds(t *testing.T) {
	t.Parallel()
	pool := prePluginUpgradeDatabase(t)
	ctx := t.Context()
	owner, guardrailID, revisionID, policyID, policyRevisionID := ids.New(), ids.New(), ids.New(), ids.New(), ids.New()
	digest := strings.Repeat("a", 64)
	mustExec(t, pool, "INSERT INTO olp.users(id,email,display_name,role,etag) VALUES($1,'owner@example.test','Owner','owner',$1)", owner)
	mustExec(t, pool, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,1,'{"name":"legacy-guard","version":"1.0.0","origins":[],"capabilities":{"guardrail":true}}','\x00',1,$2,$2,$2,now())`, digest, owner)
	mustExec(t, pool, `WITH head AS (
		INSERT INTO olp.guardrails(id,name,type,latest_revision_id,active_revision_id,etag,created_by)
		VALUES($1,'legacy-guard','plugin',$2,$2,$1,$3) RETURNING id
	) INSERT INTO olp.guardrail_revisions(id,guardrail_id,revision,configuration,created_by) SELECT $2,id,1,$4,$3 FROM head`,
		guardrailID, revisionID, owner, encoded(t, map[string]string{"plugin_id": "legacy-guard", "plugin_version": digest}))
	mustExec(t, pool, `INSERT INTO olp.guardrail_revision_activations(revision_id,activated_by) VALUES($1,$2)`, revisionID, owner)
	mustExec(t, pool, `WITH head AS (
		INSERT INTO olp.guardrail_policies(id,name,latest_revision_id,active_revision_id,etag,created_by)
		VALUES($1,'policy',$2,$2,$1,$3) RETURNING id
	) INSERT INTO olp.guardrail_policy_revisions(id,policy_id,revision,entries,created_by) SELECT $2,id,1,$4,$3 FROM head`,
		policyID, policyRevisionID, owner, encoded(t, []map[string]string{{"revision_id": revisionID}}))

	err := database.MigrateWithReleasePublisher(ctx, pool, release.RepublishAfterMigration)
	if err == nil || !strings.Contains(err.Error(), "Replace incompatible plugin guardrails") || !strings.Contains(err.Error(), "legacy-guard") {
		t.Fatalf("upgrade with active incompatible guardrail policy returned %v", err)
	}
	var approved bool
	if err := pool.QueryRow(ctx, "SELECT approved_at IS NOT NULL FROM olp.plugins WHERE digest=$1", digest).Scan(&approved); err != nil || !approved {
		t.Fatalf("refused upgrade changed the plugin approval, query error = %v", err)
	}
	mustExec(t, pool, "UPDATE olp.guardrail_policies SET retired_at=now() WHERE id=$1", policyID)
	if err := database.MigrateWithReleasePublisher(ctx, pool, release.RepublishAfterMigration); err != nil {
		t.Fatalf("upgrade after retiring the incompatible policy: %v", err)
	}
}

func prePluginUpgradeDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := harness.EmptyDatabase(t)
	mustExec(t, pool, `CREATE SCHEMA IF NOT EXISTS olp;
		CREATE TABLE olp.migrations (version text PRIMARY KEY, checksum bytea NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`)
	dir := filepath.Join("..", "..", "internal", "platform", "database", "migrations")
	for _, name := range []string{"0001_schema.sql", "0002_drop_plpgsql_pricing.sql"} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, pool, string(body))
		sum := sha256.Sum256(body)
		mustExec(t, pool, "INSERT INTO olp.migrations(version,checksum) VALUES($1,$2)", name, sum[:])
	}
	return pool
}
