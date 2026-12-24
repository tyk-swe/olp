package fault

import (
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/guardrails"
)

func Guardrail(err error) *Error {
	if err == nil {
		return nil
	}
	if existing, ok := errors.AsType[*Error](err); ok {
		return existing
	}
	if failure, ok := errors.AsType[guardrails.Failure](err); ok {
		return &Error{Status: guardrailStatus(failure), Type: "invalid_request_error", Code: string(failure), Message: "The request could not satisfy the configured guardrails."}
	}
	return ServerError(500, "guardrail_unavailable", "The guardrail could not be evaluated.")
}

func guardrailStatus(failure guardrails.Failure) int {
	if failure == guardrails.ErrSurface {
		return http.StatusUnprocessableEntity
	}
	return http.StatusBadRequest
}
