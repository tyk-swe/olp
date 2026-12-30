package grants

import (
	"testing"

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
