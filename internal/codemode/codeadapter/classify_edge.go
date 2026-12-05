package codeadapter

import (
	"github.com/tyk-swe/olp/internal/codemode"
	"net/http"
	"strings"
	"time"
)

const edgeMinCooldown = 10 * time.Second

func isCloudflareChallenge(status int, headers http.Header, body []byte) bool {
	if status >= 520 && status <= 526 || status != http.StatusForbidden {
		return false
	}
	if mitigated := headerValue(headers, "Cf-Mitigated"); mitigated != "" {
		return true
	}
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "challenge-platform") {
		return true
	}
	return strings.Contains(lower, "just a moment") && strings.Contains(lower, "cloudflare")
}

func isRegionBlocked(status int, body []byte) bool {
	if status != http.StatusBadRequest && status != http.StatusForbidden {
		return false
	}
	return strings.Contains(strings.ToLower(string(body)), "user location is not supported")
}

func classifyEdge(status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if isCloudflareChallenge(status, headers, body) {
		retryAt := retryAtWithDefault(time.Time{}, false, headers, now, edgeMinCooldown)
		if retryAt.Before(now.Add(edgeMinCooldown)) {
			retryAt = now.Add(edgeMinCooldown)
		}
		return Classification{
			Class:         codemode.CooldownRate,
			Scope:         ScopeCredential,
			RetryAt:       retryAt,
			Envelope:      "edge_cloudflare_challenge",
			EvictEdgePool: true,
		}, true
	}
	if isRegionBlocked(status, body) {
		return Classification{
			Class:         codemode.CooldownCapacity,
			Scope:         ScopeCredential,
			RetryAt:       now.Add(edgeMinCooldown),
			Envelope:      "edge_region_blocked",
			EvictEdgePool: true,
		}, true
	}
	return Classification{}, false
}
