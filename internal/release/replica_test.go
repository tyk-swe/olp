package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/platform/secrets/store"
)

func TestCanceledStartupDoesNotStartPolling(t *testing.T) {
	t.Parallel()
	startup, cancel := context.WithCancel(t.Context())
	cancel()
	m := NewManager(ManagerConfig{Log: slog.New(slog.DiscardHandler)})
	if err := m.Start(startup, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled initial refresh returned %v", err)
	}
	if err := m.StopContext(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type slowStore struct{}

func (slowStore) Resolve(ctx context.Context, _ store.Reference) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(250 * time.Millisecond):
		return []byte("fixture"), nil
	}
}
func TestColdReleasePreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(ManagerConfig{ExternalSecrets: slowStore{}})
		refs := map[string]store.Reference{}
		for i := range 125 {
			id := fmt.Sprint(i)
			refs[id] = store.Reference{Store: "fixture", SecretID: id}
		}
		ctx, cancel := context.WithTimeout(t.Context(), installTimeout)
		defer cancel()
		if err := m.prepareDependencies(ctx, &releaseCandidate{release: &Release{references: refs}}, nil); err != nil {
			t.Fatal(err)
		}
	})
}
