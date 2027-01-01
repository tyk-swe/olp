package adapter

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"net/http"
	"strings"
	"time"
)

const qwenQuotaEnvelope = "qwen_insufficient_quota"

const (
	qwenRateEnvelope        = "qwen_requests_rate_limit_exceeded"
	qwenConcurrencyEnvelope = "qwen_allocated_quota_busy"
	qwenQuotaMessage        = "Your token-plan quota has been exhausted."
	qwenRateCode            = "Throttling.RateQuota"
	qwenRatePrefix          = "Requests rate limit exceeded"
	qwenAllocatedPrefix     = "Allocated quota exceeded"
	qwenConcurrencyBackoff  = 2 * time.Second
)

func classifyQwen(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		if code, message, ok := qwenEnvelope(body); ok && isAccountDeactivated("", code, message) {
			return deactivatedClassification("qwen_account_deactivated"), true
		}
		return classifyStandardRevocation(body, "qwen_account_deactivated")
	}
	if status != 429 {
		return Classification{}, false
	}
	code, message, ok := qwenEnvelope(body)
	if !ok {
		return Classification{}, false
	}
	if code == "insufficient_quota" && message == qwenQuotaMessage {
		return Classification{Class: codemode.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: qwenQuotaEnvelope}, true
	}
	if code == qwenRateCode && strings.HasPrefix(message, qwenRatePrefix) {
		return Classification{Class: codemode.CooldownRate, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: qwenRateEnvelope}, true
	}
	if (code == "Throttling.AllocationQuota" || code == "insufficient_quota") && strings.HasPrefix(message, qwenAllocatedPrefix) {
		return Classification{Class: codemode.CooldownConcurrency, Scope: ScopeCredential, RetryAt: retryAtWithDefault(time.Time{}, false, headers, now, qwenConcurrencyBackoff), Envelope: qwenConcurrencyEnvelope, RetryInPlace: true}, true
	}
	return Classification{}, false
}

func WithCycleReset(classification Classification, cycleAnchor *string, now time.Time) Classification {
	adjusted := classification
	adjusted.RetryAt = cycleResetAt(classification.Envelope, classification.RetryAt, cycleAnchor, now)
	return adjusted
}

func RejectionWithCycleReset(rejection Rejection, cycleAnchor *string, now time.Time) Rejection {
	adjusted := rejection
	adjusted.RetryAt = cycleResetAt(rejection.Envelope, rejection.RetryAt, cycleAnchor, now)
	return adjusted
}

func cycleResetAt(envelope string, retryAt time.Time, cycleAnchor *string, now time.Time) time.Time {
	if envelope != qwenQuotaEnvelope || cycleAnchor == nil {
		return retryAt
	}
	reset, ok := codemode.NextMonthlyReset(*cycleAnchor, now)
	if !ok || !reset.After(retryAt) {
		return retryAt
	}
	return reset
}

func qwenEnvelope(body []byte) (string, string, bool) {
	document, ok := parseErrorDocument(body)
	if !ok {
		return "", "", false
	}
	code, message, messageOK := qwenCodeMessage(document)
	if !messageOK || message == "" {
		return "", "", false
	}
	return code, message, true
}

func qwenCodeMessage(document oif.Document) (string, string, bool) {
	message, messageOK := lookupText(document, "/error/message")
	if messageOK {
		code, _ := lookupText(document, "/error/code")
		return code, message, true
	}
	code, _ := lookupText(document, "/code")
	topMessage, topOK := lookupText(document, "/message")
	return code, topMessage, topOK
}
