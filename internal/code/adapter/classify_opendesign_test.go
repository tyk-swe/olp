package adapter_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func TestClassifyOpenDesignGo(t *testing.T) {
	t.Parallel()
	vendor, ok := adapter.Lookup(code.AdapterOpenDesignGo)
	if !ok {
		t.Fatal("opendesign vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/messages")
	if !ok {
		t.Fatal("opendesign messages endpoint missing")
	}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	resetText := reset.Format(time.RFC3339)
	cases := []struct {
		name     string
		status   int
		body     string
		headers  http.Header
		class    code.CooldownClass
		scope    adapter.CooldownScope
		envelope string
		retryAt  time.Time
	}{
		{
			name:     "rate limit",
			status:   http.StatusTooManyRequests,
			body:     `{"code":"rate_limit_exceeded","message":"[code=rate_limit_exceeded] Request rate temporarily limited; retry later","type":"rate_limit_exceeded"}`,
			headers:  http.Header{"Retry-After": {"120"}},
			class:    code.CooldownRate,
			scope:    adapter.ScopeCredential,
			envelope: "opendesign_rate_limit_exceeded",
			retryAt:  now.Add(120 * time.Second),
		},
		{
			name:     "model window limit",
			status:   http.StatusTooManyRequests,
			body:     `{"code":"model_limit_exceeded","message":"You have reached the 5-hour usage limit for deepseek-v4.1-flash. Try again after ` + resetText + `. This request was not charged to Wallet Credits.","type":"rate_limit_exceeded"}`,
			class:    code.CooldownQuota,
			scope:    adapter.ScopeModel,
			envelope: "opendesign_model_limit_exceeded",
			retryAt:  reset,
		},
		{
			name:     "quota exhausted",
			status:   http.StatusPaymentRequired,
			body:     `{"error":{"code":"QUOTA_EXHAUSTED","message":"quota exhausted"}}`,
			class:    code.CooldownQuota,
			scope:    adapter.ScopeCredential,
			envelope: "opendesign_quota_exhausted",
			retryAt:  now.Add(time.Minute),
		},
		{
			name:     "insufficient balance",
			status:   http.StatusPaymentRequired,
			body:     `{"error":{"code":"insufficient_balance","type":"insufficient_balance","message":"Insufficient balance"}}`,
			class:    code.CooldownQuota,
			scope:    adapter.ScopeCredential,
			envelope: "opendesign_quota_exhausted",
			retryAt:  now.Add(time.Minute),
		},
		{
			name:     "membership concurrency",
			status:   http.StatusTooManyRequests,
			body:     `{"code":"tier_limit_exceeded","message":"[code=tier_limit_exceeded] membership concurrency limit exceeded: 3/2 resets ` + resetText + `","type":"tier_limit_exceeded"}`,
			class:    code.CooldownConcurrency,
			scope:    adapter.ScopeCredential,
			envelope: "opendesign_membership_concurrency_limit",
			retryAt:  reset,
		},
		{
			name:     "membership rpm",
			status:   http.StatusBadRequest,
			body:     `{"code":"tier_limit_exceeded","message":"membership rpm limit exceeded: 101/100 resets ` + resetText + `","type":"tier_limit_exceeded"}`,
			class:    code.CooldownRate,
			scope:    adapter.ScopeCredential,
			envelope: "opendesign_membership_rpm_limit",
			retryAt:  reset,
		},
		{
			name:     "model entitlement",
			status:   http.StatusForbidden,
			body:     `{"error":{"code":"tier_request_kind_not_entitled","message":"Your current plan is not entitled to use this model."}}`,
			class:    code.CooldownEntitlement,
			scope:    adapter.ScopeModel,
			envelope: "opendesign_tier_request_kind_not_entitled",
			retryAt:  now.Add(time.Minute),
		},
		{
			name:     "upstream capacity",
			status:   http.StatusServiceUnavailable,
			body:     `{"error":{"type":"server_error","code":"upstream_rate_limited","message":"[code=upstream_rate_limited] upstream rate limited"}}`,
			headers:  http.Header{"Retry-After": {"90"}},
			class:    code.CooldownCapacity,
			scope:    adapter.ScopeModel,
			envelope: "opendesign_upstream_rate_limited",
			retryAt:  now.Add(90 * time.Second),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, matched := vendor.Classify(endpoint, tc.status, []byte(tc.body), tc.headers, now)
			if !matched || got.Class != tc.class || got.Scope != tc.scope || got.Envelope != tc.envelope ||
				!got.RetryAt.Equal(tc.retryAt) || got.NotExecuted || got.RetryInPlace {
				t.Fatalf("Classify = %+v, %v; want class=%s scope=%s envelope=%s retryAt=%s", got, matched, tc.class, tc.scope, tc.envelope, tc.retryAt)
			}
		})
	}
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusBadRequest, `{"error":{"code":"invalid_request_error","message":"bad request"}}`},
		{http.StatusUnauthorized, `{"error":{"code":"authentication_error","message":"invalid key"}}`},
		{http.StatusForbidden, `{"error":{"code":"forbidden","message":"not allowed"}}`},
		{http.StatusTooManyRequests, `{"code":"tier_limit_exceeded","message":"tier upgrade required","type":"tier_limit_exceeded"}`},
		{http.StatusInternalServerError, `{"error":{"code":"internal_error","message":"failed to evaluate membership entitlement"}}`},
		{http.StatusServiceUnavailable, `{"error":{"code":"workspace_billing_scope_unavailable","message":"billing scope unavailable"}}`},
	} {
		if got, matched := vendor.Classify(endpoint, tc.status, []byte(tc.body), http.Header{}, now); matched {
			t.Errorf("Classify(%d, %s) = %+v, want unclassified", tc.status, tc.body, got)
		}
	}
	if rejection, ok := vendor.InitialRejection(endpoint, http.StatusTooManyRequests, []byte(cases[1].body), http.Header{}, now); ok {
		t.Fatalf("InitialRejection = %+v, want unproven", rejection)
	}
}

