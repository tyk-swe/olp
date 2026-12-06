use std::borrow::Cow;
use std::fmt;

use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Problem {
    pub status: u16,
    pub code: Cow<'static, str>,
    pub detail: Cow<'static, str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub field: Option<Cow<'static, str>>,
}

impl fmt::Display for Problem {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.code)
    }
}

impl std::error::Error for Problem {}

impl Problem {
    pub fn fail(
        status: u16,
        code: impl Into<Cow<'static, str>>,
        detail: impl Into<Cow<'static, str>>,
    ) -> Self {
        Self {
            status,
            code: code.into(),
            detail: detail.into(),
            field: None,
        }
    }

    pub fn invalid(
        field: impl Into<Cow<'static, str>>,
        detail: impl Into<Cow<'static, str>>,
    ) -> Self {
        Self {
            status: 422,
            code: Cow::Borrowed("validation_failed"),
            detail: detail.into(),
            field: Some(field.into()),
        }
    }

    pub fn forbidden() -> Self {
        Self::fail(
            403,
            "permission_denied",
            "The current role cannot perform this operation.",
        )
    }

    pub fn not_found() -> Self {
        Self::fail(404, "not_found", "The resource was not found.")
    }

    pub fn from_contract(incompatibility: &dyn ContractIncompatibility) -> Self {
        let (code, _field, requirement, message) = incompatibility.incompatibility();
        let suffix = match requirement {
            "explicit_profile" => {
                " Declare the route transformed to use a provider without a profile."
            }
            "strict_profile" => " Declare the route transformed to use this profile.",
            "operation_contract"
            | "native_media_contract"
            | "native_batch_contract"
            | "native_realtime_contract" => {
                " Declare the route transformed to translate for this target."
            }
            _ => "",
        };
        let detail = if suffix.is_empty() {
            message
        } else {
            format!("{message}{suffix}")
        };
        Self::fail(422, code, detail)
    }
}

pub trait ContractIncompatibility {
    fn incompatibility(&self) -> (String, String, &'static str, String);
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ErrorKind {
    Client,
    Auth,
    Limit,
    Budget,
    Guardrail,
    Upstream,
    Timeout,
    Cancelled,
    Internal,
}

impl ErrorKind {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Client => "client",
            Self::Auth => "auth",
            Self::Limit => "limit",
            Self::Budget => "budget",
            Self::Guardrail => "guardrail",
            Self::Upstream => "upstream",
            Self::Timeout => "timeout",
            Self::Cancelled => "cancelled",
            Self::Internal => "internal",
        }
    }

    pub fn for_code(code: &str) -> Self {
        match code {
            "client_cancelled" | "client_delivery_failed" => Self::Cancelled,
            "gateway_timeout"
            | "request_timeout"
            | "multipart_parser_timeout"
            | "realtime_session_expired" => Self::Timeout,
            "api_key_paused"
            | "end_user_blocked"
            | "invalid_api_key"
            | "ip_not_allowed"
            | "key_revoked"
            | "missing_authorization"
            | "origin_forbidden"
            | "permission_denied"
            | "provider_state_forbidden"
            | "route_forbidden"
            | "provider_credential_scope"
            | "priority_increase_forbidden"
            | "toolset_not_permitted" => Self::Auth,
            "media_admission_overloaded"
            | "rate_limit_exceeded"
            | "request_admission_overloaded"
            | "request_exceeds_token_limit"
            | "task_limit_exceeded"
            | "tool_call_limit"
            | "tool_iteration_limit" => Self::Limit,
            "budget_exhausted"
            | "cost_limit_exceeded"
            | "run_cost_limit"
            | "run_cost_unbounded"
            | "supply_budget_exhausted"
            | "unbounded_work_budget" => Self::Budget,
            "guardrail_blocked"
            | "guardrail_surface_unavailable"
            | "guardrail_unavailable"
            | "guardrails_unavailable"
            | "policy_conflict" => Self::Guardrail,
            "ambiguous_upstream_result"
            | "content_filter"
            | "duplex_incomplete"
            | "duplex_provider_error"
            | "fidelity_protocol_violation"
            | "interaction_incomplete"
            | "live_incomplete"
            | "live_provider_error"
            | "passthrough_redirect_refused"
            | "provider_protocol_error"
            | "provider_resource_unavailable"
            | "realtime_incomplete"
            | "response_incomplete"
            | "response_stream_incomplete"
            | "upstream_authentication_failed"
            | "upstream_error"
            | "upstream_outcome_unknown"
            | "upstream_permission_denied"
            | "upstream_rate_limit"
            | "upstream_rejected"
            | "upstream_response_failed"
            | "upstream_response_too_large"
            | "upstream_unavailable" => Self::Upstream,
            c if is_client_error_code(c) => Self::Client,
            _ => Self::Internal,
        }
    }
}

