package adapter

import (
	"net/http"
	"slices"
	"strings"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func classifyOpenDesignGo(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status != http.StatusUnauthorized && status != http.StatusPaymentRequired && status != http.StatusForbidden &&
		status != http.StatusBadRequest && status != http.StatusTooManyRequests &&
		status != http.StatusServiceUnavailable {
		return Classification{}, false
	}
	code, typeName, message, ok := openDesignFailure(body)
	if !ok {
		return Classification{}, false
	}
	code = strings.ToLower(code)
	typeName = strings.ToLower(typeName)
	if (status == http.StatusUnauthorized || status == http.StatusForbidden) && isAccountDeactivated(typeName, code, message) {
		return deactivatedClassification("opendesign_account_deactivated"), true
	}
	switch status {
	case http.StatusPaymentRequired:
		if _, matched := matchErrorCode([]string{"quota_exhausted", "insufficient_quota", "insufficient_balance"}, code, typeName); matched {
			return Classification{
				Class:    codemode.CooldownQuota,
				Scope:    ScopeCredential,
				RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
				Envelope: "opendesign_quota_exhausted",
			}, true
		}
	case http.StatusForbidden:
		if matched, ok := matchErrorCode([]string{"tier_model_not_entitled", "tier_request_kind_not_entitled"}, code, typeName); ok {
			return Classification{
				Class:    codemode.CooldownEntitlement,
				Scope:    ScopeModel,
				RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
				Envelope: "opendesign_" + matched,
			}, true
		}
	case http.StatusBadRequest, http.StatusTooManyRequests:
		if _, ok := matchErrorCode([]string{"tier_limit_exceeded"}, code, typeName); ok {
			reset, hasReset := openDesignResetAt(message, now)
			lower := strings.ToLower(message)
			switch {
			case strings.Contains(lower, "membership concurrency limit exceeded"):
				return Classification{
					Class:    codemode.CooldownConcurrency,
					Scope:    ScopeCredential,
					RetryAt:  retryAtFrom(reset, hasReset, headers, now),
					Envelope: "opendesign_membership_concurrency_limit",
				}, true
			case strings.Contains(lower, "membership rpm limit exceeded"):
				return Classification{
					Class:    codemode.CooldownRate,
					Scope:    ScopeCredential,
					RetryAt:  retryAtFrom(reset, hasReset, headers, now),
					Envelope: "opendesign_membership_rpm_limit",
				}, true
			}
			return Classification{}, false
		}
		if status != http.StatusTooManyRequests {
			return Classification{}, false
		}
		if _, ok := matchErrorCode([]string{"model_limit_exceeded"}, code, typeName); ok {
			reset, hasReset := openDesignResetAt(message, now)
			return Classification{
				Class:    codemode.CooldownQuota,
				Scope:    ScopeModel,
				RetryAt:  retryAtFrom(reset, hasReset, headers, now),
				Envelope: "opendesign_model_limit_exceeded",
			}, true
		}
		if _, ok := matchErrorCode([]string{"quota_exhausted", "insufficient_quota", "insufficient_balance"}, code, typeName); ok {
			return Classification{
				Class:    codemode.CooldownQuota,
				Scope:    ScopeCredential,
				RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
				Envelope: "opendesign_quota_exhausted",
			}, true
		}
		if _, ok := matchErrorCode([]string{"rate_limit_exceeded", "rate_limit_error", "too_many_requests"}, code, typeName); ok {
			return Classification{
				Class:    codemode.CooldownRate,
				Scope:    ScopeCredential,
				RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
				Envelope: "opendesign_rate_limit_exceeded",
			}, true
		}
	case http.StatusServiceUnavailable:
		if _, ok := matchErrorCode([]string{"upstream_rate_limited"}, code, typeName); ok {
			return Classification{
				Class:    codemode.CooldownCapacity,
				Scope:    ScopeModel,
				RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
				Envelope: "opendesign_upstream_rate_limited",
			}, true
		}
	}
	return Classification{}, false
}

func matchErrorCode(allowed []string, candidates ...string) (string, bool) {
	for _, candidate := range candidates {
		if candidate != "" && slices.Contains(allowed, candidate) {
			return candidate, true
		}
	}
	return "", false
}

func openDesignFailure(body []byte) (string, string, string, bool) {
	document, ok := parseErrorDocument(body)
	if !ok {
		return "", "", "", false
	}
	root := document.Root()
	if failure, ok := root.Lookup("error"); ok {
		switch failure.Kind() {
		case oif.Object:
			code, _ := lookupStringField(failure, "code")
			typeName, _ := lookupStringField(failure, "type")
			message, _ := lookupStringField(failure, "message")
			if code == "" && typeName == "" && message == "" {
				return "", "", "", false
			}
			return code, typeName, message, true
		case oif.String:
			text, _ := failure.Text()
			message, _ := lookupStringField(root, "message")
			if text == "" && message == "" {
				return "", "", "", false
			}
			return text, text, message, true
		default:
			return "", "", "", false
		}
	}
	code, _ := lookupStringField(root, "code")
	typeName, _ := lookupStringField(root, "type")
	message, _ := lookupStringField(root, "message")
	if code == "" && typeName == "" && message == "" {
		return "", "", "", false
	}
	return code, typeName, message, true
}

func openDesignResetAt(message string, now time.Time) (time.Time, bool) {
	lower := strings.ToLower(message)
	for _, marker := range []string{"resets at ", "resets ", "try again after "} {
		index := strings.Index(lower, marker)
		if index < 0 {
			continue
		}
		token := strings.TrimSpace(message[index+len(marker):])
		if end := strings.IndexAny(token, " \t\r\n,;()[]{}"); end >= 0 {
			token = token[:end]
		}
		token = strings.TrimRight(token, ".,;:")
		parsed, err := time.Parse(time.RFC3339Nano, token)
		if err == nil && parsed.After(now) {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}
