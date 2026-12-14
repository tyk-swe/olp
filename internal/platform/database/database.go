// Package database owns PostgreSQL connection lifecycle.
package database

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

type Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func Configuration(rawURL string, maxConnections int, timeout time.Duration) (*pgxpool.Config, error) {
	c, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		return nil, errors.New("invalid OLP_DATABASE_URL")
	}
	c.MaxConns = int32(maxConnections)
	c.ConnConfig.ConnectTimeout = timeout
	c.ConnConfig.RuntimeParams["application_name"] = "olp"
	if !strings.EqualFold(os.Getenv("OLP_DATABASE_DISABLE_SESSION_PARAMS"), "true") {
		for name, value := range map[string]string{"statement_timeout": "10000", "lock_timeout": "10000", "idle_in_transaction_session_timeout": "15000"} {
			if _, ok := c.ConnConfig.RuntimeParams[name]; !ok {
				c.ConnConfig.RuntimeParams[name] = value
			}
		}
	}
	// Calendar-unit interval arithmetic on timestamptz (retention cutoffs, the
	// replay horizon) follows the session time zone; pin it so every session
	// computes the same UTC instants regardless of the server default.
	c.ConnConfig.RuntimeParams["TimeZone"] = "UTC"
	return c, nil
}

func Open(ctx context.Context, c *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, errors.New("cannot create PostgreSQL pool")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, egress.ConnectionError("PostgreSQL", err, c.ConnConfig.Password)
	}
	return pool, nil
}
