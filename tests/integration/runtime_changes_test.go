//go:build integration

package integration_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestRuntimeChangeNotificationRefreshesAuthorityBeforePolling(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	installation, err := database.Installation(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	manager := release.NewManager(release.ManagerConfig{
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
	bump := func() (int64, error) {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		_, sequence, err := database.AdvanceInstallationAuthority(t.Context(), tx, uuid.NewString())
		if err != nil {
			return 0, err
		}
		return sequence, tx.Commit(t.Context())
	}
	deadline := time.Now().Add(2 * time.Second)
	last := int64(0)
	for time.Now().Before(deadline) {
		sequence, err := bump()
		if err != nil {
			t.Fatal(err)
		}
		last = sequence
		wait := time.Now().Add(150 * time.Millisecond)
		for time.Now().Before(wait) {
			if manager.Authority().Sequence >= sequence {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Fatalf("runtime notifications did not refresh authority sequence %d within 2s; current sequence %d", last, manager.Authority().Sequence)
}
