use axum::http::StatusCode;
use olp_routing::{McpDriftedTool, McpToolsetResolution, McpToolsetTool};
use serde::Deserialize;
use serde_json::value::RawValue;

use crate::mcp::outcome::valid_call_id;
use crate::mcp::server::ApiError;

#[derive(Debug, Clone)]
pub struct ResolvedToolset {
    pub id: String,
    pub revision_id: String,
    pub tools: Vec<McpToolsetTool>,
    pub drifted: Vec<McpDriftedTool>,
    pub invalid: Vec<McpDriftedTool>,
    pub missing: Vec<McpDriftedTool>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ToolLookup {
    Found,
    Drifted,
    InvalidSchema,
    ServerMissing,
    Missing,
}

impl ResolvedToolset {
    pub fn from_resolution(id: &str, revision_id: &str, resolution: McpToolsetResolution) -> Self {
        Self {
            id: id.to_owned(),
            revision_id: revision_id.to_owned(),
            tools: resolution.tools,
            drifted: resolution.drifted,
            invalid: resolution.invalid,
            missing: resolution.missing,
        }
    }

    pub fn lookup(&self, alias: &str) -> (Option<&McpToolsetTool>, ToolLookup) {
        if let Some(tool) = self.tools.iter().find(|t| t.alias == alias) {
            return (Some(tool), ToolLookup::Found);
        }
        if self.drifted.iter().any(|p| p.alias == alias) {
            return (None, ToolLookup::Drifted);
        }
        if self.invalid.iter().any(|p| p.alias == alias) {
            return (None, ToolLookup::InvalidSchema);
        }
        if self.missing.iter().any(|p| p.alias == alias) {
            return (None, ToolLookup::ServerMissing);
        }
        (None, ToolLookup::Missing)
    }

    pub fn listing_failure(&self) -> Option<ApiError> {
        if !self.drifted.is_empty() {
            return Some(err_tool_definition_changed());
        }
        if !self.invalid.is_empty() {
            return Some(err_tool_schema_invalid());
        }
        None
    }
}

pub(crate) fn tool_lookup_failure(found: ToolLookup) -> Option<ApiError> {
    match found {
        ToolLookup::Found => None,
        ToolLookup::Drifted => Some(err_tool_definition_changed()),
        ToolLookup::InvalidSchema => Some(err_tool_schema_invalid()),
        ToolLookup::ServerMissing | ToolLookup::Missing => Some(err_tool_not_found()),
    }
}

pub(crate) fn err_authority_unavailable() -> ApiError {
    ApiError::new(
        StatusCode::SERVICE_UNAVAILABLE,
        "authority_unavailable",
        "api_error",
        "Tool serving is unavailable; retry shortly.",
    )
}

pub(crate) fn err_toolset_not_found() -> ApiError {
    ApiError::new(
        StatusCode::NOT_FOUND,
        "toolset_not_found",
        "invalid_request_error",
        "The toolset does not exist or this key may not use it.",
    )
}

pub(crate) fn err_tool_not_found() -> ApiError {
    ApiError::new(
        StatusCode::NOT_FOUND,
        "tool_not_found",
        "invalid_request_error",
        "The tool does not exist in the pinned toolset.",
    )
}

pub(crate) fn err_tool_definition_changed() -> ApiError {
    ApiError::new(
        StatusCode::CONFLICT,
        "tool_definition_changed",
        "api_error",
        "The upstream tool definitions differ from the pinned published definitions, so the call was not dispatched. Publish a reviewed revision to use the changed definitions.",
    )
}

pub(crate) fn err_tool_schema_invalid() -> ApiError {
    ApiError::new(
        StatusCode::SERVICE_UNAVAILABLE,
        "tool_schema_invalid",
        "api_error",
        "The pinned tool schema could not be compiled, so the call was not dispatched.",
    )
}

pub(crate) fn err_ledger() -> ApiError {
    ApiError::new(
        StatusCode::SERVICE_UNAVAILABLE,
        "debit_ledger_unavailable",
        "api_error",
        "The durable debit ledger is unavailable, so the call was not dispatched.",
    )
}

pub(crate) fn err_call_id_required() -> ApiError {
    ApiError::new(
        StatusCode::BAD_REQUEST,
        "call_id_required",
        "invalid_request_error",
        "Supply a caller call identifier for this tool call.",
    )
}

pub(crate) fn err_call_id_invalid() -> ApiError {
    ApiError::new(
        StatusCode::BAD_REQUEST,
        "invalid_call_id",
        "invalid_request_error",
        "Supply a caller call identifier of 1-256 bytes without control characters.",
    )
}

pub(crate) fn call_id_failure(call_id: Option<&str>) -> Option<ApiError> {
    match call_id {
        None => Some(err_call_id_required()),
        Some(id) if !valid_call_id(id) => Some(err_call_id_invalid()),
        Some(_) => None,
    }
}

pub(crate) fn normalized_arguments(raw: Option<&RawValue>) -> Vec<u8> {
    match raw {
        Some(v) if !v.get().is_empty() && v.get() != "null" => v.get().as_bytes().to_vec(),
        _ => b"{}".to_vec(),
    }
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct ExecutionSelection {
    pub transport: Option<Box<RawValue>>,
    pub stdio: Option<Box<RawValue>>,
    pub executable: Option<Box<RawValue>>,
    pub command: Option<Box<RawValue>>,
    pub path: Option<Box<RawValue>>,
    pub args: Option<Box<RawValue>>,
    pub env: Option<Box<RawValue>>,
    pub environment: Option<Box<RawValue>>,
    pub cwd: Option<Box<RawValue>>,
    pub working_directory: Option<Box<RawValue>>,
}

impl ExecutionSelection {
    pub const fn supplied(&self) -> bool {
        self.transport.is_some()
            || self.stdio.is_some()
            || self.executable.is_some()
            || self.command.is_some()
            || self.path.is_some()
            || self.args.is_some()
            || self.env.is_some()
            || self.environment.is_some()
            || self.cwd.is_some()
            || self.working_directory.is_some()
    }
}
