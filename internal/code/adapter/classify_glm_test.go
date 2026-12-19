package adapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func glmVendor(t *testing.T) (adapter.Vendor, adapter.Endpoint) {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterZAICoding)
	if !ok {
		t.Fatal("glm vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/chat/completions")
	if !ok {
		t.Fatal("glm chat endpoint missing")
	}
	return vendor, endpoint
}

func glmBody(code, message string) []byte {
	return []byte(`{"error":{"code":"` + code + `","message":"` + message + `"}}`)
}

func TestClassifyGLMExpirySuppressesFallback(t *testing.T) {
	// Source: https://docs.z.ai/api-reference/api-code (fetched 2026-11-05), codes 1309, 1314.
	vendor, endpoint := glmVendor(t)
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ code, message string }{
		{"1309", "Your GLM Coding Plan package has expired and is temporarily unavailable. You can resume using it after renewing the subscription on the official website. https://z.ai/subscribe"},
		{"1314", "Your enterprise package has expired. Please contact your enterprise administrator."},
	} {
		got, ok := vendor.Classify(endpoint, 429, glmBody(tc.code, tc.message), http.Header{"Retry-After": {"300"}}, now)
		if !ok || !got.SuppressFallback || got.Class != "" || got.Scope != "" || !got.RetryAt.IsZero() || got.Envelope != "glm_"+tc.code || got.NotExecuted {
			t.Fatalf("Classify(%s) = %+v, %v, want suppress-fallback only", tc.code, got, ok)
		}
	}
}
