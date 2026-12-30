// Package periods owns the retention periods stored in installation settings.
// It is separate from the purge worker so that readers of a period do not
// depend on everything the worker purges.
package periods

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const (
	RequestKey = "retention.requests_days"
	UsageKey   = "retention.usage_days"
	AuditKey   = "retention.audit_days"

	DefaultRequestDays = 30
	DefaultUsageDays   = 90
	DefaultAuditDays   = 365
)

// ParseDays parses a stored retention period and reports whether it is valid.
func ParseDays(value string) (int, bool) {
	days, err := strconv.Atoi(value)
	if err != nil || days < 1 || days > 3650 {
		return 0, false
	}
	return days, true
}

// RequestDays returns how many days raw request history is retained.
func RequestDays(ctx context.Context, q database.Queryer) (int, error) {
	return read(ctx, q, RequestKey, DefaultRequestDays)
}

// UsageDays returns how many days usage facts are retained.
func UsageDays(ctx context.Context, q database.Queryer) (int, error) {
	return read(ctx, q, UsageKey, DefaultUsageDays)
}

func read(ctx context.Context, q database.Queryer, key string, fallback int) (int, error) {
	var value string
	err := q.QueryRow(ctx, `SELECT value FROM olp.settings WHERE key = $1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", key, err)
	}
	days, ok := ParseDays(value)
	if !ok {
		return 0, fmt.Errorf("retention setting %s is invalid: %q", key, value)
	}
	return days, nil
}
