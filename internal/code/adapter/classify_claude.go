package adapter

import (
	"github.com/tyk-swe/olp/internal/code"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type claudeRateLimit struct {
	Status          string
	FiveHourStatus  string
	SevenDayStatus  string
	SevenDayOI      string
	OverageStatus   string
	FiveHourUtil    *float64
	SevenDayUtil    *float64
	ResetAt         *time.Time
	FiveHourResetAt *time.Time
	SevenDayResetAt *time.Time
}

func parseClaudeRateLimit(headers http.Header) (claudeRateLimit, bool) {
	info := claudeRateLimit{
		Status:          strings.ToLower(headerValue(headers, "Anthropic-Ratelimit-Unified-Status")),
		FiveHourStatus:  strings.ToLower(headerValue(headers, "Anthropic-Ratelimit-Unified-5h-Status")),
		SevenDayStatus:  strings.ToLower(headerValue(headers, "Anthropic-Ratelimit-Unified-7d-Status")),
		SevenDayOI:      strings.ToLower(headerValue(headers, "Anthropic-Ratelimit-Unified-7d_oi-Status")),
		OverageStatus:   strings.ToLower(headerValue(headers, "Anthropic-Ratelimit-Unified-Overage-Status")),
		FiveHourUtil:    parseUnitFloat(headerValue(headers, "Anthropic-Ratelimit-Unified-5h-Utilization")),
		SevenDayUtil:    parseUnitFloat(headerValue(headers, "Anthropic-Ratelimit-Unified-7d-Utilization")),
		ResetAt:         parseUnixSeconds(headerValue(headers, "Anthropic-Ratelimit-Unified-Reset")),
		FiveHourResetAt: parseUnixSeconds(headerValue(headers, "Anthropic-Ratelimit-Unified-5h-Reset")),
		SevenDayResetAt: parseUnixSeconds(headerValue(headers, "Anthropic-Ratelimit-Unified-7d-Reset")),
	}
	present := info.Status != "" || info.FiveHourStatus != "" || info.SevenDayStatus != "" ||
		info.SevenDayOI != "" || info.OverageStatus != "" ||
		info.FiveHourUtil != nil || info.SevenDayUtil != nil || info.ResetAt != nil
	return info, present
}

func classifyClaude(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return classifyStandardRevocation(body, "claude_account_deactivated")
	}
	if status == 529 {
		return Classification{Class: code.CooldownCapacity, Scope: ScopeModel, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "claude_overloaded"}, true
	}
	if status != http.StatusTooManyRequests {
		return Classification{}, false
	}
	if unified, ok := parseClaudeRateLimit(headers); ok {
		if classified, matched := classifyClaudeUnified(unified, headers, now); matched {
			return classified, true
		}
	}
	document, typeName, _, _, ok := rejectionDocument(body)
	if !ok {
		return Classification{}, false
	}
	message, _ := lookupText(document, "/error/message")
	switch typeName {
	case "overloaded_error":
		return Classification{Class: code.CooldownCapacity, Scope: ScopeModel, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "claude_overloaded"}, true
	case "rate_limit_error":
		// RPM/TPM 429s must not inherit multi-hour unified 5h/7d reset timestamps.
		return Classification{Class: code.CooldownRate, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "claude_rate_limit"}, true
	case "billing_error":
		return Classification{Class: code.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "claude_billing_error"}, true
	}
	if strings.Contains(strings.ToLower(message), "overloaded") {
		return Classification{Class: code.CooldownCapacity, Scope: ScopeModel, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "claude_overloaded"}, true
	}
	return Classification{}, false
}

func classifyClaudeUnified(u claudeRateLimit, headers http.Header, now time.Time) (Classification, bool) {
	if u.SevenDayStatus == "rejected" || u.Status == "rejected" && u.SevenDayUtil != nil && *u.SevenDayUtil >= 1 {
		reset, hasReset := firstTime(u.SevenDayResetAt, u.ResetAt)
		return Classification{Class: code.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(reset, hasReset, headers, now), Envelope: "claude_unified_7d"}, true
	}
	if u.FiveHourStatus == "rejected" || u.Status == "rejected" && u.FiveHourUtil != nil && *u.FiveHourUtil >= 1 {
		reset, hasReset := firstTime(u.FiveHourResetAt, u.ResetAt)
		return Classification{Class: code.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(reset, hasReset, headers, now), Envelope: "claude_unified_5h"}, true
	}
	if u.SevenDayOI == "rejected" {
		reset, hasReset := firstTime(u.ResetAt)
		return Classification{Class: code.CooldownQuota, Scope: ScopeModel, RetryAt: retryAtFrom(reset, hasReset, headers, now), Envelope: "claude_unified_7d_oi"}, true
	}
	if u.OverageStatus == "rejected" {
		reset, hasReset := firstTime(u.ResetAt)
		return Classification{Class: code.CooldownQuota, Scope: ScopeModel, RetryAt: retryAtFrom(reset, hasReset, headers, now), Envelope: "claude_unified_overage"}, true
	}
	if u.Status == "rejected" {
		reset, hasReset := firstTime(u.ResetAt)
		return Classification{Class: code.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(reset, hasReset, headers, now), Envelope: "claude_unified_quota"}, true
	}
	return Classification{}, false
}

func firstTime(candidates ...*time.Time) (time.Time, bool) {
	for _, candidate := range candidates {
		if candidate != nil {
			return *candidate, true
		}
	}
	return time.Time{}, false
}

func parseUnitFloat(raw string) *float64 {
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return nil
	}
	return &value
}

func parseUnixSeconds(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seconds <= 0 || seconds >= 253402300800 {
		return nil
	}
	t := time.Unix(seconds, 0).UTC()
	return &t
}
