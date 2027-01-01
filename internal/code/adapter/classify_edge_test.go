package adapter_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func TestClassifyEdgeCloudflareChallengeAcrossAdapters(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	adapters := []struct {
		name    string
		adapter code.Adapter
		path    string
	}{
		{name: "claude", adapter: code.AdapterClaude, path: "v1/messages"},
		{name: "codex", adapter: code.AdapterCodex, path: "responses"},
		{name: "opendesign", adapter: code.AdapterOpenDesignGo, path: "v1/messages"},
	}

	cases := []struct {
		name    string
		status  int
		headers http.Header
		body    string
		retryAt time.Time
	}{
		{
			name:    "403 Cf-Mitigated header empty body",
			status:  http.StatusForbidden,
			headers: http.Header{"Cf-Mitigated": {"challenge"}},
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "429 Cf-Mitigated header empty body with Retry-After",
			status:  http.StatusTooManyRequests,
			headers: http.Header{"Cf-Mitigated": {"challenge"}, "Retry-After": {"45"}},
			retryAt: now.Add(45 * time.Second),
		},
		{
			name:    "429 challenge-platform marker",
			status:  http.StatusTooManyRequests,
			body:    `<html><script src="/cdn-cgi/challenge-platform/h/b/orchestrate"></script></html>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "429 __cf_chl_ marker",
			status:  http.StatusTooManyRequests,
			body:    `<html><script>window.__cf_chl_opt={};</script></html>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "403 cf-browser-verification marker",
			status:  http.StatusForbidden,
			body:    `<div class="cf-browser-verification">Checking your browser</div>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "429 cloudflare just a moment",
			status:  http.StatusTooManyRequests,
			body:    `<html><title>Just a moment...</title><body>Cloudflare</body></html>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "403 cloudflare attention required",
			status:  http.StatusForbidden,
			body:    `<html><title>Attention Required! | Cloudflare</title></html>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "429 cloudflare enable javascript and cookies",
			status:  http.StatusTooManyRequests,
			body:    `<html><body>Enable JavaScript and cookies to continue (Cloudflare)</body></html>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "429 cloudflare error 1015",
			status:  http.StatusTooManyRequests,
			body:    `<html><title>Error 1015 | Cloudflare</title><body>You are being rate limited</body></html>`,
			retryAt: now.Add(10 * time.Second),
		},
	}

	for _, target := range adapters {
		vendor, ok := adapter.Lookup(target.adapter)
		if !ok {
			t.Fatalf("vendor %s missing", target.name)
		}
		endpoint, ok := vendor.Endpoint(target.path)
		if !ok {
			t.Fatalf("endpoint %s missing for %s", target.path, target.name)
		}
		for _, tc := range cases {
			t.Run(target.name+"/"+tc.name, func(t *testing.T) {
				got, matched := vendor.Classify(endpoint, tc.status, []byte(tc.body), tc.headers, now)
				if !matched || got.Class != code.CooldownRate || got.Scope != adapter.ScopeCredential ||
					got.Envelope != "edge_cloudflare_challenge" || !got.EvictEdgePool || !got.RetryAt.Equal(tc.retryAt) {
					t.Fatalf("Classify = %+v, %v; want edge_cloudflare_challenge rate/credential evict retryAt=%s", got, matched, tc.retryAt)
				}
			})
		}
	}
}

func TestClassifyEdgeRegionBlockedAndRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	vendor, ok := adapter.Lookup(code.AdapterClaude)
	if !ok {
		t.Fatal("claude vendor missing")
	}
	endpoint, ok := vendor.Endpoint("v1/messages")
	if !ok {
		t.Fatal("claude endpoint missing")
	}

	cases := []struct {
		name    string
		status  int
		headers http.Header
		body    string
		retryAt time.Time
	}{
		{
			name:    "HTTP 451 empty body default cooldown",
			status:  http.StatusUnavailableForLegalReasons,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "HTTP 451 honors Retry-After above minimum",
			status:  http.StatusUnavailableForLegalReasons,
			headers: http.Header{"Retry-After": {"90"}},
			body:    `unavailable for legal reasons`,
			retryAt: now.Add(90 * time.Second),
		},
		{
			name:    "HTTP 451 clamps Retry-After below minimum",
			status:  http.StatusUnavailableForLegalReasons,
			headers: http.Header{"Retry-After": {"3"}},
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "HTTP 403 Cloudflare 1020 plain text",
			status:  http.StatusForbidden,
			headers: http.Header{"Retry-After": {"45"}},
			body:    `error code: 1020`,
			retryAt: now.Add(45 * time.Second),
		},
		{
			name:    "HTTP 403 Cloudflare 1020 HTML",
			status:  http.StatusForbidden,
			body:    `<html><title>Access denied | Cloudflare</title><body>Error 1020</body></html>`,
			retryAt: now.Add(10 * time.Second),
		},
		{
			name:    "HTTP 400 user location not supported honors Retry-After",
			status:  http.StatusBadRequest,
			headers: http.Header{"Retry-After": {"60"}},
			body:    `{"error":{"message":"User location is not supported for the API use."}}`,
			retryAt: now.Add(60 * time.Second),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, matched := vendor.Classify(endpoint, tc.status, []byte(tc.body), tc.headers, now)
			if !matched || got.Class != code.CooldownCapacity || got.Scope != adapter.ScopeCredential ||
				got.Envelope != "edge_region_blocked" || !got.EvictEdgePool || !got.RetryAt.Equal(tc.retryAt) {
				t.Fatalf("Classify = %+v, %v; want edge_region_blocked capacity/credential evict retryAt=%s", got, matched, tc.retryAt)
			}
		})
	}

	// Non-matching edge cases: error 1015 on 403, error 1020 on 400, and Cloudflare 520-526.
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "403 error 1015 is not challenge", status: http.StatusForbidden, body: `Cloudflare Error 1015`},
		{name: "400 error 1020 is not region blocked", status: http.StatusBadRequest, body: `error code: 1020`},
		{name: "522 cloudflare origin error", status: 522, body: `Cloudflare Just a moment`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, matched := vendor.Classify(endpoint, tc.status, []byte(tc.body), http.Header{}, now); matched {
				t.Fatalf("Classify(%d, %q) = %+v, want unclassified", tc.status, tc.body, got)
			}
		})
	}
}
