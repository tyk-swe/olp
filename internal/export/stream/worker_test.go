package stream

import (
	"testing"
	"time"
)

func TestStreamWorkerDefaults(t *testing.T) {
	t.Parallel()

	var zero Worker
	if got := zero.concurrency(); got != defaultConcurrency {
		t.Errorf("default concurrency = %d, want %d", got, defaultConcurrency)
	}
	custom := Worker{Concurrency: 6}
	if got := custom.concurrency(); got != 6 {
		t.Errorf("custom concurrency = %d, want 6", got)
	}
}

func TestBackoffSeconds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		attempts int
		want     int
	}{
		{0, 60},
		{1, 60},
		{2, 120},
		{3, 240},
		{6, 1920},
		{7, 3600},
		{20, 3600},
	}
	for _, tc := range cases {
		if got := backoffSeconds(tc.attempts); got != tc.want {
			t.Errorf("backoffSeconds(%d) = %d, want %d", tc.attempts, got, tc.want)
		}
	}
}

func TestStreamWorkerShouldMaintain(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var w Worker
	if !w.shouldMaintain(base) {
		t.Fatal("expected zero lastMaintain to run maintenance")
	}
	w.lastMaintain = base
	if w.shouldMaintain(base.Add(interval - time.Millisecond)) {
		t.Fatal("expected maintenance to be throttled within interval")
	}
	if !w.shouldMaintain(base.Add(interval)) {
		t.Fatal("expected maintenance to run once interval has elapsed")
	}
}
