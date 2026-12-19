package adapter_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/platform/upstream"
)

func codexVendor(t *testing.T) (adapter.Vendor, adapter.Endpoint) {
	t.Helper()
	vendor, ok := adapter.Lookup(code.AdapterCodex)
	if !ok {
		t.Fatal("codex vendor missing")
	}
	endpoint, ok := vendor.Endpoint("responses")
	if !ok {
		t.Fatal("codex responses endpoint missing")
	}
	return vendor, endpoint
}

func TestClassifyCodexUsageLimitIsCredentialQuotaWithVendorReset(t *testing.T) {
	vendor, endpoint := codexVendor(t)
	now := time.Unix(1_800_000_000, 0).UTC()
	reset := now.Add(2 * time.Hour)
	body := []byte(`{"error":{"type":"usage_limit_reached","resets_at":` + itoa(reset.Unix()) + `,"resets_in_seconds":60}}`)
	got, ok := vendor.Classify(endpoint, 429, body, http.Header{"Retry-After": {"30"}}, now)
	if !ok || got.Class != code.CooldownQuota || got.Scope != adapter.ScopeCredential || !got.RetryAt.Equal(reset) || got.Envelope != "codex_usage_limit_reached" || !got.NotExecuted {
		t.Fatalf("Classify = %+v, %v", got, ok)
	}
}

func TestClassifyCodexUsageLimitFallsBackToResetsInSecondsThenRetryAfterThenMinute(t *testing.T) {
	vendor, endpoint := codexVendor(t)
	now := time.Unix(1_800_000_000, 0).UTC()
	cases := []struct {
		name    string
		body    string
		headers http.Header
		want    time.Time
	}{
		{"resets_in_seconds beats shorter retry-after", `{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`, http.Header{"Retry-After": {"30"}}, now.Add(600 * time.Second)},
		{"single retry-after beats minute", `{"error":{"type":"usage_limit_reached"}}`, http.Header{"Retry-After": {"300"}}, now.Add(300 * time.Second)},
		{"short retry-after beats minute", `{"error":{"type":"usage_limit_reached"}}`, http.Header{"Retry-After": {"7"}}, now.Add(7 * time.Second)},
		{"zero retry-after permits immediate retry", `{"error":{"type":"usage_limit_reached"}}`, http.Header{"Retry-After": {"0"}}, now},
		{"short vendor reset beats minute", `{"error":{"type":"usage_limit_reached","resets_in_seconds":12}}`, http.Header{}, now.Add(12 * time.Second)},
		{"multiple retry-after values ignored", `{"error":{"type":"usage_limit_reached"}}`, http.Header{"Retry-After": {"300", "600"}}, now.Add(time.Minute)},
		{"minute fallback", `{"error":{"type":"usage_limit_reached"}}`, http.Header{}, now.Add(time.Minute)},
		{"past reset ignored", `{"error":{"type":"usage_limit_reached","resets_at":` + itoa(now.Add(-time.Hour).Unix()) + `}}`, http.Header{}, now.Add(time.Minute)},
		{"resets_in_seconds beyond 32 bits ignored", `{"error":{"type":"usage_limit_reached","resets_in_seconds":4294967296}}`, http.Header{}, now.Add(time.Minute)},
		{"resets_at at year 10000 kept", `{"error":{"type":"usage_limit_reached","resets_at":253402300800}}`, http.Header{}, time.Unix(253402300800, 0).UTC()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := vendor.Classify(endpoint, 429, []byte(tc.body), tc.headers, now)
			if !ok || !got.RetryAt.Equal(tc.want) {
				t.Fatalf("Classify = %+v, %v want retry at %s", got, ok, tc.want)
			}
		})
	}
}

func TestClassifyCodexCapacityIsShortModelCooldownOnlyForExactCodes(t *testing.T) {
	vendor, endpoint := codexVendor(t)
	now := time.Unix(1_800_000_000, 0).UTC()
	for _, body := range []string{
		`{"error":{"type":"rate_limit_error","code":"turn_rate_limit_exceeded"}}`,
		`{"error":{"type":"turn_rate_limit_exceeded"}}`,
		`{"error":{"type":"rate_limit_error","code":"model_at_capacity"}}`,
		`{"error":{"type":"rate_limit_error","code":"model_is_at_capacity"}}`,
	} {
		got, ok := vendor.Classify(endpoint, 429, []byte(body), http.Header{}, now)
		if !ok || got.Class != code.CooldownCapacity || got.Scope != adapter.ScopeModel || !got.RetryAt.Equal(now.Add(time.Minute)) || got.NotExecuted {
			t.Fatalf("Classify(%s) = %+v, %v", body, got, ok)
		}
	}
	got, ok := vendor.Classify(endpoint, 429, []byte(`{"error":{"type":"rate_limit_error","code":"turn_rate_limit_exceeded"}}`), http.Header{"Retry-After": {"120"}}, now)
	if !ok || !got.RetryAt.Equal(now.Add(120*time.Second)) {
		t.Fatalf("capacity retry-after = %+v, %v", got, ok)
	}
	for _, body := range []string{
		`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"The model is at capacity"}}`,
		`{"error":{"type":"rate_limit_error","message":"model is at capacity, try again"}}`,
		`{"error":{"type":"usage_limit_reached"}}`,
	} {
		if got, ok := vendor.Classify(endpoint, 500, []byte(body), http.Header{}, now); ok {
			t.Fatalf("Classify(%s, 500) = %+v, want unclassified", body, got)
		}
	}
	if got, ok := vendor.Classify(endpoint, 429, []byte(`{"error":{"type":"rate_limit_error","message":"model is at capacity, try again"}}`), http.Header{}, now); ok {
		t.Fatalf("prose capacity = %+v, want unclassified", got)
	}
}

