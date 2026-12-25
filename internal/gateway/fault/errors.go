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
	data, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": e.Message,
		"type":    e.Type,
		"param":   e.Param,
		"code":    e.Code,
	}})
	return data
}

func WriteError(w http.ResponseWriter, e *Error) { WriteSurfaceError(w, e, "openai") }
func WriteSurfaceError(w http.ResponseWriter, e *Error, surface string) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(ResponseWriteTimeout))
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if e.NoRetry {
		h.Set("X-Should-Retry", "false")
	}
	if surface == "bedrock" {
		h.Set("X-Amzn-Errortype", e.Code)
	}
	SetRetryAfter(h, e.RetryAfter)
	setRateLimitHeaders(h, surface, e.Rate)
	w.WriteHeader(e.Status)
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
// while unary HTTP responses and all other stream families use SurfaceBody.
func (e *Error) StreamBody(family wire.Format) []byte {
	if family == wire.Responses {
		return e.ResponsesStreamBody(0)
	}
	return e.SurfaceBody(family.Surface())
}

func (e *Error) SurfaceBody(surface string) []byte {
	if surface == "anthropic" {
		kind := e.Type
		switch e.Status {
		case 404:
			kind = "not_found_error"
		case 413:
			kind = "request_too_large"
		case 429:
			kind = "rate_limit_error"
		case 500, 502, 504:
			kind = "api_error"
		case 503:
			kind = "overloaded_error"
		}
		b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": e.Message, "code": e.Code, "param": e.Param}})
		return b
	}
	if surface == "gemini" {
		status := "INTERNAL"
		switch e.Status {
		case 400, 413, 415, 422:
			status = "INVALID_ARGUMENT"
		case 401:
			status = "UNAUTHENTICATED"
		case 403:
			status = "PERMISSION_DENIED"
		case 404:
			status = "NOT_FOUND"
		case 429:
			status = "RESOURCE_EXHAUSTED"
		case 503:
			status = "UNAVAILABLE"
		case 504:
			status = "DEADLINE_EXCEEDED"
		}
		detail := map[string]any{
			"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
			"reason": e.Code,
			"domain": "openllmproxy",
		}
		if e.Param != nil && *e.Param != "" {
			detail["metadata"] = map[string]string{"field": *e.Param}
		}
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": e.Status, "message": e.Message, "status": status, "details": []any{detail}}})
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
