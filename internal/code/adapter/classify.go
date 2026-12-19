package adapter

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type CooldownScope string

const (
	ScopeCredential CooldownScope = "credential"
	ScopeModel      CooldownScope = "model"
)

type Classification struct {
	Class                codemode.CooldownClass
	Scope                CooldownScope
	RetryAt              time.Time
	Envelope             string
	NotExecuted          bool
	SuppressFallback     bool
	EvictEdgePool        bool
	DeactivateCredential bool
	RetryInPlace         bool
}

func (v Vendor) Classify(endpoint Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if IsRunner(v.Adapter) {
		return Classification{}, false
	}
	if edge, ok := classifyEdge(endpoint.Observation == ObserveCodex, status, body, headers, now); ok {
		return edge, true
	}
	if v.classify == nil {
		return Classification{}, false
	}
	return v.classify(endpoint, status, body, headers, now)
}

func classifyCodex(endpoint Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if endpoint.Observation != ObserveCodex {
		return Classification{}, false
	}
	document, typeName, code, single, hasDoc := rejectionDocument(body)
	errType, errCode, message := typeName, code, ""
	if hasDoc {
		errType, errCode, message = codexErrorFields(document, typeName, code)
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		if hasDoc && isCodexAccountDeactivated(errType, errCode, message) {
			return Classification{
				Class:                codemode.CooldownEntitlement,
				Scope:                ScopeCredential,
				Envelope:             "codex_account_deactivated",
				DeactivateCredential: true,
				SuppressFallback:     true,
			}, true
		}
		if status == http.StatusForbidden && hasDoc && isCodexEntitlementRefused(errType, errCode) {
			return Classification{
				Class:    codemode.CooldownEntitlement,
				Scope:    ScopeCredential,
				RetryAt:  retryAtWithDefault(time.Time{}, false, headers, now, 30*time.Minute),
				Envelope: "codex_entitlement_refused",
			}, true
		}
		return Classification{}, false
	case http.StatusTooManyRequests:
		if hasDoc {
			if slices.Contains([]string{"usage_limit_reached", "usage_limit_exceeded", "quota_exceeded", "insufficient_quota"}, errType) ||
				slices.Contains([]string{"usage_limit_reached", "usage_limit_exceeded", "quota_exceeded", "insufficient_quota"}, errCode) {
				notExecuted := false
				if single {
					outcome := (upstream.Classifier{AtMostOnce: true}).Classify(upstream.Evidence{Reached: true, Status: status, Error: &wire.UpstreamError{Type: typeName, Code: code}})
					notExecuted = outcome.Acceptance == upstream.Terminal && outcome.Class == upstream.RateLimit
				}
				envelope := "codex_quota_exceeded"
				if errType == "usage_limit_reached" || errCode == "usage_limit_reached" {
					envelope = "codex_usage_limit_reached"
				}
				return Classification{Class: codemode.CooldownQuota, Scope: ScopeCredential, RetryAt: rejectionRetryAt(document, headers, now), Envelope: envelope, NotExecuted: notExecuted}, true
			}
			if slices.Contains([]string{"turn_rate_limit_exceeded", "model_at_capacity", "model_is_at_capacity"}, errType) ||
				slices.Contains([]string{"turn_rate_limit_exceeded", "model_at_capacity", "model_is_at_capacity"}, errCode) {
				envelope := "codex_model_at_capacity"
				if errType == "turn_rate_limit_exceeded" || errCode == "turn_rate_limit_exceeded" {
					envelope = "codex_turn_rate_limit_exceeded"
				}
				return Classification{Class: codemode.CooldownCapacity, Scope: ScopeModel, RetryAt: rejectionRetryAt(document, headers, now), Envelope: envelope}, true
			}
			if slices.Contains([]string{"concurrency_limit_exceeded", "too_many_concurrent_requests"}, errType) ||
				slices.Contains([]string{"concurrency_limit_exceeded", "too_many_concurrent_requests"}, errCode) {
				return Classification{Class: codemode.CooldownConcurrency, Scope: ScopeCredential, RetryAt: rejectionRetryAt(document, headers, now), Envelope: "codex_concurrency_limit_exceeded"}, true
			}
			if slices.Contains([]string{"rate_limit_exceeded", "too_many_requests", "requests_limit_exceeded"}, errType) ||
				slices.Contains([]string{"rate_limit_exceeded", "too_many_requests", "requests_limit_exceeded"}, errCode) {
				return Classification{Class: codemode.CooldownRate, Scope: ScopeCredential, EvictEdgePool: true, RetryAt: rejectionRetryAt(document, headers, now), Envelope: "codex_rate_limit_exceeded"}, true
			}
		}
		if reset, exhausted := codexHeaderResetAt(headers, now); exhausted {
			return Classification{
				Class:    codemode.CooldownQuota,
				Scope:    ScopeCredential,
				RetryAt:  retryAtFrom(reset, !reset.IsZero(), headers, now),
				Envelope: "codex_usage_limit_reached",
			}, true
		}
		return Classification{}, false
	case http.StatusServiceUnavailable, 529:
		if hasDoc && (slices.Contains([]string{"server_overloaded", "overloaded", "service_unavailable"}, errType) ||
			slices.Contains([]string{"server_overloaded", "overloaded", "service_unavailable"}, errCode)) {
			return Classification{
				Class:    codemode.CooldownCapacity,
				Scope:    ScopeModel,
				RetryAt:  retryAtWithDefault(time.Time{}, false, headers, now, 30*time.Second),
				Envelope: "codex_overloaded",
			}, true
		}
		return Classification{}, false
	default:
		return Classification{}, false
	}
}

