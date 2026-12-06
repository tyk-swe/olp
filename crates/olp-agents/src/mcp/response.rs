use std::time::Duration;

use axum::http::{HeaderValue, StatusCode};
use axum::response::Response;
use olp_routing::McpToolsetTool;
use serde::Serialize;
use serde_json::value::RawValue;

use crate::mcp::accounting::ToolCallStatus;
use crate::mcp::messages::{
    CODE_INVALID_PARAMS, CODE_SERVER_ERROR, RpcEnvelope, RpcError, id_or_null,
};
use crate::mcp::outcome::{
    Execution, Failure, GuardrailFailureKind, Outcome, RepeatKind, repeat_failure,
};
use crate::mcp::server::{ApiError, ResolvedToolset, json_response};
use crate::mcp::upstream::{ToolContent, ToolResult};

#[derive(Debug, Clone, Default, Serialize)]
pub struct RpcErrorData {
    pub code: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub capability: String,
    #[serde(skip_serializing_if = "is_zero_usize")]
    pub limit: usize,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub retry_after_seconds: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub attempt_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub dispatch_id: String,
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if"
)]
const fn is_zero_usize(v: &usize) -> bool {
    *v == 0
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if"
)]
const fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

#[derive(Debug, Clone)]
pub struct RpcFailure {
    pub status: StatusCode,
    pub code: i32,
    pub message: String,
    pub data: RpcErrorData,
}

impl RpcFailure {
    pub fn from_api(status: StatusCode, code: i32, err: &ApiError) -> Self {
        Self {
            status,
            code,
            message: err.message.clone(),
            data: RpcErrorData {
                code: err.code.clone(),
                ..RpcErrorData::default()
            },
        }
    }
}

pub fn write_rpc_result<T: Serialize>(
    status: StatusCode,
    id: Option<&RawValue>,
    result: &T,
) -> Response {
    let Ok(encoded) = serde_json::value::to_raw_value(result) else {
        return write_rpc_failure(
            id,
            &RpcFailure {
                status: StatusCode::INTERNAL_SERVER_ERROR,
                code: CODE_SERVER_ERROR,
                message: "The result could not be encoded.".to_owned(),
                data: RpcErrorData {
                    code: "encode_failed".to_owned(),
                    ..RpcErrorData::default()
                },
            },
        );
    };
    json_response(
        status,
        &RpcEnvelope {
            jsonrpc: "2.0".to_owned(),
            id: id_or_null(id),
            result: Some(encoded),
            error: None,
        },
    )
}

pub fn write_rpc_failure(id: Option<&RawValue>, failure: &RpcFailure) -> Response {
    let data = serde_json::value::to_raw_value(&failure.data).ok();
    json_response(
        failure.status,
        &RpcEnvelope {
            jsonrpc: "2.0".to_owned(),
            id: id_or_null(id),
            result: None,
            error: Some(RpcError {
                code: failure.code,
                message: failure.message.clone(),
                data,
            }),
        },
    )
}

pub fn api_failure(failure: &Failure) -> ApiError {
    if let Some(kind) = failure.guardrail {
        let status = match kind {
            GuardrailFailureKind::Blocked => StatusCode::BAD_REQUEST,
            GuardrailFailureKind::Surface => StatusCode::UNPROCESSABLE_ENTITY,
        };
        return ApiError::new(
            status,
            failure.code.clone(),
            "invalid_request_error",
            failure.message.clone(),
        );
    }
    let (status, kind) = match failure.code.as_str() {
        "permission_denied" | "user_grant_required" | "delegation_unavailable" => {
            (StatusCode::FORBIDDEN, "permission_error")
        }
        "budget_exceeded" | "tool_rate_limited" | "task_limit_exceeded" => {
            (StatusCode::TOO_MANY_REQUESTS, "rate_limit_error")
        }
        "call_id_required" | "invalid_call_id" | "guardrail_blocked" => {
            (StatusCode::BAD_REQUEST, "invalid_request_error")
        }
        "tool_unpriced" => (StatusCode::UNPROCESSABLE_ENTITY, "invalid_request_error"),
        "tool_definition_changed" => (StatusCode::CONFLICT, "api_error"),
        "upstream_unavailable" => (StatusCode::BAD_GATEWAY, "api_error"),
        "guardrail_unavailable" => (StatusCode::INTERNAL_SERVER_ERROR, "api_error"),
        _ => (StatusCode::SERVICE_UNAVAILABLE, "api_error"),
    };
    ApiError::new(status, failure.code.clone(), kind, failure.message.clone())
}

