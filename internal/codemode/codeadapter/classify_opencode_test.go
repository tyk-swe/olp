package codeadapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
)

func TestClassifyOpenCodeGoRatesQuotasAndForbidden(t *testing.T) {
	vendor, ok := codeadapter.Lookup(codemode.AdapterOpenCodeGo)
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
		class    codeadapter.CooldownClass
		scope    codeadapter.CooldownScope
		envelope string
	}{
		{"rate limit", 429, `{"error":{"type":"rate_limit_error","message":"too many requests"}}`, codeadapter.CooldownRate, codeadapter.ScopeCredential, "opencode_rate_limit"},
		{"quota exceeded", 429, `{"error":{"code":"plan_limit_exceeded","message":"go plan limit"}}`, codeadapter.CooldownQuota, codeadapter.ScopeCredential, "opencode_quota_exceeded"},
		{"overloaded", 429, `{"error":{"type":"overloaded_error","message":"overloaded"}}`, codeadapter.CooldownCapacity, codeadapter.ScopeModel, "opencode_overloaded"},
		{"forbidden session", 403, `{"error":{"code":"invalid_session","message":"bad session"}}`, codeadapter.CooldownEntitlement, codeadapter.ScopeCredential, "opencode_forbidden"},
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
	if err := codeadapter.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	routes := codeadapter.OpenCodeInferenceGoRoutes()
	if routes["openai"] != codeadapter.OpenCodeInferenceGoOpenAI || routes["anthropic"] != codeadapter.OpenCodeInferenceGoAnthropic || routes["google"] != codeadapter.OpenCodeInferenceGoGoogle {
		t.Fatalf("OpenCodeInferenceGoRoutes = %+v", routes)
	}
	vendor, ok := codeadapter.Lookup(codemode.AdapterOpenCodeGo)
	if !ok || vendor.DefaultCloakProfile() != codeadapter.CloakProfileOpenCodeCLI {
		t.Fatalf("opencode vendor = %+v, %v", vendor, ok)
	}
	messages, ok := vendor.Endpoint("v1/messages")
	if !ok || messages.AlternateBaseURL != codeadapter.OpenCodeInferenceGoAnthropic || messages.AlternateUpstreamPath != "v1/messages" {
		t.Fatalf("opencode messages endpoint = %+v, %v", messages, ok)
	}
	chat, ok := vendor.Endpoint("v1/chat/completions")
	if !ok || chat.AlternateBaseURL != codeadapter.OpenCodeInferenceGoOpenAI || chat.AlternateUpstreamPath != "chat/completions" {
		t.Fatalf("opencode chat endpoint = %+v, %v", chat, ok)
	}
	for _, tc := range []struct {
		adapter codemode.Adapter
		profile string
	}{
		{codemode.AdapterCodex, codeadapter.CloakProfileCodexCLI},
		{codemode.AdapterClaude, codeadapter.CloakProfileClaudeCodeCLI},
		{codemode.AdapterAntigravity, codeadapter.CloakProfileAntigravity},
		{codemode.AdapterKimiCode, codeadapter.CloakProfileKimiCode},
		{codemode.AdapterZAICoding, codeadapter.CloakProfileNone},
	} {
		v, found := codeadapter.Lookup(tc.adapter)
		if !found || v.DefaultCloakProfile() != tc.profile {
			t.Fatalf("%s DefaultCloakProfile() = %q, want %q", tc.adapter, v.DefaultCloakProfile(), tc.profile)
		}
	}
}
