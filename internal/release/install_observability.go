package release

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

func (m *Manager) recordInstallStatus(ctx context.Context) error {
	desired, installed, failed, authoritySequence := m.installStatus()
	_, err := m.pool.Exec(ctx, recordInstallStatusSQL, m.instanceID, desired, installed, failed, authoritySequence)
	return err
}

func (m *Manager) installStatus() (int64, int64, bool, int64) {
	m.mu.RLock()
	failed := m.failed
	m.mu.RUnlock()
	desired, installed := m.desired.Load(), m.Release().Sequence
	return desired, installed, desired > installed && failed == desired, m.currentAuthority().sequence
}

func ExpireInstallStatus(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, expireInstallStatusSQL)
	return err
}
