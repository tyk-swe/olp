package requestpolicy

import (
	"errors"
	"net/http"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/gateway/fault"
)

func Refusal(err error) *codemode.Refusal {
	if refusal, ok := errors.AsType[*codemode.Refusal](err); ok {
		return refusal
	}
	return &codemode.Refusal{Status: 503, Code: "code_service_unavailable"}
}

func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	fault.WriteSurfaceError(w, Error(r, err), fault.RequestSurface(r))
}

func Error(r *http.Request, err error) *fault.Error {
	refusal := Refusal(err)
	surface, kind := fault.RequestSurface(r), "code_mode_error"
	if surface == "anthropic" {
		switch refusal.Status {
		case 400, 409, 413, 415, 422:
			kind = "invalid_request_error"
		case 401:
			kind = "authentication_error"
		case 403:
			kind = "permission_error"
		}
	}
	return &fault.Error{Status: refusal.Status, Code: refusal.Code, Type: kind, Message: codeRefusalMessage(refusal.Code), RetryAfter: refusal.RetryAfter(time.Now())}
}

func codeRefusalMessage(code string) string {
	switch code {
	case "code_account_busy":
		return "The coding account is busy. Retry the same conversation shortly."
	case "code_recovery_unsafe", "code_account_unavailable":
		return "Continue on the original account when available, or start a new conversation with full context and no response references, reasoning signatures or socket state"
	case "code_parent_unresolved":
		return "Establish the parent conversation first, or start a new conversation with full context and no response reference"
	case "code_connection_model_required":
		return "Set X-OLP-Code-Model to a route model before connecting. If Retry-After is present, at least one model-hinted connection may be available after that delay"
	case "code_response_account_conflict":
		return "Continue on the account that produced the response, or start a new conversation with full context and no response reference"
	case "code_thread_not_found":
		return "No thread with that identity exists for this key on this route"
	case "code_translation_unsupported_semantics":
		return "This route supports text, tools and explicit reasoning effort. Use a native Messages account for required semantics this route cannot represent."
	case "code_output_limit_unavailable":
		return "Configure the selected model's maximum output tokens on the provider connection and republish this code route to use token rate limits."
	}
	return code
}
