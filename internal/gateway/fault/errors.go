package fault

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

// StatusOverloaded is the HTTP status code Anthropic uses for transient
// upstream overload (overloaded_error).
const StatusOverloaded = 529

// Error is an OpenAI-shaped error returned to inference clients.
type Error struct {
	Status     int
	Type       string
	Code       string
	Message    string
	Param      *string
	RetryAfter time.Duration
	NoRetry    bool
	// Rate is the allowance of the key whose request limits refused the request,
	// as its reservation measured it, for the rate-limit headers of a 429. It is
	// zero for every other error.
	Rate limits.RateState
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// body renders the native OpenAI error envelope.
func (e *Error) body() []byte {
	kind := e.Type
	if (e.Status == http.StatusRequestTimeout || e.Status == http.StatusConflict) && (kind == "" || kind == "server_error") {
		kind = "invalid_request_error"
	}
	data, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": e.Message,
		"type":    kind,
		"param":   e.Param,
		"code":    e.Code,
	}})
	return data
}

// SurfaceStatus returns the HTTP status code emitted for this error on the
// given client surface. Upstream overload status 529 is preserved on the
// Anthropic surface and projected to HTTP 503 on all other surfaces.
func (e *Error) SurfaceStatus(surface string) int {
	if e == nil {
		return 0
	}
	if e.Status == StatusOverloaded && surface != "anthropic" {
		return http.StatusServiceUnavailable
	}
	return e.Status
}

func WriteError(w http.ResponseWriter, e *Error) { WriteSurfaceError(w, e, "openai") }
func WriteSurfaceError(w http.ResponseWriter, e *Error, surface string) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(ResponseWriteTimeout))
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if e.NoRetry {
		h.Set("X-Should-Retry", "false")
	} else {
		SetRetryAfter(h, e.RetryAfter)
	}
	if surface == "bedrock" {
		h.Set("X-Amzn-Errortype", bedrockErrorType(e))
	}
	setRateLimitHeaders(h, surface, e.Rate)
	w.WriteHeader(e.SurfaceStatus(surface))
	_, _ = w.Write(e.SurfaceBody(surface))
}

func SetRetryAfter(h http.Header, wait time.Duration) {
	if wait > 0 {
		h.Set("Retry-After", strconv.FormatInt(int64(math.Ceil(wait.Seconds())), 10))
	}
}

func InvalidRequest(code, message string, param *string) *Error {
	return &Error{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: code, Message: message, Param: param}
}

func AuthenticationError(code, message string) *Error {
	return &Error{Status: http.StatusUnauthorized, Type: "authentication_error", Code: code, Message: message}
}

func PermissionError(code, message string) *Error {
	return &Error{Status: http.StatusForbidden, Type: "permission_error", Code: code, Message: message}
}

func NotFoundError(code, message string) *Error {
	return &Error{Status: http.StatusNotFound, Type: "invalid_request_error", Code: code, Message: message}
}

func ServerError(status int, code, message string) *Error {
	return &Error{Status: status, Type: "server_error", Code: code, Message: message}
}

func ModelNotFound(model string) *Error {
	return NotFoundError("route_not_found", "The model `"+model+"` does not exist or you do not have access to it.")
}

var Overloaded = &Error{
	Status:     http.StatusServiceUnavailable,
	Type:       "server_error",
	Code:       "request_admission_overloaded",
	Message:    "The gateway is at its in-flight request limit. Retry shortly.",
	RetryAfter: time.Second,
}

// ResponsesStreamBody renders an in-band OpenAI Responses SSE ResponseErrorEvent
// payload with the given monotonic sequence_number.
func (e *Error) ResponsesStreamBody(sequenceNumber int) []byte {
	b, _ := json.Marshal(map[string]any{
		"type":            "error",
		"code":            e.Code,
		"message":         e.Message,
		"param":           e.Param,
		"sequence_number": sequenceNumber,
	})
	return b
}

// StreamBody renders an in-band SSE error payload for the given wire family.
// Committed OpenAI Responses streams use a flat ResponseErrorEvent object,
// committed Gemini Interactions streams use an Interactions ErrorEvent object,
// and unary HTTP responses and all other stream families use SurfaceBody.
func (e *Error) StreamBody(family wire.Format) []byte {
	switch family {
	case wire.Responses:
		return e.ResponsesStreamBody(0)
	case wire.GeminiInteractions:
		b, _ := json.Marshal(map[string]any{
			"event_type": "error",
			"error": map[string]any{
				"code":    e.Code,
				"message": e.Message,
			},
		})
		return b
	default:
		return e.SurfaceBody(family.Surface())
	}
}

