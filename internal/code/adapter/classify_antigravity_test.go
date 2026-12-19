package adapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func antigravityVendor(t *testing.T) (adapter.Vendor, adapter.Endpoint) {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterAntigravity)
	if !ok {
		t.Fatal("antigravity vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/chat/completions")
	if !ok {
		t.Fatal("antigravity endpoint missing")
	}
	return vendor, endpoint
}

func TestClassifyAntigravityQuotaAndCapacity(t *testing.T) {
	vendor, endpoint := antigravityVendor(t)
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	reset := now.Add(3 * time.Hour)

	quotaStamp := []byte(`{"error":{"code":429,"message":"Resource has been exhausted","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"QUOTA_EXHAUSTED","metadata":{"quotaResetTimeStamp":"` + reset.Format(time.RFC3339) + `"}}]}}`)
	got, ok := vendor.Classify(endpoint, 429, quotaStamp, http.Header{}, now)
	if !ok || got.Class != code.CooldownQuota || got.Scope != adapter.ScopeCredential || got.Envelope != "antigravity_resource_exhausted" || !got.RetryAt.Equal(reset) || got.DeactivateCredential {
		t.Fatalf("Classify(quota stamp) = %+v, %v", got, ok)
	}

	retryDelay := []byte(`{"error":{"code":429,"message":"Rate limited","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"45s"},{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`)
	got, ok = vendor.Classify(endpoint, 429, retryDelay, http.Header{}, now)
	if !ok || got.Class != code.CooldownRate || got.Scope != adapter.ScopeCredential || got.Envelope != "antigravity_rate_limit" || !got.RetryAt.Equal(now.Add(45*time.Second)) {
		t.Fatalf("Classify(rate delay) = %+v, %v", got, ok)
	}

	capacity := []byte(`{"error":{"code":429,"message":"No capacity","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"quotaResetDelay":"30s"}}]}}`)
	got, ok = vendor.Classify(endpoint, 429, capacity, http.Header{}, now)
	if !ok || got.Class != code.CooldownCapacity || got.Scope != adapter.ScopeModel || got.Envelope != "antigravity_model_capacity" || !got.RetryAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("Classify(capacity) = %+v, %v", got, ok)
	}
}
