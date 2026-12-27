package destination

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestTestLimiter(t *testing.T) {
	t.Run("allows up to limit, isolates sinks, and resets after window", func(t *testing.T) {
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		limiter := NewTestLimiter(2, time.Minute, 100)
		limiter.now = func() time.Time { return now }

		if !limiter.Allow("sink-a") {
			t.Fatal("expected first request to be allowed")
		}
		if !limiter.Allow("sink-a") {
			t.Fatal("expected second request to be allowed")
		}
		if limiter.Allow("sink-a") {
			t.Fatal("expected third request within window to be rate limited")
		}
		if !limiter.Allow("sink-b") {
			t.Fatal("expected different sink to have independent budget")
		}

		// Exact window boundary (ts == cutoff) is expired because pruning keeps ts.After(cutoff).
		now = now.Add(time.Minute)
		if !limiter.Allow("sink-a") {
			t.Fatal("expected request at window expiry boundary to be allowed")
		}
	})

	t.Run("bypasses when limiter is nil or limit is non-positive", func(t *testing.T) {
		var nilLimiter *TestLimiter
		if !nilLimiter.Allow("sink-a") {
			t.Fatal("expected nil limiter to allow request")
		}

		for _, limit := range []int{0, -1} {
			limiter := NewTestLimiter(limit, time.Minute, 10)
			for i := range 3 {
				if !limiter.Allow("sink-a") {
					t.Fatalf("limit=%d attempt=%d: expected non-positive limit to allow request", limit, i+1)
				}
			}
		}
	})

	t.Run("prunes stale entries once map exceeds maxEntries", func(t *testing.T) {
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		limiter := NewTestLimiter(2, time.Minute, 2)
		limiter.now = func() time.Time { return now }

		// Record two entries at t=0.
		if !limiter.Allow("stale-1") || !limiter.Allow("stale-2") {
			t.Fatal("expected initial requests to be allowed")
		}

		// Advance 30s and record a third entry so len(entries) == 3 > maxEntries (2).
		now = now.Add(30 * time.Second)
		if !limiter.Allow("active-1") {
			t.Fatal("expected active-1 request to be allowed")
		}
		if got := len(limiter.entries); got != 3 {
			t.Fatalf("len(entries) = %d, want 3 before stale entries expire", got)
		}

		// Advance another 31s (t=61s): stale-1 and stale-2 are expired, active-1 is still within window.
		// Next Allow sees len(entries) == 3 > maxEntries (2), triggering full prune.
		now = now.Add(31 * time.Second)
		if !limiter.Allow("fresh-1") {
			t.Fatal("expected fresh-1 request to be allowed")
		}

		if _, exists := limiter.entries["stale-1"]; exists {
			t.Error("expected stale-1 to be pruned")
		}
		if _, exists := limiter.entries["stale-2"]; exists {
			t.Error("expected stale-2 to be pruned")
		}
		if _, exists := limiter.entries["active-1"]; !exists {
			t.Error("expected active-1 to be retained")
		}
		if _, exists := limiter.entries["fresh-1"]; !exists {
			t.Error("expected fresh-1 to be present")
		}
		if got := len(limiter.entries); got != 2 {
			t.Fatalf("len(entries) = %d, want 2 after pruning", got)
		}
	})
}

func TestTestRateLimitError(t *testing.T) {
	err := TestRateLimitError()
	p, ok := errors.AsType[*problem.Problem](err)
	if !ok {
		t.Fatalf("expected *problem.Problem, got %T", err)
	}
	if p.Status != http.StatusTooManyRequests {
		t.Errorf("Status = %d, want %d", p.Status, http.StatusTooManyRequests)
	}
	if p.Code != "sink_test_rate_limit" {
		t.Errorf("Code = %q, want %q", p.Code, "sink_test_rate_limit")
	}
	if p.Detail != "Wait a minute before sending another test to this sink." {
		t.Errorf("Detail = %q, want %q", p.Detail, "Wait a minute before sending another test to this sink.")
	}
}
