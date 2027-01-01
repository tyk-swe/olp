package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"net/http"
	"strings"
	"time"
)

const edgeMinCooldown = 10 * time.Second

func isCloudflareChallenge(status int, headers http.Header, body []byte) bool {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return false
	}
	if mitigated := headerValue(headers, "Cf-Mitigated"); mitigated != "" {
		return true
	}
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "challenge-platform") ||
		strings.Contains(lower, "__cf_chl_") ||
		strings.Contains(lower, "cf-browser-verification") {
		return true
	}
	if strings.Contains(lower, "cloudflare") {
		if strings.Contains(lower, "just a moment") ||
			strings.Contains(lower, "attention required") ||
			strings.Contains(lower, "enable javascript and cookies") ||
			(status == http.StatusTooManyRequests && strings.Contains(lower, "error 1015")) {
			return true
		}
	}
	return false
}

func isRegionBlocked(status int, body []byte) bool {
	if status == http.StatusUnavailableForLegalReasons {
		return true
	}
	if status != http.StatusBadRequest && status != http.StatusForbidden {
		return false
	}
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "user location is not supported") {
		return true
	}
	if status == http.StatusForbidden {
		if strings.Contains(lower, "error code: 1020") ||
			strings.Contains(lower, "error 1020") ||
			(strings.Contains(lower, "cloudflare") && strings.Contains(lower, "1020")) {
			return true
		}
	}
	return false
}

func edgeRetryAt(headers http.Header, now time.Time) time.Time {
	retryAt := retryAtWithDefault(time.Time{}, false, headers, now, edgeMinCooldown)
	if retryAt.Before(now.Add(edgeMinCooldown)) {
		return now.Add(edgeMinCooldown)
	}
	return retryAt
}

func classifyEdge(status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if isCloudflareChallenge(status, headers, body) {
		return Classification{
			Class:         code.CooldownRate,
			Scope:         ScopeCredential,
			RetryAt:       edgeRetryAt(headers, now),
			Envelope:      "edge_cloudflare_challenge",
			EvictEdgePool: true,
		}, true
	}
	if isRegionBlocked(status, body) {
		return Classification{
			Class:         code.CooldownCapacity,
			Scope:         ScopeCredential,
			RetryAt:       edgeRetryAt(headers, now),
			Envelope:      "edge_region_blocked",
			EvictEdgePool: true,
		}, true
	}
	return Classification{}, false
}
