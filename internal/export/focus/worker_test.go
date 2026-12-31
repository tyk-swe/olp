package focus

import (
	"errors"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/export/destination"
)

func TestRetryAfterSeconds(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "nil error returns zero", err: nil, want: 0},
		{name: "plain error returns zero", err: errors.New("boom"), want: 0},
		{name: "zero retry-after returns zero", err: &destination.SendError{Code: "status", RetryAfter: 0}, want: 0},
		{name: "negative retry-after returns zero", err: &destination.SendError{Code: "status", RetryAfter: -10 * time.Second}, want: 0},
		{name: "positive retry-after returns whole seconds", err: &destination.SendError{Code: "status", RetryAfter: 180 * time.Second}, want: 180},
		{name: "fractional retry-after rounds up to whole seconds", err: &destination.SendError{Code: "status", RetryAfter: 90*time.Second + 250*time.Millisecond}, want: 91},
		{name: "retry-after above 3600s is capped", err: &destination.SendError{Code: "status", RetryAfter: 3 * time.Hour}, want: 3600},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryAfterSeconds(tc.err); got != tc.want {
				t.Errorf("retryAfterSeconds(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}
