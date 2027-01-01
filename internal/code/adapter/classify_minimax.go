package adapter

import (
	codemode "github.com/tyk-swe/olp/internal/code"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func classifyMiniMax(_ Endpoint, status int, body []byte, headers http.Header, now time.Time) (Classification, bool) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		if classifyMiniMaxRevocation(body) {
			return deactivatedClassification("minimax_account_deactivated"), true
		}
		return classifyStandardRevocation(body, "minimax_account_deactivated")
	}
	if status != 429 {
		return Classification{}, false
	}
	code, ok := minimaxBusinessCode(body)
	if !ok {
		return Classification{}, false
	}
	switch code {
	case "2056", "2067":
		return Classification{Class: codemode.CooldownQuota, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "minimax_" + code}, true
	case "2061":
		return Classification{Class: codemode.CooldownEntitlement, Scope: ScopeModel, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "minimax_2061"}, true
	case "2062", "1002", "1039":
		return Classification{Class: codemode.CooldownRate, Scope: ScopeCredential, RetryAt: retryAtFrom(time.Time{}, false, headers, now), Envelope: "minimax_" + code}, true
	}
	return Classification{}, false
}

func classifyMiniMaxRevocation(body []byte) bool {
	document, ok := parseErrorDocument(body)
	if !ok {
		return false
	}
	root := document.Root()
	if baseResp, ok := root.Lookup("base_resp"); ok && baseResp.Kind() == oif.Object {
		msg, _ := lookupStringField(baseResp, "status_msg")
		var codeStr string
		if codeVal, ok := baseResp.Lookup("status_code"); ok {
			if n, ok := minimaxNumber(codeVal); ok {
				codeStr = strconv.FormatInt(n, 10)
			} else if s, ok := codeVal.Text(); ok {
				codeStr = s
			}
		}
		if isAccountDeactivated("", codeStr, msg) {
			return true
		}
	}
	if failure, ok := root.Lookup("error"); ok && failure.Kind() == oif.Object {
		typeName, _ := lookupStringField(failure, "type")
		msg, _ := lookupStringField(failure, "message")
		var codeStr string
		if codeVal, ok := failure.Lookup("code"); ok {
			if n, ok := minimaxNumber(codeVal); ok {
				codeStr = strconv.FormatInt(n, 10)
			} else if s, ok := codeVal.Text(); ok {
				codeStr = s
			}
		}
		if isAccountDeactivated(typeName, codeStr, msg) {
			return true
		}
	}
	return false
}

func minimaxBusinessCode(body []byte) (string, bool) {
	document, ok := parseErrorDocument(body)
	if !ok {
		return "", false
	}
	if code, ok := minimaxDeclaredCode(document.Root()); ok {
		return code, true
	}
	return minimaxEnvelope(document.Root())
}

func minimaxDeclaredCode(root oif.Value) (string, bool) {
	if baseResp, ok := root.Lookup("base_resp"); ok {
		if code, ok := minimaxBaseRespCode(baseResp); ok && code != 0 {
			return strconv.FormatInt(code, 10), true
		}
	}
	if failure, ok := root.Lookup("error"); ok {
		if code, ok := minimaxErrorCode(failure); ok && code != 0 {
			return strconv.FormatInt(code, 10), true
		}
	}
	return "", false
}

func minimaxBaseRespCode(value oif.Value) (int64, bool) {
	if value.Kind() != oif.Object {
		return 0, false
	}
	if msg, ok := value.Lookup("status_msg"); ok && msg.Kind() != oif.String {
		return 0, false
	}
	codeVal, ok := value.Lookup("status_code")
	if !ok {
		return 0, false
	}
	return minimaxNumber(codeVal)
}

func minimaxErrorCode(value oif.Value) (int64, bool) {
	if value.Kind() != oif.Object {
		return 0, false
	}
	for _, strField := range []string{"message", "type"} {
		if v, ok := value.Lookup(strField); ok && v.Kind() != oif.String {
			return 0, false
		}
	}
	if v, ok := value.Lookup("http_code"); ok && v.Kind() != oif.String && v.Kind() != oif.Number {
		return 0, false
	}
	codeVal, ok := value.Lookup("code")
	if !ok {
		return 0, false
	}
	return minimaxNumber(codeVal)
}

func minimaxNumber(value oif.Value) (int64, bool) {
	if value.Kind() != oif.Number {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(value.Raw(), 64)
	if err != nil || parsed != math.Trunc(parsed) || parsed < -9223372036854775808 || parsed >= 9223372036854775808 {
		return 0, false
	}
	return int64(parsed), true
}

func minimaxEnvelope(root oif.Value) (string, bool) {
	if root.Len() != 3 {
		return "", false
	}
	if typ, ok := lookupStringField(root, "type"); !ok || typ != "error" {
		return "", false
	}
	if _, ok := lookupStringField(root, "request_id"); !ok {
		return "", false
	}
	failure, ok := root.Lookup("error")
	if !ok || failure.Kind() != oif.Object || failure.Len() != 3 {
		return "", false
	}
	typeName, okType := lookupStringField(failure, "type")
	message, okMsg := lookupStringField(failure, "message")
	httpCode, okHTTP := lookupStringField(failure, "http_code")
	if !okType || !okMsg || !okHTTP || typeName == "" || httpCode != "429" {
		return "", false
	}
	return minimaxCode(message)
}

func minimaxCode(message string) (string, bool) {
	open := strings.LastIndex(message, " (")
	if open <= 0 || !strings.HasSuffix(message, ")") {
		return "", false
	}
	code := message[open+2 : len(message)-1]
	if code == "" {
		return "", false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return code, true
}
