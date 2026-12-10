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
	var existing *Error
	if errors.As(err, &existing) {
		return existing
	}
	var failure guardrails.Failure
	if errors.As(err, &failure) {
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