func TestClassifyStreamWrappedUsageLimitCoolsButIsNotProvenNotExecuted(t *testing.T) {
	vendor, endpoint := codexVendor(t)
	now := time.Unix(1_800_000_000, 0).UTC()
	body := []byte(`{"type":"error","error":{"type":"usage_limit_reached","resets_in_seconds":900}}`)
	got, ok := vendor.Classify(endpoint, 429, body, http.Header{}, now)
	if !ok || got.Class != code.CooldownQuota || got.NotExecuted || !got.RetryAt.Equal(now.Add(900*time.Second)) {
		t.Fatalf("Classify = %+v, %v", got, ok)
	}
	if rejection, ok := vendor.InitialRejection(endpoint, 429, body, http.Header{}, now); ok {
		t.Fatalf("InitialRejection(stream body) = %+v, want unproven", rejection)
	}
}

func TestInitialRejectionKeepsCodexEnvelopesAndClasses(t *testing.T) {
	vendor, endpoint := codexVendor(t)
	now := time.Unix(1_800_000_000, 0).UTC()
	quota, ok := vendor.InitialRejection(endpoint, 429, []byte(`{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`), http.Header{}, now)
	if !ok || quota.Class != upstream.RateLimit || quota.Envelope != "codex_usage_limit_reached" || !quota.RetryAt.Equal(now.Add(600*time.Second)) {
		t.Fatalf("quota rejection = %+v, %v", quota, ok)
	}
	credential, ok := vendor.InitialRejection(endpoint, 401, []byte(`{"error":{"type":"authentication_error","code":"invalid_api_key"}}`), http.Header{}, now)
	if !ok || credential.Class != upstream.Credential || credential.Envelope != "codex_invalid_api_key" || !credential.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("credential rejection = %+v, %v", credential, ok)
	}
	if rejection, ok := vendor.InitialRejection(endpoint, 429, []byte(`{"error":{"type":"rate_limit_error","code":"turn_rate_limit_exceeded"}}`), http.Header{}, now); ok {
		t.Fatalf("capacity rejection = %+v, want no replay proof", rejection)
	}
	other, found := adapter.Lookup(code.AdapterOpenCodeGo)
	if !found {
		t.Fatal("opencode vendor missing")
	}
	if got, ok := other.Classify(adapter.Endpoint{}, 429, []byte(`{"error":{"type":"usage_limit_reached"}}`), http.Header{}, now); ok {
		t.Fatalf("non-codex Classify = %+v, want unclassified this ticket", got)
	}
	if got, ok := vendor.Classify(endpoint, 429, []byte(`{"error":{"type":"usage_limit_reached"},"extra":1}`), http.Header{}, now); !ok || got.NotExecuted {
		t.Fatalf("extra-member Classify = %+v, %v want classified without proof", got, ok)
	}
}

func itoa(value int64) string {
	return strconv.FormatInt(value, 10)
}

func TestUnqualifiedQuotaEnvelopesDoNotAuthorizeReplay(t *testing.T) {
	for _, tc := range []struct {
		adapter code.Adapter
		body    string
	}{
		{code.AdapterZAICoding, `{"error":{"code":"1308","message":"usage limit reached"}}`},
		{code.AdapterKimiCode, `{"error":{"message":"quota exceeded","type":"rate_limit_error","code":"exceeded_current_quota_error"}}`},
		{code.AdapterQwenTokenPlan, `{"error":{"message":"Your token-plan quota has been exhausted.","type":"insufficient_quota","param":null,"code":"insufficient_quota"}}`},
	} {
		vendor, ok := adapter.Lookup(tc.adapter)
		if !ok {
			t.Fatalf("adapter %s unavailable", tc.adapter)
		}
		endpoint, ok := vendor.Endpoint("v1/chat/completions")
		if !ok {
			t.Fatalf("adapter %s chat endpoint unavailable", tc.adapter)
		}
		now := time.Unix(1_800_000_000, 0).UTC()
		classification, ok := vendor.Classify(endpoint, 429, []byte(tc.body), http.Header{}, now)
		if !ok || classification.Class != code.CooldownQuota || classification.NotExecuted {
			t.Errorf("%s classification = %+v, %v", tc.adapter, classification, ok)
		}
		if rejection, ok := vendor.InitialRejection(endpoint, 429, []byte(tc.body), http.Header{}, now); ok {
			t.Errorf("%s unexpectedly authorizes replay: %+v", tc.adapter, rejection)
		}
	}
}