fn is_client_error_code(code: &str) -> bool {
    matches!(
        code,
        "caller_cost_policy_mismatch"
            | "end_user_source_required"
            | "idempotency_conflict"
            | "interaction_not_found"
            | "invalid_attribution"
            | "invalid_cache_control"
            | "invalid_cursor"
            | "invalid_duplex_frame"
            | "invalid_duplex_setup"
            | "invalid_end_user"
            | "invalid_idempotency_key"
            | "invalid_interaction_request"
            | "invalid_json"
            | "invalid_live_frame"
            | "invalid_live_setup"
            | "invalid_model"
            | "invalid_parameter"
            | "invalid_previous_interaction_id"
            | "invalid_previous_response_id"
            | "invalid_prompt"
            | "invalid_request"
            | "invalid_resource_reference"
            | "invalid_run_limits"
            | "invalid_submission_identity"
            | "invalid_tool_arguments"
            | "invalid_tool_call"
            | "invalid_toolsets"
            | "invalid_value"
            | "media_too_large"
            | "method_not_allowed"
            | "missing_required_parameter"
            | "not_found"
            | "passthrough_path_refused"
            | "passthrough_query_refused"
            | "passthrough_websocket_refused"
            | "provider_credential_required"
            | "request_too_large"
            | "resource_affinity"
            | "route_not_found"
            | "state_carrier"
            | "storage_scope"
            | "target_capability"
            | "tool_approval_invalid"
            | "tool_approval_required"
            | "tool_execution_strict_route"
            | "tool_execution_unsupported"
            | "unsupported_content_encoding"
            | "unsupported_field"
            | "unsupported_invoke_model"
            | "unsupported_media_type"
            | "unsupported_parameter"
            | "unsupported_retrieval_control"
            | "unsupported_session_field"
            | "unsupported_session_type"
            | "unsupported_stateful_reference"
            | "validation_failed"
            | "video_not_found"
            | "websocket_upgrade_required"
    )
}

pub fn validate_text(
    field: impl Into<Cow<'static, str>>,
    value: &str,
    limit: usize,
) -> Result<(), Problem> {
    if value.trim().is_empty() || value.chars().count() > limit {
        return Err(Problem::invalid(
            field,
            format!("Use 1\u{2013}{limit} characters."),
        ));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    struct StubIncompatibility(&'static str);

    impl ContractIncompatibility for StubIncompatibility {
        fn incompatibility(&self) -> (String, String, &'static str, String) {
            (
                "strict_incompatible".to_owned(),
                "targets".to_owned(),
                self.0,
                "Target cannot satisfy strict route.".to_owned(),
            )
        }
    }

    #[test]
    fn problem_constructors_and_display() {
        let p = Problem::invalid("name", "Required.");
        assert_eq!(p.status, 422);
        assert_eq!(p.code, "validation_failed");
        assert_eq!(p.field.as_deref(), Some("name"));
        assert_eq!(p.to_string(), "validation_failed");
        assert_eq!(Problem::forbidden().status, 403);
        assert_eq!(Problem::not_found().status, 404);
    }

    #[test]
    fn from_contract_appends_guidance_for_known_requirements() {
        let explicit = Problem::from_contract(&StubIncompatibility("explicit_profile"));
        assert_eq!(explicit.status, 422);
        assert!(explicit.detail.contains("provider without a profile"));

        let strict = Problem::from_contract(&StubIncompatibility("strict_profile"));
        assert!(strict.detail.contains("use this profile"));

        let op = Problem::from_contract(&StubIncompatibility("operation_contract"));
        assert!(op.detail.contains("translate for this target"));

        let other = Problem::from_contract(&StubIncompatibility("other"));
        assert_eq!(other.detail, "Target cannot satisfy strict route.");
    }

    #[test]
    fn error_kind_classifies_all_buckets() {
        assert_eq!(
            ErrorKind::for_code("client_cancelled"),
            ErrorKind::Cancelled
        );
        assert_eq!(ErrorKind::for_code("gateway_timeout"), ErrorKind::Timeout);
        assert_eq!(ErrorKind::for_code("route_forbidden"), ErrorKind::Auth);
        assert_eq!(ErrorKind::for_code("rate_limit_exceeded"), ErrorKind::Limit);
        assert_eq!(ErrorKind::for_code("budget_exhausted"), ErrorKind::Budget);
        assert_eq!(
            ErrorKind::for_code("guardrail_blocked"),
            ErrorKind::Guardrail
        );
        assert_eq!(ErrorKind::for_code("upstream_error"), ErrorKind::Upstream);
        assert_eq!(ErrorKind::for_code("validation_failed"), ErrorKind::Client);
        assert_eq!(
            ErrorKind::for_code("unknown_internal_err"),
            ErrorKind::Internal
        );
    }

    #[test]
    fn validate_text_counts_unicode_scalar_values() {
        assert!(validate_text("name", "hello", 5).is_ok());
        assert!(validate_text("name", "\u{00e9}\u{00e9}", 2).is_ok());
        assert!(validate_text("name", "   ", 10).is_err());
        assert!(validate_text("name", "abcdef", 5).is_err());
    }
}