#[derive(Serialize)]
struct ToolCallErrorBody<'a> {
    message: &'a str,
    #[serde(rename = "type")]
    kind: &'a str,
    code: &'a str,
}

#[derive(Serialize)]
struct ToolCallResponse<'a> {
    toolset_id: &'a str,
    toolset_revision_id: &'a str,
    name: &'a str,
    content: &'a [ToolContent],
    structured_content: Option<&'a RawValue>,
    is_error: bool,
    attempt_id: &'a str,
    dispatch_id: &'a str,
}

#[derive(Serialize)]
struct ToolCallRefusal<'a> {
    attempt_id: &'a str,
    dispatch_id: &'a str,
    status: ToolCallStatus,
    error: ToolCallErrorBody<'a>,
}

fn write_rest_tool_result(
    resolved: &ResolvedToolset,
    tool: &McpToolsetTool,
    result: &ToolResult,
    attempt_id: &str,
    dispatch_id: &str,
) -> Response {
    json_response(
        StatusCode::OK,
        &ToolCallResponse {
            toolset_id: &resolved.id,
            toolset_revision_id: &resolved.revision_id,
            name: &tool.alias,
            content: &result.content,
            structured_content: result.structured_content.as_deref(),
            is_error: result.is_error,
            attempt_id,
            dispatch_id,
        },
    )
}

fn write_guardrail_refusal(attempt_id: &str, dispatch_id: &str, err: &ApiError) -> Response {
    json_response(
        err.status,
        &ToolCallRefusal {
            attempt_id,
            dispatch_id,
            status: ToolCallStatus::GuardrailBlocked,
            error: ToolCallErrorBody {
                message: &err.message,
                kind: &err.kind,
                code: &err.code,
            },
        },
    )
}

fn write_outcome_unknown(attempt_id: &str, dispatch_id: &str, message: &str) -> Response {
    json_response(
        StatusCode::BAD_GATEWAY,
        &ToolCallRefusal {
            attempt_id,
            dispatch_id,
            status: ToolCallStatus::OutcomeUnknown,
            error: ToolCallErrorBody {
                message,
                kind: "api_error",
                code: "outcome_unknown",
            },
        },
    )
}

fn retry_after_secs(duration: Duration) -> i64 {
    if duration.is_zero() {
        return 0;
    }
    let nanos = duration.as_nanos();
    let secs = nanos.div_ceil(1_000_000_000);
    i64::try_from(secs).unwrap_or(i64::MAX)
}

pub fn write_execution_response(
    resolved: &ResolvedToolset,
    tool: &McpToolsetTool,
    execution: Execution,
) -> Response {
    match execution.outcome {
        Outcome::Completed { receipt, result } | Outcome::Replayed { receipt, result } => {
            write_rest_tool_result(
                resolved,
                tool,
                &result,
                &receipt.attempt_id,
                &receipt.dispatch_id,
            )
        }
        Outcome::ReplayUnavailable { call, reason } => {
            if reason == RepeatKind::GuardrailBlocked {
                let err = ApiError::new(
                    StatusCode::BAD_REQUEST,
                    "guardrail_blocked",
                    "invalid_request_error",
                    "The tool call could not satisfy the configured guardrails.",
                );
                return write_guardrail_refusal(&call.attempt_id, &call.dispatch_id, &err);
            }
            let (code, message) = repeat_failure(reason);
            if reason == RepeatKind::OutcomeUnknown {
                return write_outcome_unknown(&call.attempt_id, &call.dispatch_id, message);
            }
            json_response(
                StatusCode::CONFLICT,
                &ToolCallRefusal {
                    attempt_id: &call.attempt_id,
                    dispatch_id: &call.dispatch_id,
                    status: call.status,
                    error: ToolCallErrorBody {
                        message,
                        kind: "invalid_request_error",
                        code,
                    },
                },
            )
        }
        Outcome::Refused {
            failure,
            retry_after,
        } => {
            let mut resp = api_failure(&failure).into_response();
            let secs = retry_after_secs(retry_after);
            if secs > 0
                && let Ok(val) = HeaderValue::from_str(&secs.to_string())
            {
                resp.headers_mut().insert(http::header::RETRY_AFTER, val);
            }
            resp
        }
        Outcome::Blocked { receipt, failure } => write_guardrail_refusal(
            &receipt.attempt_id,
            &receipt.dispatch_id,
            &api_failure(&failure),
        ),
        Outcome::Uncertain { receipt, message } => {
            write_outcome_unknown(&receipt.attempt_id, &receipt.dispatch_id, &message)
        }
    }
}