func codexErrorFields(document oif.Document, typeName, code string) (errType, errCode, message string) {
	errType = strings.ToLower(strings.TrimSpace(typeName))
	errCode = strings.ToLower(strings.TrimSpace(code))
	if errType == "" {
		if v, ok := lookupText(document, "/detail/type"); ok {
			errType = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if errCode == "" {
		if v, ok := lookupText(document, "/detail/code"); ok {
			errCode = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if msg, ok := lookupText(document, "/error/message"); ok {
		message = msg
	} else if msg, ok := lookupText(document, "/detail/message"); ok {
		message = msg
	} else if msg, ok := lookupText(document, "/detail"); ok {
		message = msg
	}
	return errType, errCode, message
}

func isCodexAccountDeactivated(errType, errCode, message string) bool {
	deactivated := []string{
		"account_deactivated", "account_suspended", "account_banned",
		"user_deactivated", "deactivated_workspace", "workspace_deactivated",
		"org_deactivated", "account_not_found",
	}
	if slices.Contains(deactivated, errType) || slices.Contains(deactivated, errCode) {
		return true
	}
	lower := strings.ToLower(message)
	return strings.Contains(lower, "account has been deactivated") ||
		strings.Contains(lower, "account is deactivated") ||
		strings.Contains(lower, "account suspended") ||
		strings.Contains(lower, "account has been suspended")
}

func isCodexEntitlementRefused(errType, errCode string) bool {
	entitlement := []string{
		"subscription_required", "usage_not_included", "plan_not_eligible",
		"insufficient_permissions", "free_tier_not_supported", "codex_not_available",
	}
	return slices.Contains(entitlement, errType) || slices.Contains(entitlement, errCode)
}

func codexHeaderResetAt(headers http.Header, now time.Time) (time.Time, bool) {
	if headers == nil {
		return time.Time{}, false
	}
	var latest time.Time
	exhausted := false
	for _, window := range []string{"primary", "secondary"} {
		usedRaw := headerValue(headers, "X-Codex-"+window+"-Used-Percent")
		if usedRaw == "" {
			continue
		}
		used, err := strconv.ParseFloat(usedRaw, 64)
		if err != nil || used < 100 {
			continue
		}
		exhausted = true
		if resetRaw := headerValue(headers, "X-Codex-"+window+"-Reset-At"); resetRaw != "" {
			if seconds, err := strconv.ParseInt(resetRaw, 10, 64); err == nil && time.Unix(seconds, 0).After(now) {
				t := time.Unix(seconds, 0).UTC()
				if t.After(latest) {
					latest = t
				}
				continue
			}
		}
		if afterRaw := headerValue(headers, "X-Codex-"+window+"-Reset-After-Seconds"); afterRaw != "" {
			if seconds, err := strconv.ParseInt(afterRaw, 10, 32); err == nil && seconds >= 0 {
				t := now.Add(time.Duration(seconds) * time.Second).UTC()
				if t.After(latest) {
					latest = t
				}
			}
		}
	}
	return latest, exhausted
}

func retryAtFrom(reset time.Time, hasReset bool, headers http.Header, now time.Time) time.Time {
	return retryAtWithDefault(reset, hasReset, headers, now, time.Minute)
}

func retryAtWithDefault(reset time.Time, hasReset bool, headers http.Header, now time.Time, fallback time.Duration) time.Time {
	if hasReset && reset.After(now) {
		return reset
	}
	if values := headers.Values("Retry-After"); len(values) == 1 {
		if delay, valid := upstream.ParseRetryAfter(values[0], now); valid {
			return now.Add(delay)
		}
	}
	return now.Add(fallback)
}

func parseErrorDocument(body []byte) (oif.Document, bool) {
	document, err := oif.ParseJSON(body, oif.Limits{MaxBytes: 64 << 10})
	if err != nil || document.Root().Kind() != oif.Object {
		return oif.Document{}, false
	}
	return document, true
}

func lookupText(document oif.Document, pointer string) (string, bool) {
	value, found := document.Lookup(pointer)
	if !found {
		return "", false
	}
	return value.Text()
}

func lookupStringField(obj oif.Value, key string) (string, bool) {
	v, ok := obj.Lookup(key)
	if !ok {
		return "", false
	}
	return v.Text()
}

func headerValue(headers http.Header, name string) string {
	for key, values := range headers {
		if strings.EqualFold(key, name) && len(values) == 1 {
			return strings.TrimSpace(values[0])
		}
	}
	return ""
}

func rejectionDocument(body []byte) (oif.Document, string, string, bool, bool) {
	document, ok := parseErrorDocument(body)
	if !ok {
		return oif.Document{}, "", "", false, false
	}
	typeName, _ := lookupText(document, "/error/type")
	code, _ := lookupText(document, "/error/code")
	if code == "" {
		code, _ = lookupText(document, "/code")
	}
	return document, typeName, code, len(document.Root().Members()) == 1, true
}

func rejectionRetryAt(document oif.Document, headers http.Header, now time.Time) time.Time {
	candidates := []time.Time{}
	if values := headers.Values("Retry-After"); len(values) == 1 {
		if delay, valid := upstream.ParseRetryAfter(values[0], now); valid {
			candidates = append(candidates, now.Add(delay))
		}
	}
	for _, pointer := range []string{"/error/resets_at", "/detail/resets_at"} {
		reset, _ := document.Lookup(pointer)
		if seconds, err := strconv.ParseInt(reset.Raw(), 10, 64); err == nil && time.Unix(seconds, 0).After(now) {
			candidates = append(candidates, time.Unix(seconds, 0).UTC())
		}
	}
	for _, pointer := range []string{"/error/resets_in_seconds", "/detail/resets_in_seconds"} {
		delay, _ := document.Lookup(pointer)
		if seconds, err := strconv.ParseInt(delay.Raw(), 10, 32); err == nil && seconds >= 0 {
			candidates = append(candidates, now.Add(time.Duration(seconds)*time.Second))
		}
	}
	if headerReset, exhausted := codexHeaderResetAt(headers, now); exhausted && !headerReset.IsZero() {
		candidates = append(candidates, headerReset)
	}
	if len(candidates) == 0 {
		return now.Add(time.Minute)
	}
	return slices.MaxFunc(append(candidates, now), time.Time.Compare)
}
