package cloak

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
)

func unwrapZhipuEnvelope(status int, body []byte) (int, []byte, bool) {
	if status < 200 || status >= 300 || len(body) == 0 || len(body) > 64<<10 {
		return status, body, false
	}
	var env struct {
		Success *bool           `json:"success"`
		Code    json.RawMessage `json:"code"`
		Msg     string          `json:"msg"`
	}
	if json.Unmarshal(body, &env) != nil || env.Success == nil || *env.Success {
		return status, body, false
	}
	code := parseZhipuCode(env.Code)
	msg := strings.TrimSpace(env.Msg)
	if code == 0 && msg == "" {
		return status, body, false
	}
	if msg == "" {
		msg = "request failed"
	}
	errObj := map[string]any{"message": msg}
	if code != 0 {
		errObj["code"] = strconv.Itoa(code)
	}
	out, err := marshalNoEscape(map[string]any{"error": errObj})
	if err != nil {
		return status, body, false
	}
	return zhipuCodeToHTTPStatus(code), out, true
}

func parseZhipuCode(raw json.RawMessage) int {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		code, _ := strconv.Atoi(n.String())
		return code
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		code, _ := strconv.Atoi(strings.TrimSpace(s))
		return code
	}
	return 0
}

func zhipuCodeToHTTPStatus(code int) int {
	switch {
	case code >= 1000 && code <= 1005:
		return http.StatusUnauthorized
	case code == 1113, code >= 1302 && code <= 1399:
		return http.StatusTooManyRequests
	case code == 1220:
		return http.StatusForbidden
	case code >= 1210 && code <= 1229, code == 1261, code == 1301:
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

type zhipuEnvelopeUncloaker struct{}

func (zhipuEnvelopeUncloaker) UncloakUnary(status int, body []byte) (int, []byte, error) {
	newStatus, newBody, _ := unwrapZhipuEnvelope(status, body)
	return newStatus, newBody, nil
}

func (zhipuEnvelopeUncloaker) UncloakSSEFrame(frame sse.RawFrame) ([]byte, error) {
	return frame.Bytes, nil
}

func (zhipuEnvelopeUncloaker) UncloakSSEData(data []byte) ([]byte, error) {
	return data, nil
}

// NativeResponse retains provider error semantics independently of request shaping.
func NativeResponse(adapter code.Adapter) ResponseUncloaker {
	if adapter == code.AdapterZAICoding {
		return zhipuEnvelopeUncloaker{}
	}
	return nil
}
