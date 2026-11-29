//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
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

func TestMigration0003DemotesNativePluginProvidersAndAllowsSnapshotRead(t *testing.T) {
	t.Parallel()
	pool, _ := harness.EmptyDatabase(t)
	ctx := t.Context()

	if _, err := pool.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS olp;
		CREATE TABLE olp.migrations (version text PRIMARY KEY, checksum bytea NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join("..", "..", "internal", "platform", "database", "migrations")
	for _, name := range []string{"0001_schema.sql", "0002_drop_plpgsql_pricing.sql"} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
		sum := sha256.Sum256(body)
		if _, err := pool.Exec(ctx, "INSERT INTO olp.migrations(version,checksum) VALUES($1,$2)", name, sum[:]); err != nil {
			t.Fatal(err)
		}
	}

	userID, providerID, revID, etag := ids.New(), ids.New(), ids.New(), ids.New()
	digest := strings.Repeat("a", 64)
	if _, err := pool.Exec(ctx, "INSERT INTO olp.users(id,email,display_name,role,active,etag) VALUES($1,'owner@example.test','Owner','owner',true,$2)", userID, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO olp.plugins(digest,abi_version,manifest,module,executable,size_bytes,etag,installed_by,approved_by,approved_at)
		VALUES($1,1,'{"name":"native","version":"1.0.0","origins":["https://api.example.test"],"profiles":[]}'::jsonb,NULL,'legacy-native',128,$2,$3,$3,now())`, digest, etag, userID); err != nil {
		t.Fatal(err)
	}
	cfg := `{"kind":"plugin","auth_mode":"static_credential","profile_id":"native-chat","profile_revision":"` + digest + `"}`
	if _, err := pool.Exec(ctx, `INSERT INTO olp.providers(id,name,kind,state,configuration,etag,slots_etag,draft_dirty,active_revision,active_revision_id,created_by)
		VALUES($1,'legacy-provider','plugin','active',$2,$3,$3,false,1,$4,$5)`, providerID, cfg, etag, revID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO olp.provider_revisions(id,provider_id,revision,name,configuration,models,slots,source_etag,activated_by)
		VALUES($1,$2,1,'legacy-provider',$3,'[]'::jsonb,'[]'::jsonb,$4,$5)`, revID, providerID, cfg, etag, userID); err != nil {
		t.Fatal(err)
	}

	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate 0003: %v", err)
	}

	var state string
	var activeRev *int
	var activeRevID *string
	if err := pool.QueryRow(ctx, "SELECT state, active_revision, active_revision_id::text FROM olp.providers WHERE id=$1", providerID).Scan(&state, &activeRev, &activeRevID); err != nil {
		t.Fatal(err)
	}
	if state != "draft" || activeRev != nil || activeRevID != nil {
		t.Fatalf("provider state = (%q, %v, %v), want (draft, nil, nil)", state, activeRev, activeRevID)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := release.ReadSnapshot(ctx, tx); err != nil {
		t.Fatalf("release.ReadSnapshot failed after migrating native plugin provider: %v", err)
	}
}
