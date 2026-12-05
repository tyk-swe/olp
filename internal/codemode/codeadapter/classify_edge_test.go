package codeadapter

import (
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/codemode"
)

func TestIsCloudflareChallengeDetectsWAFAndExcludesOriginErrors(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		headers http.Header
		body    string
		want    bool
	}{
		{"cf-mitigated header", 403, http.Header{"Cf-Mitigated": {"challenge"}}, "blocked", true},
		{"non-canonical cf-mitigated header", 403, http.Header{"cf-mitigated": {"challenge"}}, "", true},
		{"challenge-platform html", 403, http.Header{}, `<script src="/cdn-cgi/challenge-platform/h/b/orchestrate"></script>`, true},
		{"just a moment cloudflare", 403, http.Header{}, `<title>Just a moment...</title><div>Cloudflare</div>`, true},
		{"just a moment without cloudflare", 403, http.Header{}, `<title>Just a moment...</title>`, false},
		{"plain 403 auth error", 403, http.Header{}, `{"error":{"type":"permission_error","message":"denied"}}`, false},
		{"520 origin error excluded", 520, http.Header{"Cf-Mitigated": {"challenge"}}, `Just a moment Cloudflare challenge-platform`, false},
		{"522 origin timeout excluded", 522, http.Header{}, `Cloudflare challenge-platform`, false},
		{"526 invalid ssl excluded", 526, http.Header{}, `Cloudflare`, false},
		{"401 unauthorized excluded", 401, http.Header{"Cf-Mitigated": {"challenge"}}, `challenge-platform`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCloudflareChallenge(tc.status, tc.headers, []byte(tc.body)); got != tc.want {
				t.Fatalf("IsCloudflareChallenge(%d) = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

func TestClassifyEdgeFlagsEvictionAndTransientCooldown(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	codex, found := Lookup(codemode.AdapterCodex)
	if !found {
		t.Fatal("codex vendor missing")
	}
	endpoint, found := codex.Endpoint("responses")
	if !found {
		t.Fatal("codex responses endpoint missing")
	}

	got, ok := codex.Classify(endpoint, 403, []byte(`<html><title>Just a moment...</title>Cloudflare</html>`), http.Header{}, now)
	if !ok || got.Class != codemode.CooldownRate || got.Scope != ScopeCredential || !got.EvictEdgePool || got.DeactivateCredential || got.Envelope != "edge_cloudflare_challenge" || !got.RetryAt.Equal(now.Add(10*time.Second)) {
		t.Fatalf("Classify(cf challenge) = %+v, %v", got, ok)
	}
	longer, ok := codex.Classify(endpoint, 403, nil, http.Header{"Cf-Mitigated": {"challenge"}, "Retry-After": {"45"}}, now)
	if !ok || !longer.RetryAt.Equal(now.Add(45*time.Second)) {
		t.Fatalf("Classify(cf challenge Retry-After 45) = %+v, %v", longer, ok)
	}
	shorter, ok := codex.Classify(endpoint, 403, nil, http.Header{"Cf-Mitigated": {"challenge"}, "Retry-After": {"2"}}, now)
	if !ok || !shorter.RetryAt.Equal(now.Add(10*time.Second)) {
		t.Fatalf("Classify(cf challenge Retry-After 2) = %+v, %v want clamped >=10s", shorter, ok)
	}

	geoBody := []byte(`{"error":{"code":400,"message":"User location is not supported for the API use.","status":"FAILED_PRECONDITION"}}`)
	if !isRegionBlocked(400, geoBody) {
		t.Fatal("IsRegionBlocked should detect geo-block 400")
	}
	if isRegionBlocked(200, geoBody) {
		t.Fatal("IsRegionBlocked should ignore 200")
	}
	antigravity, found := Lookup(codemode.AdapterAntigravity)
	if !found {
		t.Fatal("antigravity vendor missing")
	}
	geo, ok := antigravity.Classify(Endpoint{}, 400, geoBody, http.Header{}, now)
	if !ok || !geo.EvictEdgePool || geo.DeactivateCredential || geo.Envelope != "edge_region_blocked" {
		t.Fatalf("Classify(geo-block) = %+v, %v", geo, ok)
	}
}
