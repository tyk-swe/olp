package stream

import (
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/export/destination"
)

func TestRetryDelaySeconds(t *testing.T) {
	cases := []struct {
		name     string
		attempts int
		err      error
		want     int
	}{
		{name: "nil error uses exponential backoff", attempts: 1, err: nil, want: 60},
		{name: "plain error uses exponential backoff", attempts: 2, err: errors.New("boom"), want: 120},
		{name: "retry-after smaller than backoff uses backoff", attempts: 2, err: &destination.SendError{Code: "status", RetryAfter: 30 * time.Second}, want: 120},
		{name: "retry-after larger than backoff overrides backoff", attempts: 1, err: &destination.SendError{Code: "status", RetryAfter: 180 * time.Second}, want: 180},
		{name: "fractional retry-after rounds up to whole seconds", attempts: 1, err: &destination.SendError{Code: "status", RetryAfter: 90*time.Second + 250*time.Millisecond}, want: 91},
		{name: "retry-after above 3600s is capped", attempts: 1, err: &destination.SendError{Code: "status", RetryAfter: 3 * time.Hour}, want: 3600},
		{name: "negative retry-after is ignored", attempts: 1, err: &destination.SendError{Code: "status", RetryAfter: -10 * time.Second}, want: 60},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryDelaySeconds(tc.attempts, tc.err); got != tc.want {
				t.Errorf("retryDelaySeconds(%d, %v) = %d, want %d", tc.attempts, tc.err, got, tc.want)
			}
		})
	}
}
