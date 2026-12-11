package release

import (
	"context"
	"time"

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
	session, err := database.RuntimeListener(ctx, m.pool)
	if err != nil {
		return err
	}
	defer session.Close(context.Background())
	conn := session.Conn
	if _, err := conn.Exec(ctx, "LISTEN "+runtimeChangeChannel); err != nil {
		return err
	}
	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		switch notification.Payload {
		case "authority":
			signal(m.authorityChanged)
		case "release":
			signal(m.releaseChanged)
		}
	}
}