#[derive(Serialize)]
struct SessionCallMeta<'a> {
    #[serde(rename = "olp.attempt_id")]
    attempt: &'a str,
    #[serde(rename = "olp.dispatch_id")]
    dispatch: &'a str,
    #[serde(rename = "olp.toolset_id")]
    toolset: &'a str,
    #[serde(rename = "olp.toolset_revision_id")]
    toolset_revision: &'a str,
}

#[derive(Serialize)]
struct SessionCallResult<'a> {
    content: &'a [ToolContent],
    #[serde(rename = "structuredContent", skip_serializing_if = "Option::is_none")]
    structured_content: Option<&'a RawValue>,
    #[serde(rename = "isError")]
    is_error: bool,
    #[serde(rename = "_meta")]
    meta: SessionCallMeta<'a>,
}

pub fn write_session_execution(
    id: Option<&RawValue>,
    resolved: &ResolvedToolset,
    execution: &Execution,
) -> Response {
    match &execution.outcome {
        Outcome::Completed { receipt, result } | Outcome::Replayed { receipt, result } => {
            write_rpc_result(
                StatusCode::OK,
                id,
                &SessionCallResult {
                    content: &result.content,
                    structured_content: result.structured_content.as_deref(),
                    is_error: result.is_error,
                    meta: SessionCallMeta {
                        attempt: &receipt.attempt_id,
                        dispatch: &receipt.dispatch_id,
                        toolset: &resolved.id,
                        toolset_revision: &resolved.revision_id,
                    },
                },
            )
        }
        Outcome::ReplayUnavailable { call, reason } => {
            write_session_replay_error(id, call, *reason)
        }
        Outcome::Refused {
            failure,
            retry_after,
        } => {
            let err = api_failure(failure);
            write_rpc_failure(
                id,
                &RpcFailure {
                    status: StatusCode::OK,
                    code: CODE_SERVER_ERROR,
                    message: err.message,
                    data: RpcErrorData {
                        code: err.code,
                        retry_after_seconds: retry_after_secs(*retry_after),
                        ..RpcErrorData::default()
                    },
                },
            )
        }
        Outcome::Blocked { receipt, failure } => {
            let err = api_failure(failure);
            write_rpc_failure(
                id,
                &RpcFailure {
                    status: StatusCode::OK,
                    code: CODE_SERVER_ERROR,
                    message: err.message,
                    data: RpcErrorData {
                        code: err.code,
                        status: ToolCallStatus::GuardrailBlocked.as_str().to_owned(),
                        attempt_id: receipt.attempt_id.clone(),
                        dispatch_id: receipt.dispatch_id.clone(),
                        ..RpcErrorData::default()
                    },
                },
            )
        }
        Outcome::Uncertain { receipt, message } => write_rpc_failure(
            id,
            &RpcFailure {
                status: StatusCode::OK,
                code: CODE_SERVER_ERROR,
                message: message.clone(),
                data: RpcErrorData {
                    code: "outcome_unknown".to_owned(),
                    status: ToolCallStatus::OutcomeUnknown.as_str().to_owned(),
                    attempt_id: receipt.attempt_id.clone(),
                    dispatch_id: receipt.dispatch_id.clone(),
                    ..RpcErrorData::default()
                },
            },
        ),
    }
}

fn write_session_replay_error(
    id: Option<&RawValue>,
    call: &crate::mcp::accounting::RetainedCall,
    reason: RepeatKind,
) -> Response {
    if reason == RepeatKind::GuardrailBlocked {
        return write_rpc_failure(
            id,
            &RpcFailure {
                status: StatusCode::OK,
                code: CODE_SERVER_ERROR,
                message: "The tool call could not satisfy the configured guardrails.".to_owned(),
                data: RpcErrorData {
                    code: "guardrail_blocked".to_owned(),
                    status: ToolCallStatus::GuardrailBlocked.as_str().to_owned(),
                    attempt_id: call.attempt_id.clone(),
                    dispatch_id: call.dispatch_id.clone(),
                    ..RpcErrorData::default()
                },
            },
        );
    }
    let (code, message) = repeat_failure(reason);
    let rpc_code = if reason == RepeatKind::Conflict {
        CODE_INVALID_PARAMS
    } else {
        CODE_SERVER_ERROR
    };
    write_rpc_failure(
        id,
        &RpcFailure {
            status: StatusCode::OK,
            code: rpc_code,
            message: message.to_owned(),
            data: RpcErrorData {
                code: code.to_owned(),
                status: call.status.as_str().to_owned(),
                attempt_id: call.attempt_id.clone(),
                dispatch_id: call.dispatch_id.clone(),
                ..RpcErrorData::default()
            },
        },
    )
}
