//go:build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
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

func TestRuntimeChangeNotificationRefreshesAuthorityBeforePolling(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	installing := make(chan struct{}, 1)
	resume := make(chan struct{})
	manager := release.NewManager(release.ManagerConfig{
		SyncSharedQuotas: func(ctx context.Context, _, _ *routing.View, _ ...string) error {
			installing <- struct{}{}
			select {
			case <-resume:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Pool: pool, Installation: installation, Auth: secrets.NewAuthKey(make([]byte, 32), installation),
		Log: slog.New(slog.DiscardHandler), Hostname: uuid.NewString(),
	})
	startup, stopStartup := context.WithCancel(t.Context())
	err = manager.Start(startup, nil)
	stopStartup()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.StopContext(ctx); err != nil {
			t.Errorf("stop runtime manager: %v", err)
		}
	})
	bump := func() int64 {
		t.Helper()
		generation, err := database.WithTxValue(t.Context(), pool, func(tx pgx.Tx) (release.AuthorityGeneration, error) {
			return release.AdvanceAuthority(t.Context(), tx)
		})
		if err != nil {
			t.Fatal(err)
		}
		return generation.Sequence
	}
	initial := manager.Authority().Sequence
	harness.Eventually(t, "listener receives an authority change", 2*time.Second, func() (bool, string) {
		if current := manager.Authority().Sequence; current > initial {
			return true, ""
		}
		return false, fmt.Sprintf("waiting for authority generation %d", bump())
	})
	owner, _ := keyOwner(t, pool)
	published, err := database.WithTxValue(t.Context(), pool, func(tx pgx.Tx) (release.Published, error) { return release.Publish(t.Context(), tx, owner) })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-installing:
	case <-time.After(2 * time.Second):
		t.Fatal("release notification did not start installation")
	}
	sequence := bump()
	harness.Eventually(t, "authority refresh while release installation is blocked", 2*time.Second, func() (bool, string) {
		current := manager.Authority().Sequence
		return current >= sequence, fmt.Sprintf("installed authority %d, waiting for %d", current, sequence)
	})
	if manager.Release().Sequence >= published.Sequence {
		t.Fatal("incomplete release became visible")
	}
	close(resume)
	harness.Eventually(t, "release installation after synchronization", 2*time.Second, func() (bool, string) {
		current := manager.Release().Sequence
		return current == published.Sequence, fmt.Sprintf("installed release %d, waiting for %d", current, published.Sequence)
	})
}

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
	var failed bool
	if err := pool.QueryRow(t.Context(), "SELECT failed FROM olp.runtime_install_status WHERE desired_generation=$1 AND installed_generation=$2", next.Sequence, first.Sequence).Scan(&failed); err != nil || !failed {
		t.Fatalf("failed install was not reported: %v, %v", failed, err)
	}
	reject.Store(false)
	if err := m.Refresh(t.Context()); err != nil || m.Release().ID != next.ID {
		t.Fatalf("retry failed: current=%s desired=%s err=%v", m.Release().ID, next.ID, err)
	}
}
