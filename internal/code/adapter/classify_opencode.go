package adapter

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	"net/http"
	"slices"
	"strings"
	"time"
)

var (
	openCodeQuotaCodes    = []string{"insufficient_quota", "quota_exceeded", "plan_limit_exceeded", "allowance_exceeded"}
	openCodeRateCodes     = []string{"rate_limit_error", "rate_limit_exceeded", "too_many_requests"}
	openCodeOverloadCodes = []string{"overloaded_error", "server_overloaded", "service_unavailable"}
	openCodeDeniedCodes   = []string{"forbidden", "permission_error", "invalid_session", "client_unsupported"}
)

func classifyOpenCodeGo(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		if classified, ok := classifyStandardRevocation(body, "opencode_account_deactivated"); ok {
			return classified, true
		}
		if status == http.StatusUnauthorized {
			return Classification{}, false
		}
	}
	if status != http.StatusTooManyRequests && status != http.StatusForbidden {
		return Classification{}, false
	}
	_, typeName, code, _, ok := rejectionDocument(body)
	if !ok {
		return Classification{}, false
	}
	typeName = strings.ToLower(typeName)
	code = strings.ToLower(code)
	if status == http.StatusForbidden {
		if matchesAny(openCodeDeniedCodes, code, typeName) {
			return Classification{
				Class:    codemode.CooldownEntitlement,
				Scope:    ScopeCredential,
				RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
				Envelope: "opencode_forbidden",
			}, true
		}
		return Classification{}, false
	}
	if matchesAny(openCodeQuotaCodes, code, typeName) {
		return Classification{
			Class:    codemode.CooldownQuota,
			Scope:    ScopeCredential,
			RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
			Envelope: "opencode_quota_exceeded",
		}, true
	}
	if matchesAny(openCodeOverloadCodes, code, typeName) {
		return Classification{
			Class:    codemode.CooldownCapacity,
			Scope:    ScopeModel,
			RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
			Envelope: "opencode_overloaded",
		}, true
	}
	if matchesAny(openCodeRateCodes, code, typeName) {
		return Classification{
			Class:    codemode.CooldownRate,
			Scope:    ScopeCredential,
			RetryAt:  retryAtFrom(time.Time{}, false, headers, now),
			Envelope: "opencode_rate_limit",
		}, true
	}
	return Classification{}, false
}

func matchesAny(allowed []string, candidates ...string) bool {
	return slices.ContainsFunc(candidates, func(value string) bool {
		return value != "" && slices.Contains(allowed, value)
	})
}
