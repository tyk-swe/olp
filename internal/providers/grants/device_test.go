package grants

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestRetryableRefreshError(t *testing.T) {
	t.Parallel()

	slow := &abi.Error{Code: abi.CodeSlowDown, Message: "challenge"}
	if permanent(slow) || !retryableRefreshError(slow) {
		t.Fatalf("slow_down must be non-permanent and retryable: permanent=%v retryable=%v", permanent(slow), retryableRefreshError(slow))
	}
	unknown := &abi.Error{Code: "codex_authorization_failed", Message: "unknown"}
	if permanent(unknown) || retryableRefreshError(unknown) {
		t.Fatalf("ambiguous failure must remain fenced: permanent=%v retryable=%v", permanent(unknown), retryableRefreshError(unknown))
	}
}

func TestDevicePollInterval(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		interval time.Duration
		slowed   bool
		want     time.Duration
	}{
		{name: "zero defaults to five seconds", interval: 0, slowed: false, want: defaultInterval},
		{name: "negative defaults to five seconds", interval: -3 * time.Second, slowed: true, want: defaultInterval},
		{name: "normal interval preserved", interval: 10 * time.Second, slowed: false, want: 10 * time.Second},
		{name: "normal interval capped at max", interval: maxInterval + time.Minute, slowed: false, want: maxInterval},
		{name: "slow_down adds five seconds", interval: 10 * time.Second, slowed: true, want: 15 * time.Second},
		{name: "slow_down capped at max", interval: maxInterval, slowed: true, want: maxInterval},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DevicePollInterval(tc.interval, tc.slowed); got != tc.want {
				t.Fatalf("DevicePollInterval(%v, %t) = %v, want %v", tc.interval, tc.slowed, got, tc.want)
			}
		})
	}
}