func (e *Error) SurfaceBody(surface string) []byte {
	if surface == "anthropic" {
		kind := e.Type
		switch e.Status {
		case 404:
			kind = "not_found_error"
		case 408, 409:
			kind = "invalid_request_error"
		case 413:
			kind = "request_too_large"
		case 429:
			kind = "rate_limit_error"
		case 500, 502, 504:
			kind = "api_error"
		case 503, StatusOverloaded:
			kind = "overloaded_error"
		}
		b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": e.Message, "code": e.Code, "param": e.Param}})
		return b
	}
	if surface == "gemini" {
		httpStatus := e.SurfaceStatus(surface)
		status := "INTERNAL"
		switch httpStatus {
		case 400, 413, 415, 422:
			status = "INVALID_ARGUMENT"
		case 401:
			status = "UNAUTHENTICATED"
		case 403:
			status = "PERMISSION_DENIED"
		case 404:
			status = "NOT_FOUND"
		case 408, 504:
			status = "DEADLINE_EXCEEDED"
		case 409:
			status = "ABORTED"
		case 429:
			status = "RESOURCE_EXHAUSTED"
		case 503:
			status = "UNAVAILABLE"
		}
		detail := map[string]any{
			"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
			"reason": e.Code,
			"domain": "openllmproxy",
		}
		if e.Param != nil && *e.Param != "" {
			detail["metadata"] = map[string]string{"field": *e.Param}
		}
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": httpStatus, "message": e.Message, "status": status, "details": []any{detail}}})
		return b
	}
	if surface == "bedrock" {
		b, _ := json.Marshal(map[string]any{"message": e.Message, "code": e.Code, "param": e.Param})
		return b
	}
	return e.body()
}

