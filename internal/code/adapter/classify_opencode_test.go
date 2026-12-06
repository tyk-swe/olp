package adapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func TestClassifyOpenCodeGoRatesQuotasAndForbidden(t *testing.T) {
	vendor, ok := adapter.Lookup(code.AdapterOpenCodeGo)
	if !ok {
		t.Fatal("opencode vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/chat/completions")
	if !ok {
		t.Fatal("opencode chat endpoint missing")
	}
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name     string
		status   int
		body     string
		class    code.CooldownClass
		scope    adapter.CooldownScope
		envelope string
	}{
		{"rate limit", 429, `{"error":{"type":"rate_limit_error","message":"too many requests"}}`, code.CooldownRate, adapter.ScopeCredential, "opencode_rate_limit"},
		{"quota exceeded", 429, `{"error":{"code":"plan_limit_exceeded","message":"go plan limit"}}`, code.CooldownQuota, adapter.ScopeCredential, "opencode_quota_exceeded"},
		{"overloaded", 429, `{"error":{"type":"overloaded_error","message":"overloaded"}}`, code.CooldownCapacity, adapter.ScopeModel, "opencode_overloaded"},
		{"forbidden session", 403, `{"error":{"code":"invalid_session","message":"bad session"}}`, code.CooldownEntitlement, adapter.ScopeCredential, "opencode_forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, matched := vendor.Classify(endpoint, tc.status, []byte(tc.body), http.Header{}, now)
			if !matched || got.Class != tc.class || got.Scope != tc.scope || got.Envelope != tc.envelope || got.NotExecuted {
				t.Fatalf("Classify = %+v, %v", got, matched)
			}
		})
	}
}

func TestOpenCodeGoInferenceRouteMetadataAndRegistryValidation(t *testing.T) {
	if err := adapter.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	vendor, ok := adapter.Lookup(code.AdapterOpenCodeGo)
	if !ok {
		t.Fatalf("opencode vendor missing")
	}
	messages, ok := vendor.Endpoint("v1/messages")
	if !ok || messages.AlternateBaseURL != "https://opencode.ai/inference/go/anthropic" || messages.AlternateUpstreamPath != "v1/messages" {
		t.Fatalf("opencode messages endpoint = %+v, %v", messages, ok)
	}
	chat, ok := vendor.Endpoint("v1/chat/completions")
	if !ok || chat.AlternateBaseURL != "https://opencode.ai/inference/go/openai/v1" || chat.AlternateUpstreamPath != "chat/completions" {
		t.Fatalf("opencode chat endpoint = %+v, %v", chat, ok)
	}
}
