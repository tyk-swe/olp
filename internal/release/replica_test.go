package release

import (
	"context"
	"errors"
	"log/slog"
	"testing"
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
