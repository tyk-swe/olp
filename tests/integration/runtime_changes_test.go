//go:build integration

package integration_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestPublishingDoesNotWaitForAnAuthorityEdit(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	actor, _ := keyOwner(t, pool)
	edit, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = edit.Rollback(context.Background()) }()
	generation, err := release.AdvanceAuthority(t.Context(), edit)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	published, err := release.Publish(ctx, tx, actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := edit.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	manager := release.NewManager(release.ManagerConfig{Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation), Log: slog.New(slog.DiscardHandler), Hostname: uuid.NewString()})
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if current := manager.Authority(); current.ID != generation.ID || current.Sequence != generation.Sequence || manager.Release().ID != published.ID || manager.Release().Sequence != published.Sequence {
		t.Fatalf("runtime missed a committed generation: authority=%+v release=%d", current, manager.Release().Sequence)
	}
}

func TestRejectedReleaseRemainsPendingAndRetries(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, _ := keyOwner(t, pool)
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	var reject atomic.Bool
	m := release.NewManager(release.ManagerConfig{
		Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation), Log: slog.New(slog.DiscardHandler), Hostname: uuid.NewString(),
		SyncSharedQuotas: func(context.Context, *routing.View, *routing.View, ...string) error {
			if reject.Load() {
				return errors.New("quota state unavailable")
			}
			return nil
		},
	})
	publish := func() release.Published {
		t.Helper()
		change, err := database.WithTxValue(t.Context(), pool, func(tx pgx.Tx) (release.Published, error) { return release.Publish(t.Context(), tx, owner) })
		if err != nil {
			t.Fatal(err)
		}
		return change
	}
	first := publish()
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	reject.Store(true)
	next := publish()
	if err := m.Refresh(t.Context()); err == nil || m.Release().ID != first.ID || m.DesiredGeneration() != next.Sequence {
		t.Fatalf("release after failed install: current=%s desired=%d err=%v", m.Release().ID, m.DesiredGeneration(), err)
	}
	if err := m.Refresh(t.Context()); err == nil {
		t.Fatal("repeated rejection returned success")
	}
	var failed bool
	if err := pool.QueryRow(t.Context(), "SELECT failed FROM olp.runtime_install_status WHERE desired_generation=$1 AND installed_generation=$2", next.Sequence, first.Sequence).Scan(&failed); err != nil || !failed {
		t.Fatalf("failed install was not reported: %v, %v", failed, err)
	}
	reject.Store(false)
	if err := m.Refresh(t.Context()); err != nil || m.Release().ID != next.ID {
		t.Fatalf("retry failed: current=%s desired=%s err=%v", m.Release().ID, next.ID, err)
	}
	if err := pool.QueryRow(t.Context(), "SELECT failed FROM olp.runtime_install_status WHERE desired_generation=$1 AND installed_generation=$1", next.Sequence).Scan(&failed); err != nil || failed {
		t.Fatalf("retry did not clear failure: %v, %v", failed, err)
	}
}

func TestAuthorityAcrossKeyEdits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, _ := harness.Database(t)
	owner, project := keyOwner(t, pool)
	installation, err := database.Installation(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	auth := secrets.NewAuthKey(make([]byte, 32), installation)
	m := release.NewManager(release.ManagerConfig{Pool: pool, Installation: installation, Auth: auth, Log: slog.New(slog.DiscardHandler)})
	refresh := func() {
		t.Helper()
		if err := m.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	add := func() (string, string) {
		t.Helper()
		id := uuid.NewString()
		token := "olp_" + id + "_test"
		mustExec(t, pool, `INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,policy,etag,project_id)
 VALUES($1::uuid,$1::text,$2,$1::text,$3,'{}',$1::uuid,$4)`, id, auth.Digest(secrets.APIKeyDigest, token), owner, project)
		return id, token
	}
	change := func(id string) {
		t.Helper()
		if err := database.WithTx(ctx, pool, func(tx pgx.Tx) error { _, err := release.AdvanceKeyAuthority(ctx, tx, id); return err }); err != nil {
			t.Fatal(err)
		}
	}
	first, token := add()
	_, other := add()
	refresh()
	before, err := m.Authenticate(other)
	if err != nil {
		t.Fatal(err)
	}
	rotated := "olp_rotated_test"
	mustExec(t, pool, "UPDATE olp.api_keys SET lookup_id='rotated',digest=$1 WHERE id=$2", auth.Digest(secrets.APIKeyDigest, rotated), first)
	change(first)
	third, thirdToken := add()
	change(third)
	refresh()
	if _, err = m.Authenticate(token); !errors.Is(err, release.ErrInvalidKey) {
		t.Fatalf("old lookup: %v", err)
	}
	for _, value := range []string{rotated, other, thirdToken} {
		a, err := m.Authenticate(value)
		if err != nil || a.SnapshotID != m.Authority().ID || a.SnapshotID == before.SnapshotID {
			t.Fatalf("stale generation after rotation: %v", err)
		}
	}
	mustExec(t, pool, "UPDATE olp.api_keys SET revoked_at=now() WHERE id=$1", first)
	if err := database.WithTx(ctx, pool, func(tx pgx.Tx) error { _, err := release.AdvanceAuthority(ctx, tx); return err }); err != nil {
		t.Fatal(err)
	}
	change(third)
	refresh()
	if a, err := m.Authenticate(rotated); err != nil || a.RevokedAt == nil {
		t.Fatalf("missed intervening broad refresh: %v", err)
	}
}