func TestOpenDesignGoInferenceRouteMetadata(t *testing.T) {
	t.Parallel()
	if err := adapter.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	vendor, ok := adapter.Lookup(code.AdapterOpenDesignGo)
	if !ok {
		t.Fatal("opendesign vendor missing")
	}
	if !slices.Equal(vendor.Clients(), []string{adapter.ClientOpenCode, adapter.ClientClaudeCode, adapter.ClientCodex}) {
		t.Fatalf("Clients() = %v", vendor.Clients())
	}
	openCode, ok := vendor.Client(adapter.ClientOpenCode)
	if !ok || openCode.Provider != "opendesign-go" || openCode.URLSuffix != "/v1" {
		t.Fatalf("OpenCode client = %+v, %v", openCode, ok)
	}
	for _, tc := range []struct {
		path     string
		upstream string
		protocol code.Protocol
		identity adapter.IdentityPolicy
	}{
		{"v1/chat/completions", "v1/chat/completions", code.ProtocolChat, adapter.IdentityClient},
		{"v1/messages", "v1/messages", code.ProtocolMessages, adapter.IdentityClient},
		{"v1/responses", "v1/responses", code.ProtocolResponses, adapter.IdentityClient},
		{"responses", "v1/responses", code.ProtocolResponses, adapter.IdentityCodex},
	} {
		endpoint, ok := vendor.Endpoint(tc.path)
		if !ok || endpoint.UpstreamPath != tc.upstream || endpoint.Protocol != tc.protocol || endpoint.Identity != tc.identity ||
			endpoint.CredentialHeader != "Authorization" || !endpoint.Supports(adapter.HTTP) {
			t.Fatalf("endpoint %s = %+v, %v", tc.path, endpoint, ok)
		}
	}
	for _, tc := range []struct {
		client   string
		protocol code.Protocol
	}{
		{adapter.ClientOpenCode, code.ProtocolChat},
		{adapter.ClientClaudeCode, code.ProtocolMessages},
		{adapter.ClientCodex, code.ProtocolResponses},
	} {
		if protocol, ok := vendor.Protocol(tc.client, "deepseek-v4.1-flash"); !ok || protocol != tc.protocol {
			t.Fatalf("Protocol(%s) = %q, %v", tc.client, protocol, ok)
		}
	}
}