func StagingError(failure *staging.Error) *Error {
	switch failure.Kind {
	case staging.TooLarge:
		return &Error{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", Code: "media_too_large", Message: failure.Message}
	case staging.Timeout:
		return &Error{Status: http.StatusRequestTimeout, Type: "invalid_request_error", Code: "multipart_parser_timeout", Message: failure.Message}
	case staging.Overloaded:
		return ServerError(http.StatusServiceUnavailable, "media_admission_overloaded", failure.Message)
	case staging.Unavailable:
		return ServerError(http.StatusServiceUnavailable, "media_spool_unavailable", failure.Message)
	default:
		return InvalidRequest("invalid_request", failure.Message, nil)
	}
}

func Request(err error) *Error {
	if guard, ok := errors.AsType[guardrails.Failure](err); ok {
		return Guardrail(guard)
	}
	if gatewayError, ok := errors.AsType[*Error](err); ok {
		return gatewayError
	}
	var contract interface {
		Incompatibility() (code, field, requirement, message string)
	}
	if errors.As(err, &contract) {
		code, field, requirement, message := contract.Incompatibility()
		var param *string
		if field != "" {
			param = &field
		}
		if code == "target_capability" && requirement == "source_control_mapping" {
			// Preserve the established ingress error for an unmapped control;
			// the planner and inspector retain its precise requirement/category.
			return InvalidRequest("unsupported_parameter", message, param)
		}
		return InvalidRequest(code, message, param)
	}
	if re, ok := errors.AsType[*wire.RequestError](err); ok {
		var param *string
		if re.Param != "" {
			param = &re.Param
		}
		return InvalidRequest(re.Code, re.Message, param)
	}
	return InvalidRequest("invalid_request", err.Error(), nil)
}

func PolicyUnavailable(code, message string) *Error {
	return &Error{Status: http.StatusUnprocessableEntity, Type: "invalid_request_error", Code: code, Message: message}
}

var bedrockExceptionByCode = map[string]string{
	"invalid_request":                "ValidationException",
	"invalid_value":                  "ValidationException",
	"invalid_input":                  "ValidationException",
	"unsupported_parameter":          "ValidationException",
	"target_capability":              "ValidationException",
	"content_filter":                 "ValidationException",
	"policy_conflict":                "ValidationException",
	"media_too_large":                "ValidationException",
	"request_exceeds_token_limit":    "ValidationException",
	"invalid_end_user":               "ValidationException",
	"caller_cost_policy_mismatch":    "ValidationException",
	"provider_credential_required":   "ValidationException",
	"provider_credential_scope":      "ValidationException",
	"priority_increase_forbidden":    "ValidationException",
	"route_not_found":                "ResourceNotFoundException",
	"not_found":                      "ResourceNotFoundException",
	"invalid_api_key":                "AccessDeniedException",
	"missing_api_key":                "AccessDeniedException",
	"authentication_failed":          "AccessDeniedException",
	"unauthorized":                   "AccessDeniedException",
	"unauthenticated":                "AccessDeniedException",
	"permission_denied":              "AccessDeniedException",
	"forbidden":                      "AccessDeniedException",
	"route_forbidden":                "AccessDeniedException",
	"end_user_blocked":               "AccessDeniedException",
	"key_revoked":                    "AccessDeniedException",
	"rate_limit_exceeded":            "ThrottlingException",
	"upstream_rate_limit":            "ThrottlingException",
	"request_admission_overloaded":   "ServiceUnavailableException",
	"supply_budget_exhausted":        "ServiceUnavailableException",
	"upstream_overloaded":            "ServiceUnavailableException",
	"upstream_unavailable":           "ServiceUnavailableException",
	"media_admission_overloaded":     "ServiceUnavailableException",
	"media_spool_unavailable":        "ServiceUnavailableException",
	"distributed_limits_unavailable": "ServiceUnavailableException",
	"cost_accounting_incomplete":     "ServiceUnavailableException",
	"gateway_timeout":                "ModelTimeoutException",
	"multipart_parser_timeout":       "ModelTimeoutException",
	"internal_error":                 "InternalServerException",
	"upstream_error":                 "InternalServerException",
	"provider_protocol_error":        "InternalServerException",
	"ambiguous_upstream_result":      "InternalServerException",
	"upstream_response_too_large":    "InternalServerException",
	"guardrail_unavailable":          "InternalServerException",
	"debit_ledger_unavailable":       "InternalServerException",
	"upstream_authentication_failed": "InternalServerException",
	"upstream_permission_denied":     "InternalServerException",
	"throttlingException":            "ThrottlingException",
	"validationException":            "ValidationException",
	"serviceUnavailableException":    "ServiceUnavailableException",
	"internalServerException":        "InternalServerException",
	"modelStreamErrorException":      "ModelStreamErrorException",
	"modelTimeoutException":          "ModelTimeoutException",
}

// IsCanonicalBedrockException reports whether code is already an AWS Smithy
// PascalCase exception name (such as ValidationException or ThrottlingException)
// rather than an internal snake_case gateway fault code.
func IsCanonicalBedrockException(code string) bool {
	if code == "" || code[0] < 'A' || code[0] > 'Z' {
		return false
	}
	hasLower := false
	for i := 1; i < len(code); i++ {
		c := code[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
		default:
			return false
		}
	}
	return hasLower
}

// bedrockErrorType maps internal gateway faults to canonical AWS Smithy
// restJson1 PascalCase X-Amzn-Errortype values while preserving upstream
// PascalCase exception names verbatim.
func bedrockErrorType(e *Error) string {
	if e == nil {
		return "InternalServerException"
	}
	if IsCanonicalBedrockException(e.Code) {
		return e.Code
	}
	if mapped, ok := bedrockExceptionByCode[e.Code]; ok {
		return mapped
	}
	switch e.Status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return "ValidationException"
	case http.StatusUnauthorized, http.StatusForbidden:
		return "AccessDeniedException"
	case http.StatusNotFound:
		return "ResourceNotFoundException"
	case http.StatusConflict:
		return "ConflictException"
	case http.StatusTooManyRequests:
		return "ThrottlingException"
	case http.StatusServiceUnavailable, StatusOverloaded:
		return "ServiceUnavailableException"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "ModelTimeoutException"
	case http.StatusInternalServerError, http.StatusBadGateway:
		return "InternalServerException"
	}
	switch e.Type {
	case "authentication_error", "permission_error":
		return "AccessDeniedException"
	case "rate_limit_error":
		return "ThrottlingException"
	case "invalid_request_error":
		return "ValidationException"
	}
	return "InternalServerException"
}
