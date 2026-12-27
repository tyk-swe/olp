package destination

import (
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

const (
	TestRateLimit  = 5
	TestRateWindow = time.Minute
)

type TestResult struct {
	Status     string  `json:"status"`
	DurationMs int64   `json:"duration_ms"`
	ErrorCode  *string `json:"error_code,omitempty"`
}

func TestRateLimitError() error {
	return problem.Fail(http.StatusTooManyRequests, "sink_test_rate_limit", "Wait a minute before sending another test to this sink.")
}

type TestLimiter struct {
	mu         sync.Mutex
	limit      int
	window     time.Duration
	maxEntries int
	now        func() time.Time
	entries    map[string][]time.Time
}

func NewTestLimiter(limit int, window time.Duration, maxEntries int) *TestLimiter {
	return &TestLimiter{
		limit:      limit,
		window:     window,
		maxEntries: maxEntries,
		now:        time.Now,
		entries:    make(map[string][]time.Time),
	}
}

func (l *TestLimiter) Allow(sinkID string) bool {
	if l == nil || l.limit <= 0 {
		return true
	}
	now := l.now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.maxEntries > 0 && len(l.entries) > l.maxEntries {
		for id, stamps := range l.entries {
			kept := pruneStamps(stamps, cutoff)
			if len(kept) == 0 {
				delete(l.entries, id)
			} else {
				l.entries[id] = kept
			}
		}
	}

	stamps := pruneStamps(l.entries[sinkID], cutoff)
	if len(stamps) >= l.limit {
		l.entries[sinkID] = stamps
		return false
	}
	l.entries[sinkID] = append(stamps, now)
	return true
}

func pruneStamps(stamps []time.Time, cutoff time.Time) []time.Time {
	kept := stamps[:0]
	for _, ts := range stamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}
