package codeadapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
)

func antigravityVendor(t *testing.T) (codeadapter.Vendor, codeadapter.Endpoint) {
	t.Helper()
	vendor, ok := codeadapter.Lookup(codemode.AdapterAntigravity)
	if !ok {
		t.Fatal("antigravity vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/chat/completions")
	if !ok {
		t.Fatal("antigravity endpoint missing")
	}
	return vendor, endpoint
}

func TestClassifyAntigravityTOSViolationDeactivatesCredential(t *testing.T) {
	vendor, endpoint := antigravityVendor(t)
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	for name, body := range map[string]string{
		"detail reason": `{"error":{"code":403,"message":"Access denied","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION","domain":"cloudcode-pa.googleapis.com"}]}}`,
		"message text":  `{"error":{"code":403,"message":"Account disabled due to TOS_VIOLATION","status":"PERMISSION_DENIED"}}`,
	} {
		got, ok := vendor.Classify(endpoint, 403, []byte(body), http.Header{}, now)
		if !ok || !got.DeactivateCredential || !got.SuppressFallback || got.Envelope != "antigravity_tos_violation" || got.Scope != codeadapter.ScopeCredential {
			t.Fatalf("Classify(%s) = %+v, %v", name, got, ok)
		}
	}

	plainDenied := []byte(`{"error":{"code":403,"message":"Caller does not have permission","status":"PERMISSION_DENIED"}}`)
	if got, ok := vendor.Classify(endpoint, 403, plainDenied, http.Header{}, now); ok {
		t.Fatalf("plain 403 = %+v, want unclassified", got)
	}
}

func TestClassifyAntigravityQuotaAndCapacity(t *testing.T) {
	vendor, endpoint := antigravityVendor(t)
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	reset := now.Add(3 * time.Hour)

	quotaStamp := []byte(`{"error":{"code":429,"message":"Resource has been exhausted","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"QUOTA_EXHAUSTED","metadata":{"quotaResetTimeStamp":"` + reset.Format(time.RFC3339) + `"}}]}}`)
	got, ok := vendor.Classify(endpoint, 429, quotaStamp, http.Header{}, now)
	if !ok || got.Class != codeadapter.CooldownQuota || got.Scope != codeadapter.ScopeCredential || got.Envelope != "antigravity_resource_exhausted" || !got.RetryAt.Equal(reset) || got.DeactivateCredential {
		t.Fatalf("Classify(quota stamp) = %+v, %v", got, ok)
	}

	retryDelay := []byte(`{"error":{"code":429,"message":"Rate limited","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"45s"},{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`)
	got, ok = vendor.Classify(endpoint, 429, retryDelay, http.Header{}, now)
	if !ok || got.Class != codeadapter.CooldownRate || got.Scope != codeadapter.ScopeCredential || got.Envelope != "antigravity_rate_limit" || !got.RetryAt.Equal(now.Add(45*time.Second)) {
		t.Fatalf("Classify(rate delay) = %+v, %v", got, ok)
	}

	capacity := []byte(`{"error":{"code":429,"message":"No capacity","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"quotaResetDelay":"30s"}}]}}`)
	got, ok = vendor.Classify(endpoint, 429, capacity, http.Header{}, now)
	if !ok || got.Class != codeadapter.CooldownCapacity || got.Scope != codeadapter.ScopeModel || got.Envelope != "antigravity_model_capacity" || !got.RetryAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("Classify(capacity) = %+v, %v", got, ok)
	}
}
