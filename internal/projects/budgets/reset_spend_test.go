package budgets

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/limits"
)

type stubSpendRefresher struct {
	called    bool
	snapshots []limits.Snapshot
	err       error
}

func (s *stubSpendRefresher) InstallResetSnapshots(_ context.Context, snapshots []limits.Snapshot) error {
	s.called = true
	s.snapshots = snapshots
	return s.err
}

func TestInstallResetSnapshots(t *testing.T) {
	t.Parallel()

	t.Run("no-op without refresher or snapshots", func(t *testing.T) {
		t.Parallel()
		api := NewAPI(nil, "inst")
		if err := api.installResetSnapshots(t.Context(), []limits.Snapshot{{OwnerID: "owner-1", ForceReset: true}}); err != nil {
			t.Fatalf("unexpected error with nil refresher: %v", err)
		}
		refresher := &stubSpendRefresher{}
		api.WithSpendRefresher(refresher)
		if err := api.installResetSnapshots(t.Context(), nil); err != nil {
			t.Fatalf("unexpected error with empty snapshots: %v", err)
		}
		if refresher.called {
			t.Fatal("expected refresher not to be called when snapshots are empty")
		}
	})

	t.Run("forwards snapshots on success", func(t *testing.T) {
		t.Parallel()
		refresher := &stubSpendRefresher{}
		api := NewAPI(nil, "inst").WithSpendRefresher(refresher)
		snaps := []limits.Snapshot{{OwnerID: "owner-1", ForceReset: true}}
		if err := api.installResetSnapshots(t.Context(), snaps); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !refresher.called || len(refresher.snapshots) != 1 || !refresher.snapshots[0].ForceReset {
			t.Fatalf("unexpected refresher state: called=%v snapshots=%+v", refresher.called, refresher.snapshots)
		}
	})

	t.Run("returns 503 problem when refresher fails", func(t *testing.T) {
		t.Parallel()
		refresher := &stubSpendRefresher{err: errors.New("valkey offline")}
		api := NewAPI(nil, "inst").WithSpendRefresher(refresher)
		err := api.installResetSnapshots(t.Context(), []limits.Snapshot{{OwnerID: "owner-1", ForceReset: true}})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Status != http.StatusServiceUnavailable || p.Code != "spend_reset_refresh_failed" {
			t.Fatalf("got err=%v, want 503 spend_reset_refresh_failed", err)
		}
	})
}
