package codeadapter_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
)

func claudeVendor(t *testing.T) (codeadapter.Vendor, codeadapter.Endpoint) {
	t.Helper()
	vendor, ok := codeadapter.Lookup(codemode.AdapterClaude)
	if !ok {
		t.Fatal("claude vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/messages")
	if !ok {
		t.Fatal("claude messages endpoint missing")
	}
	return vendor, endpoint
}

func TestClassifyClaudeUnifiedWindowsSeparateQuotaOverageAndRPM(t *testing.T) {
	vendor, endpoint := claudeVendor(t)
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	reset5h := now.Add(4 * time.Hour)
	reset7d := now.Add(48 * time.Hour)
	rateBody := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`)

	t.Run("5h rejected is credential quota with unified reset", func(t *testing.T) {
		headers := http.Header{
			"Anthropic-Ratelimit-Unified-Status":         {"rejected"},
			"Anthropic-Ratelimit-Unified-5h-Status":      {"rejected"},
			"Anthropic-Ratelimit-Unified-5h-Utilization": {"1.0"},
			"Anthropic-Ratelimit-Unified-Reset":          {strconv.FormatInt(reset5h.Unix(), 10)},
		}
		got, ok := vendor.Classify(endpoint, 429, rateBody, headers, now)
		if !ok || got.Class != codeadapter.CooldownQuota || got.Scope != codeadapter.ScopeCredential || got.Envelope != "claude_unified_5h" || !got.RetryAt.Equal(reset5h) {
			t.Fatalf("Classify(5h) = %+v, %v", got, ok)
		}
	})

	t.Run("7d rejected takes precedence over 5h", func(t *testing.T) {
		headers := http.Header{
			"Anthropic-Ratelimit-Unified-Status":    {"rejected"},
			"Anthropic-Ratelimit-Unified-5h-Status": {"rejected"},
			"Anthropic-Ratelimit-Unified-7d-Status": {"rejected"},
			"Anthropic-Ratelimit-Unified-7d-Reset":  {strconv.FormatInt(reset7d.Unix(), 10)},
			"Anthropic-Ratelimit-Unified-Reset":     {strconv.FormatInt(reset5h.Unix(), 10)},
		}
		got, ok := vendor.Classify(endpoint, 429, rateBody, headers, now)
		if !ok || got.Class != codeadapter.CooldownQuota || got.Scope != codeadapter.ScopeCredential || got.Envelope != "claude_unified_7d" || !got.RetryAt.Equal(reset7d) {
			t.Fatalf("Classify(7d) = %+v, %v", got, ok)
		}
	})

	t.Run("7d_oi and overage stay model-scoped", func(t *testing.T) {
		for _, tc := range []struct {
			header   string
			envelope string
		}{
			{"anthropic-ratelimit-unified-7d_oi-status", "claude_unified_7d_oi"},
			{"Anthropic-Ratelimit-Unified-Overage-Status", "claude_unified_overage"},
		} {
			headers := http.Header{
				"Anthropic-Ratelimit-Unified-Status":    {"allowed"},
				"Anthropic-Ratelimit-Unified-5h-Status": {"allowed"},
				"Anthropic-Ratelimit-Unified-7d-Status": {"allowed"},
				"Anthropic-Ratelimit-Unified-Reset":     {strconv.FormatInt(reset5h.Unix(), 10)},
			}
			headers[tc.header] = []string{"rejected"}
			got, ok := vendor.Classify(endpoint, 429, rateBody, headers, now)
			if !ok || got.Class != codeadapter.CooldownQuota || got.Scope != codeadapter.ScopeModel || got.Envelope != tc.envelope || !got.RetryAt.Equal(reset5h) {
				t.Fatalf("Classify(%s) = %+v, %v", tc.header, got, ok)
			}
		}
	})

	t.Run("short RPM 429 ignores multi-hour unified reset", func(t *testing.T) {
		headers := http.Header{
			"Anthropic-Ratelimit-Unified-Status":         {"allowed"},
			"Anthropic-Ratelimit-Unified-5h-Status":      {"allowed"},
			"Anthropic-Ratelimit-Unified-7d-Status":      {"allowed"},
			"Anthropic-Ratelimit-Unified-5h-Utilization": {"0.35"},
			"Anthropic-Ratelimit-Unified-Reset":          {strconv.FormatInt(reset5h.Unix(), 10)},
			"Retry-After":                                {"15"},
		}
		got, ok := vendor.Classify(endpoint, 429, rateBody, headers, now)
		if !ok || got.Class != codeadapter.CooldownRate || got.Scope != codeadapter.ScopeCredential || got.Envelope != "claude_rate_limit" || !got.RetryAt.Equal(now.Add(15*time.Second)) {
			t.Fatalf("Classify(RPM) = %+v, %v", got, ok)
		}
	})

	t.Run("overloaded 529 and billing 429", func(t *testing.T) {
		got, ok := vendor.Classify(endpoint, 529, []byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`), http.Header{}, now)
		if !ok || got.Class != codeadapter.CooldownCapacity || got.Scope != codeadapter.ScopeModel || got.Envelope != "claude_overloaded" {
			t.Fatalf("Classify(529) = %+v, %v", got, ok)
		}
		billing, ok := vendor.Classify(endpoint, 429, []byte(`{"type":"error","error":{"type":"billing_error","message":"Credit exhausted"}}`), http.Header{}, now)
		if !ok || billing.Class != codeadapter.CooldownQuota || billing.Scope != codeadapter.ScopeCredential || billing.Envelope != "claude_billing_error" {
			t.Fatalf("Classify(billing) = %+v, %v", billing, ok)
		}
	})
}

func TestParseClaudeRateLimitExtractsUtilizationAndResets(t *testing.T) {
	reset := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)
	headers := http.Header{
		"Anthropic-Ratelimit-Unified-Status":         {"allowed_warning"},
		"Anthropic-Ratelimit-Unified-5h-Utilization": {"0.82"},
		"Anthropic-Ratelimit-Unified-7d-Utilization": {"0.41"},
		"Anthropic-Ratelimit-Unified-Reset":          {strconv.FormatInt(reset.Unix(), 10)},
	}
	parsed, ok := codeadapter.ParseClaudeRateLimit(headers)
	if !ok || parsed.Status != "allowed_warning" || parsed.FiveHourUtil == nil || *parsed.FiveHourUtil != 0.82 || parsed.SevenDayUtil == nil || *parsed.SevenDayUtil != 0.41 || parsed.ResetAt == nil || !parsed.ResetAt.Equal(reset) {
		t.Fatalf("ParseClaudeRateLimit = %+v, %v", parsed, ok)
	}
	if _, ok := codeadapter.ParseClaudeRateLimit(http.Header{}); ok {
		t.Fatal("empty headers should not report unified rate limit")
	}
}
