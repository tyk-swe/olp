package adapter

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func classifyGLM(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		if code, message, ok := glmEnvelope(body); ok && isAccountDeactivated("", code, message) {
			return deactivatedClassification("glm_account_deactivated"), true
		}
		return classifyStandardRevocation(body, "glm_account_deactivated")
	}
	if status != 429 {
		return Classification{}, false
	}
	code, message, ok := glmEnvelope(body)
	if !ok {
		return Classification{}, false
	}
	switch code {
	case "1308", "1310", "1316", "1317", "1318", "1319", "1320", "1321":
		reset, hasReset := glmReset(code, message)
		return Classification{Class: codemode.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(reset, hasReset, headers, now), Envelope: "glm_" + code}, true
	case "1311":
		return Classification{Class: codemode.CooldownEntitlement, Scope: ScopeModel, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "glm_1311"}, true
	case "1302":
		return Classification{Class: codemode.CooldownRate, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "glm_1302"}, true
	case "1305":
		return Classification{Class: codemode.CooldownCapacity, Scope: ScopeModel, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "glm_1305"}, true
	case "1309", "1314":
		return Classification{SuppressFallback: true, Envelope: "glm_" + code}, true
	}
	return Classification{}, false
}

func glmEnvelope(body []byte) (string, string, bool) {
	document, ok := parseErrorDocument(body)
	if !ok || document.Root().Len() != 1 {
		return "", "", false
	}
	errObj, ok := document.Root().Lookup("error")
	if !ok || errObj.Kind() != oif.Object || errObj.Len() != 2 {
		return "", "", false
	}
	code, hasCode := lookupStringField(errObj, "code")
	message, hasMsg := lookupStringField(errObj, "message")
	if !hasCode || !hasMsg || code == "" || message == "" {
		return "", "", false
	}
	return code, message, true
}

func glmReset(code, message string) (time.Time, bool) {
	if code == "1308" {
		return glmReset1308(message)
	}
	prefix, suffix, ok := glmResetTemplate(code)
	if !ok {
		return time.Time{}, false
	}
	token, found := strings.CutPrefix(message, prefix)
	if !found {
		return time.Time{}, false
	}
	token, found = strings.CutSuffix(token, suffix)
	if !found {
		return time.Time{}, false
	}
	return glmTimestamp(token)
}

func glmResetTemplate(code string) (string, string, bool) {
	switch code {
	case "1310":
		return "Weekly/Monthly Limit Exhausted. Your limit will reset at ", "", true
	case "1316":
		return "Usage limit reached for the past 5 hours. Insufficient balance for extra usage. Resets at ", ".", true
	case "1317":
		return "Usage limit reached for the past 7 days. Insufficient balance for extra usage. Resets at ", ".", true
	case "1318", "1320":
		return "Usage limit reached for the past 5 hours. Extra usage is not available due to monthly spend limit. Resets at ", ".", true
	case "1319", "1321":
		return "Usage limit reached for the past 7 days. Extra usage is not available due to monthly spend limit. Resets at ", ".", true
	}
	return "", "", false
}

func glmReset1308(message string) (time.Time, bool) {
	rest, found := strings.CutPrefix(message, "Usage limit reached for ")
	if !found {
		return time.Time{}, false
	}
	middle, token, found := strings.Cut(rest, ". Your limit will reset at ")
	if !found || !glmNumberUnit(middle) {
		return time.Time{}, false
	}
	return glmTimestamp(token)
}

func glmNumberUnit(middle string) bool {
	parts := strings.Fields(middle)
	if len(parts) != 2 {
		return false
	}
	number := glmUntick(parts[0])
	unit := glmUntick(parts[1])
	if number == "" || unit == "" {
		return false
	}
	for _, r := range number {
		if r < '0' || r > '9' {
			return false
		}
	}
	for _, r := range unit {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func glmTimestamp(token string) (time.Time, bool) {
	unticked := glmUntick(token)
	if unticked == "" || strings.ContainsAny(unticked, " \t") {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, unticked)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func glmUntick(value string) string {
	if len(value) >= 2 && strings.HasPrefix(value, "`") && strings.HasSuffix(value, "`") {
		return value[1 : len(value)-1]
	}
	return value
}
