package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func classifyAntigravity(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	document, ok := parseErrorDocument(body)
	if !ok {
		return Classification{}, false
	}
	rpcStatus, _ := lookupText(document, "/error/status")
	message, _ := lookupText(document, "/error/message")
	details, _ := document.Lookup("/error/details")
	reason, reset, hasReset := antigravityDetails(details, now)
	if status == http.StatusForbidden && strings.EqualFold(rpcStatus, "PERMISSION_DENIED") && isAntigravityTOSViolation(reason, message) {
		return deactivatedClassification("antigravity_tos_violation"), true
	}
	if (status == http.StatusUnauthorized || status == http.StatusForbidden) && isAccountDeactivated(rpcStatus, reason, message) {
		return deactivatedClassification("antigravity_account_deactivated"), true
	}
	if status != http.StatusTooManyRequests {
		return Classification{}, false
	}
	if strings.EqualFold(reason, "MODEL_CAPACITY_EXHAUSTED") || strings.Contains(strings.ToLower(message), "model capacity") {
		return Classification{
			Class:    code.CooldownCapacity,
			Scope:    ScopeModel,
			RetryAt:  retryAtFrom(reset, hasReset, headers, now),
			Envelope: "antigravity_model_capacity",
		}, true
	}
	if strings.EqualFold(rpcStatus, "RESOURCE_EXHAUSTED") || strings.EqualFold(reason, "QUOTA_EXHAUSTED") || strings.EqualFold(reason, "RATE_LIMIT_EXCEEDED") {
		class := code.CooldownQuota
		envelope := "antigravity_resource_exhausted"
		if strings.EqualFold(reason, "RATE_LIMIT_EXCEEDED") {
			class = code.CooldownRate
			envelope = "antigravity_rate_limit"
		}
		return Classification{
			Class:    class,
			Scope:    ScopeCredential,
			RetryAt:  retryAtFrom(reset, hasReset, headers, now),
			Envelope: envelope,
		}, true
	}
	return Classification{}, false
}

func isAntigravityTOSViolation(reason, message string) bool {
	if strings.EqualFold(reason, "TOS_VIOLATION") || strings.EqualFold(reason, "ACCOUNT_SUSPENDED") {
		return true
	}
	upper := strings.ToUpper(message)
	return strings.Contains(upper, "TOS_VIOLATION") || strings.Contains(upper, "TERMS OF SERVICE")
}

func antigravityDetails(details oif.Value, now time.Time) (string, time.Time, bool) {
	if details.Kind() != oif.Array {
		return "", time.Time{}, false
	}
	var reason string
	var reset time.Time
	var hasReset bool
	for _, entry := range details.Elements() {
		if entry.Kind() != oif.Object {
			continue
		}
		if reason == "" {
			if value, ok := entry.Lookup("reason"); ok {
				if text, isText := value.Text(); isText && text != "" {
					reason = text
				}
			}
		}
		if !hasReset {
			if candidate, ok := antigravityDetailReset(entry, now); ok {
				reset, hasReset = candidate, true
			}
		}
	}
	return reason, reset, hasReset
}

func antigravityDetailReset(entry oif.Value, now time.Time) (time.Time, bool) {
	if delay, ok := entry.Lookup("retryDelay"); ok {
		if text, isText := delay.Text(); isText {
			if parsed, err := time.ParseDuration(text); err == nil && parsed > 0 {
				return now.Add(parsed), true
			}
		}
	}
	metadata, ok := entry.Lookup("metadata")
	if !ok || metadata.Kind() != oif.Object {
		return time.Time{}, false
	}
	if stamp, ok := metadata.Lookup("quotaResetTimeStamp"); ok {
		if text, isText := stamp.Text(); isText {
			if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil && parsed.After(now) {
				return parsed.UTC(), true
			}
		}
	}
	if delay, ok := metadata.Lookup("quotaResetDelay"); ok {
		if text, isText := delay.Text(); isText {
			if parsed, err := time.ParseDuration(text); err == nil && parsed > 0 {
				return now.Add(parsed), true
			}
		}
	}
	return time.Time{}, false
}
