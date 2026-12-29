package limits

import (
	"strconv"
	"strings"
	"time"
)

const (
	MinBudgetDuration = time.Minute
	MaxBudgetDuration = 3650 * 24 * time.Hour
)

// LifetimeWindowEnd is the far-future sentinel end timestamp for non-resetting
// lifetime cost caps (2100-01-01T00:00:00Z), well within Valkey Lua's 53-bit
// millisecond integer range.
var LifetimeWindowEnd = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// ParseBudgetDuration parses compact budget reset intervals such as "1h",
// "10d", "30d", "2w", or "30m".
func ParseBudgetDuration(raw string) (time.Duration, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 {
		return 0, false
	}
	unit := s[len(s)-1]
	numStr := s[:len(s)-1]
	// Match olp.parse_budget_duration_secs so admission and the ledger use
	// the same calendar. ParseInt alone also accepts a leading plus sign.
	if numStr[0] < '1' || numStr[0] > '9' {
		return 0, false
	}
	n, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	var mult time.Duration
	switch unit {
	case 'm':
		mult = time.Minute
	case 'h':
		mult = time.Hour
	case 'd':
		mult = 24 * time.Hour
	case 'w':
		mult = 7 * 24 * time.Hour
	default:
		return 0, false
	}
	if n > int64(MaxBudgetDuration/mult) {
		return 0, false
	}
	d := time.Duration(n) * mult
	if d < MinBudgetDuration || d > MaxBudgetDuration {
		return 0, false
	}
	return d, true
}

func ValidBudgetDuration(raw string) bool {
	_, ok := ParseBudgetDuration(raw)
	return ok
}
