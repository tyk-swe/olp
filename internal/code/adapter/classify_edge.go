package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"net/http"
	"strings"
	"time"
)

const edgeMinCooldown = 10 * time.Second

func isCloudflareChallenge(codex bool, status int, headers http.Header, body []byte) bool {
	if status >= 520 && status <= 526 {
		return false
	}
	if codex {
		if status != http.StatusForbidden && status != http.StatusTooManyRequests {
			return false
		}
	} else if status != http.StatusForbidden {
		return false
	}
	if mitigated := headerValue(headers, "Cf-Mitigated"); mitigated != "" {
		return true
	}
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "challenge-platform") {
		return true
	}
	if codex && (strings.Contains(lower, "__cf_chl_") || strings.Contains(lower, "cf-browser-verification")) {
		return true
	}
	if strings.Contains(lower, "cloudflare") {
		if strings.Contains(lower, "just a moment") {
			return true
		}
		if codex && (strings.Contains(lower, "attention required") ||
			strings.Contains(lower, "enable javascript and cookies") ||
			(status == http.StatusTooManyRequests && strings.Contains(lower, "error 1015"))) {
			return true
		}
	}
	return false
}

func isRegionBlocked(status int, body []byte) bool {
	if status != http.StatusBadRequest && status != http.StatusForbidden {
		return false
	}
	return strings.Contains(strings.ToLower(string(body)), "user location is not supported")
}

func classifyEdge(codex bool, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if isCloudflareChallenge(codex, status, headers, body) {
		retryAt := retryAtWithDefault(time.Time{}, false, headers, now, edgeMinCooldown)
		if retryAt.Before(now.Add(edgeMinCooldown)) {
			retryAt = now.Add(edgeMinCooldown)
		}
		return Classification{
			Class:         code.CooldownRate,
			Scope:         ScopeCredential,
			RetryAt:       retryAt,
			Envelope:      "edge_cloudflare_challenge",
			EvictEdgePool: true,
		}, true
	}
	if isRegionBlocked(status, body) {
		return Classification{
			Class:         code.CooldownCapacity,
			Scope:         ScopeCredential,
			RetryAt:       now.Add(edgeMinCooldown),
			Envelope:      "edge_region_blocked",
			EvictEdgePool: true,
		}, true
	}
	return Classification{}, false
}