func TestClassifyCodexExpandedBanEntitlementRateConcurrencyAndHeaders(t *testing.T) {
	vendor, endpoint := codexVendor(t)
	now := time.Unix(1_800_000_000, 0).UTC()

	for _, tc := range []struct {
		name   string
		status int
		body   string
		hdr    http.Header
		want   adapter.Classification
	}{
		{
			name:   "deactivated account 401",
			status: 401,
			body:   `{"error":{"code":"account_deactivated","message":"Your account has been deactivated"}}`,
			want:   adapter.Classification{Class: code.CooldownEntitlement, Scope: adapter.ScopeCredential, Envelope: "codex_account_deactivated", DeactivateCredential: true, SuppressFallback: true},
		},
		{
			name:   "suspended detail envelope 403",
			status: 403,
			body:   `{"detail":{"code":"account_suspended","message":"Account suspended"}}`,
			want:   adapter.Classification{Class: code.CooldownEntitlement, Scope: adapter.ScopeCredential, Envelope: "codex_account_deactivated", DeactivateCredential: true, SuppressFallback: true},
		},
		{
			name:   "entitlement refused 403",
			status: 403,
			body:   `{"error":{"code":"subscription_required","message":"upgrade plan"}}`,
			want:   adapter.Classification{Class: code.CooldownEntitlement, Scope: adapter.ScopeCredential, Envelope: "codex_entitlement_refused", RetryAt: now.Add(30 * time.Minute)},
		},
		{
			name:   "rate limit evicts edge pool",
			status: 429,
			body:   `{"error":{"code":"rate_limit_exceeded"}}`,
			want:   adapter.Classification{Class: code.CooldownRate, Scope: adapter.ScopeCredential, Envelope: "codex_rate_limit_exceeded", EvictEdgePool: true, RetryAt: now.Add(time.Minute)},
		},
		{
			name:   "concurrency limit",
			status: 429,
			body:   `{"error":{"code":"concurrency_limit_exceeded"}}`,
			want:   adapter.Classification{Class: code.CooldownConcurrency, Scope: adapter.ScopeCredential, Envelope: "codex_concurrency_limit_exceeded", RetryAt: now.Add(time.Minute)},
		},
		{
			name:   "usage_limit_exceeded",
			status: 429,
			body:   `{"error":{"code":"usage_limit_exceeded","resets_in_seconds":300}}`,
			want:   adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, Envelope: "codex_quota_exceeded", RetryAt: now.Add(300 * time.Second)},
		},
		{
			name:   "header driven 429 exhaustion",
			status: 429,
			body:   `{"error":{"message":"slow down"}}`,
			hdr:    http.Header{"X-Codex-Primary-Used-Percent": {"100"}, "X-Codex-Primary-Reset-After-Seconds": {"180"}},
			want:   adapter.Classification{Class: code.CooldownQuota, Scope: adapter.ScopeCredential, Envelope: "codex_usage_limit_reached", RetryAt: now.Add(180 * time.Second)},
		},
		{
			name:   "503 server overloaded",
			status: 503,
			body:   `{"error":{"code":"server_overloaded"}}`,
			want:   adapter.Classification{Class: code.CooldownCapacity, Scope: adapter.ScopeModel, Envelope: "codex_overloaded", RetryAt: now.Add(30 * time.Second)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := vendor.Classify(endpoint, tc.status, []byte(tc.body), tc.hdr, now)
			if !ok {
				t.Fatalf("expected classification, got ok=false")
			}
			if got.Class != tc.want.Class || got.Scope != tc.want.Scope || got.Envelope != tc.want.Envelope ||
				got.DeactivateCredential != tc.want.DeactivateCredential || got.SuppressFallback != tc.want.SuppressFallback ||
				got.EvictEdgePool != tc.want.EvictEdgePool || !got.RetryAt.Equal(tc.want.RetryAt) {
				t.Fatalf("Classify = %+v, want %+v", got, tc.want)
			}
		})
	}

	if rej, ok := vendor.InitialRejection(endpoint, 401, []byte(`{"error":{"code":"token_expired"}}`), http.Header{}, now); !ok || rej.Class != upstream.Credential || rej.Envelope != "codex_token_expired" {
		t.Fatalf("InitialRejection(token_expired) = %+v, %v", rej, ok)
	}
	if rej, ok := vendor.InitialRejection(endpoint, 401, []byte(`{"error":{"code":"account_deactivated"}}`), http.Header{}, now); ok {
		t.Fatalf("deactivated account must not authorize replay: %+v", rej)
	}
}
