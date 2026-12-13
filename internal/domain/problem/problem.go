package problem

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Problem struct {
	Status              int
	Code, Detail, Field string
}

func (p *Problem) Error() string { return p.Code }

func Fail(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

func Invalid(field, detail string) error {
	return &Problem{Status: 422, Code: "validation_failed", Detail: detail, Field: field}
}

func Forbidden() error {
	return Fail(403, "permission_denied", "The current role cannot perform this operation.")
}

var NotFound = Fail(404, "not_found", "The resource was not found.")

func ValidateText(field, value string, limit int) error {
	if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > limit {
		return Invalid(field, "Use 1–"+strconv.Itoa(limit)+" characters.")
	}
	return nil
}

// FromContract reports an obligation a strict route's target cannot meet as a
// 422, or returns nil when err is not such an obligation.
func FromContract(err error) *Problem {
	var incompatible interface {
		Incompatibility() (code, field, requirement, message string)
	}
	if !errors.As(err, &incompatible) {
		return nil
	}
	code, _, requirement, message := incompatible.Incompatibility()
	switch requirement {
	case "explicit_profile":
		message += " Declare the route transformed to use a provider without a profile."
	case "strict_profile":
		message += " Declare the route transformed to use this profile."
	case "operation_contract", "native_media_contract", "native_batch_contract", "native_realtime_contract":
		message += " Declare the route transformed to translate for this target."
	}
	return &Problem{Status: 422, Code: code, Detail: message}
}

type ErrorKind string

const (
	Client    ErrorKind = "client"
	Auth      ErrorKind = "auth"
	Limit     ErrorKind = "limit"
	Budget    ErrorKind = "budget"
	Guardrail ErrorKind = "guardrail"
	Upstream  ErrorKind = "upstream"
	Timeout   ErrorKind = "timeout"
	Cancelled ErrorKind = "cancelled"
	Internal  ErrorKind = "internal"
)

func Kind(code string) ErrorKind {
	switch code {
	case "client_cancelled", "client_delivery_failed":
		return Cancelled
	case "gateway_timeout", "request_timeout", "multipart_parser_timeout", "realtime_session_expired":
		return Timeout
	case "api_key_paused", "end_user_blocked", "invalid_api_key", "ip_not_allowed", "key_revoked",
		"missing_authorization", "origin_forbidden", "permission_denied", "provider_state_forbidden",
		"route_forbidden", "provider_credential_scope", "priority_increase_forbidden", "toolset_not_permitted":
		return Auth
	case "media_admission_overloaded", "rate_limit_exceeded", "request_admission_overloaded",
		"request_exceeds_token_limit", "task_limit_exceeded", "tool_call_limit", "tool_iteration_limit":
		return Limit
	case "budget_exhausted", "cost_limit_exceeded", "run_cost_limit", "run_cost_unbounded",
		"supply_budget_exhausted", "unbounded_work_budget":
		return Budget
	case "guardrail_blocked", "guardrail_surface_unavailable", "guardrail_unavailable",
		"guardrails_unavailable", "policy_conflict":
		return Guardrail
	case "ambiguous_upstream_result", "content_filter", "duplex_incomplete", "duplex_provider_error",
		"fidelity_protocol_violation", "interaction_incomplete", "live_incomplete", "live_provider_error",
		"passthrough_redirect_refused", "provider_protocol_error", "provider_resource_unavailable",
		"realtime_incomplete", "response_incomplete", "response_stream_incomplete", "upstream_authentication_failed",
		"upstream_error", "upstream_outcome_unknown", "upstream_permission_denied", "upstream_rate_limit",
		"upstream_rejected", "upstream_response_failed", "upstream_response_too_large", "upstream_unavailable":
		return Upstream
	case "caller_cost_policy_mismatch", "end_user_source_required", "idempotency_conflict", "interaction_not_found",
		"invalid_attribution", "invalid_cache_control", "invalid_cursor", "invalid_duplex_frame", "invalid_duplex_setup",
		"invalid_end_user", "invalid_idempotency_key", "invalid_interaction_request", "invalid_json",
		"invalid_live_frame", "invalid_live_setup", "invalid_model", "invalid_parameter", "invalid_previous_interaction_id",
		"invalid_previous_response_id", "invalid_prompt", "invalid_request", "invalid_resource_reference",
		"invalid_run_limits", "invalid_submission_identity", "invalid_tool_arguments", "invalid_tool_call",
		"invalid_toolsets", "invalid_value", "media_too_large", "method_not_allowed", "missing_required_parameter",
		"not_found", "passthrough_path_refused", "passthrough_query_refused", "passthrough_websocket_refused",
		"provider_credential_required", "request_too_large", "resource_affinity", "route_not_found", "state_carrier",
		"storage_scope", "target_capability", "tool_approval_invalid", "tool_approval_required", "tool_execution_strict_route",
		"tool_execution_unsupported", "unsupported_content_encoding", "unsupported_field", "unsupported_invoke_model",
		"unsupported_media_type", "unsupported_parameter", "unsupported_retrieval_control", "unsupported_session_field",
		"unsupported_session_type", "unsupported_stateful_reference", "validation_failed", "video_not_found",
		"websocket_upgrade_required":
		return Client
	default:
		return Internal
	}
}
