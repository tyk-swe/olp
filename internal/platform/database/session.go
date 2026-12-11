package database

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

type sessionPurpose uint8

const (
	Maintenance sessionPurpose = iota
	Reconciliation
	GrantRefresh
	PersonalGrant
	NotificationDiscard
)

var detachedPurposes = [...]string{"maintenance", "reconciliation", "grant_refresh", "personal_grant", "notification_discard"}

var sessions = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "olp_db_sessions",
	Help: "Open database sessions outside pool capacity.",
}, []string{"kind", "purpose"})

func SessionMetrics() prometheus.Collector { return sessions }

type Session struct {
	Conn  *pgx.Conn
	count prometheus.Gauge
	close sync.Once
}

func RuntimeListener(ctx context.Context, pool *pgxpool.Pool) (*Session, error) {
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		return nil, err
	}
	return trackSession(conn, "dedicated", "runtime_listener"), nil
}

func Detach(conn *pgxpool.Conn, purpose sessionPurpose) *Session {
	return trackSession(conn.Hijack(), "detached", detachedPurposes[purpose])
}

func trackSession(conn *pgx.Conn, kind, purpose string) *Session {
	count := sessions.WithLabelValues(kind, purpose)
	count.Inc()
	return &Session{Conn: conn, count: count}
}

func (s *Session) Close(ctx context.Context) {
	s.close.Do(func() {
		_ = s.Conn.Close(ctx)
		s.count.Dec()
	})
}
