package release

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/platform/database"
)

func (m *Manager) listenForRuntimeChanges(ctx context.Context) {
	for {
		err := m.listenRuntimeChanges(ctx)
		if ctx.Err() != nil {
			return
		}
		m.log.Warn("runtime change listener failed", "error", err.Error())
		timer := time.NewTimer(PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) listenRuntimeChanges(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, m.pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "LISTEN "+database.RuntimeChangeChannel); err != nil {
		return err
	}
	m.listenerActive.Store(true)
	defer func() {
		m.listenerActive.Store(false)
		m.fidelity.invalidate()
	}()
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		m.fidelity.invalidate()
		select {
		case m.runtimeChanged <- struct{}{}:
		default:
		}
	}
}
