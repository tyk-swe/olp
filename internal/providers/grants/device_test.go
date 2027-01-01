package grants

import (
	"fmt"
	"testing"

	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/plugin/abi"
)

func TestRetryableRefreshError(t *testing.T) {
	t.Parallel()

	slow := &abi.Error{Code: abi.CodeSlowDown, Message: "challenge"}
	if permanent(slow) || !retryableRefreshError(slow) {
		t.Fatalf("slow_down must be non-permanent and retryable: permanent=%v retryable=%v", permanent(slow), retryableRefreshError(slow))
	}
	notSent := fmt.Errorf("connect failed: %w", plugins.ErrNotSent)
	if permanent(notSent) || !retryableRefreshError(notSent) {
		t.Fatalf("ErrNotSent must be non-permanent and retryable: permanent=%v retryable=%v", permanent(notSent), retryableRefreshError(notSent))
	}
	httpFailed := &abi.Error{Code: abi.CodeHTTPFailed, Message: "disconnect after connect"}
	if permanent(httpFailed) || retryableRefreshError(httpFailed) {
		t.Fatalf("http_failed must remain fenced: permanent=%v retryable=%v", permanent(httpFailed), retryableRefreshError(httpFailed))
	}
	unknown := &abi.Error{Code: "codex_authorization_failed", Message: "unknown"}
	if permanent(unknown) || retryableRefreshError(unknown) {
		t.Fatalf("ambiguous failure must remain fenced: permanent=%v retryable=%v", permanent(unknown), retryableRefreshError(unknown))
	}
	revoked := &abi.Error{Code: abi.CodeInvalidGrant, Message: "revoked"}
	if !permanent(revoked) {
		t.Fatalf("invalid_grant must be permanent")
	}
}
