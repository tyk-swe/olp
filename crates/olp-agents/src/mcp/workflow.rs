use std::sync::Arc;

use http::StatusCode;
use olp_domain::authority::Authority;
use olp_protocols::wire::{WireFormat, WireRequest};
use olp_routing::McpToolsetTool;
use olp_runtime::Release;
use thiserror::Error;

use crate::a2a::runs::WorkflowApproval;
use crate::mcp::executor::CallRequest;
use crate::mcp::outcome::Outcome;
use crate::mcp::response::api_failure;
use crate::mcp::server::{
    ApiError, MAX_CALL_BODY_BYTES, McpServer, err_ledger, err_tool_definition_changed,
    err_toolset_not_found, release_id_for,
};
pub use crate::mcp::workflow_discovery::{describe_reachable_workflow, describe_workflow};

#[derive(Debug, Clone)]
pub struct WorkflowTool {
    pub toolset_id: String,
    pub revision_id: String,
    pub definition: McpToolsetTool,
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{message}")]
pub struct WorkflowError {
    pub status: StatusCode,
    pub code: String,
    pub message: String,
}

impl From<ApiError> for WorkflowError {
    fn from(err: ApiError) -> Self {
        Self {
            status: err.status,
            code: err.code,
            message: err.message,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Error)]
pub enum WorkflowSelectionError {
    #[error("invalid workflow toolsets")]
    Invalid,
    #[error("workflow toolsets not permitted")]
    Denied,
}

pub trait WorkflowResolver: Send + Sync {
    fn resolve(
        &self,
        authority: &Authority,
        release: &Release,
        toolsets: &[String],
    ) -> Result<Vec<WorkflowTool>, WorkflowError>;
}

impl WorkflowResolver for McpServer {
    fn resolve(
        &self,
        authority: &Authority,
        release: &Release,
        toolsets: &[String],
    ) -> Result<Vec<WorkflowTool>, WorkflowError> {
        self.resolve_workflow_toolsets(authority, release, toolsets)
    }
}

impl McpServer {
    pub fn resolve_workflow_toolsets(
        &self,
        authority: &Authority,
        release: &Release,
        toolsets: &[String],
    ) -> Result<Vec<WorkflowTool>, WorkflowError> {
        if authority.project_id.is_none() {
            return Err(err_toolset_not_found().into());
        }
        let mut tools: Vec<WorkflowTool> = Vec::new();
        for id in toolsets {
            let resolved = self
                .resolve_toolset(authority, release.routing(), id)
                .map_err(WorkflowError::from)?;
            if !resolved.drifted.is_empty()
                || !resolved.invalid.is_empty()
                || !resolved.missing.is_empty()
            {
                return Err(err_tool_definition_changed().into());
            }
            for tool in resolved.tools {
                if tools
                    .iter()
                    .any(|existing| existing.definition.alias == tool.alias)
                {
                    return Err(WorkflowError {
                        status: StatusCode::BAD_REQUEST,
                        code: "duplicate_tool_alias".to_owned(),
                        message: "Selected toolsets must not contain duplicate aliases.".to_owned(),
                    });
                }
                tools.push(WorkflowTool {
                    toolset_id: id.clone(),
                    revision_id: resolved.revision_id.clone(),
                    definition: tool,
                });
            }
        }
        Ok(tools)
    }

    pub fn authorize_workflow_tool(
        &self,
        authority: &Authority,
        tool: &WorkflowTool,
    ) -> Result<(), WorkflowError> {
        if authority.project_id.is_none() {
            return Err(WorkflowError {
                status: StatusCode::FORBIDDEN,
                code: "permission_denied".to_owned(),
                message: "This API key may no longer use the toolset.".to_owned(),
            });
        }
        let Some(executor) = self.executor.as_ref() else {
            return Err(err_ledger().into());
        };
        if let Some(failure) = executor.current_tool_authority(
            authority,
            &tool.toolset_id,
            &tool.revision_id,
            &tool.definition,
        ) {
            return Err(api_failure(&failure).into());
        }
        Ok(())
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "workflow call contract for gateway kernel"
    )]
    pub async fn call_workflow_tool(
        &self,
        authority: Authority,
        release: Arc<Release>,
        selected: &WorkflowTool,
        run_id: String,
        ordinal: i32,
        call_id: String,
        arguments: Vec<u8>,
        approval: Option<WorkflowApproval>,
        bearer_assertion: String,
    ) -> Result<Vec<u8>, WorkflowError> {
        let Some(executor) = self.executor.as_ref() else {
            return Err(err_ledger().into());
        };
        if authority.project_id.is_none() {
            return Err(err_ledger().into());
        }
        let resolved = self
            .resolve_toolset(&authority, release.routing(), &selected.toolset_id)
            .map_err(WorkflowError::from)?;
        let Some(tool) = resolved
            .tools
            .iter()
            .find(|t| t.alias == selected.definition.alias)
            .cloned()
        else {
            return Err(err_tool_definition_changed().into());
        };
        if resolved.revision_id != selected.revision_id {
            return Err(err_tool_definition_changed().into());
        }
        if tool.classification != "read_only" && approval.is_none() {
            return Err(WorkflowError {
                status: StatusCode::FORBIDDEN,
                code: "tool_approval_required".to_owned(),
                message: "This tool requires approval before it can be called.".to_owned(),
            });
        }
        if arguments.len() > MAX_CALL_BODY_BYTES || tool.validate_arguments(&arguments).is_err() {
            return Err(WorkflowError {
                status: StatusCode::BAD_REQUEST,
                code: "invalid_tool_arguments".to_owned(),
                message: "The model supplied arguments that do not match the tool schema."
                    .to_owned(),
            });
        }
        let release_id = release_id_for(&release, release.routing());
        let view = release.snapshot();
        let execution = Box::pin(executor.execute(CallRequest {
            authority,
            approval,
            run_id,
            ordinal,
            toolset_id: resolved.id,
            toolset_revision_id: resolved.revision_id,
            tool,
            arguments,
            release_id,
            call_id,
            release: Some(release),
            policies: Some(Arc::new(view)),
            bearer_assertion,
        }))
        .await;
        match execution.outcome {
            Outcome::Refused { failure, .. } | Outcome::Blocked { failure, .. } => {
                Err(api_failure(&failure).into())
            }
            Outcome::Uncertain { message, .. } => Err(WorkflowError {
                status: StatusCode::BAD_GATEWAY,
                code: "tool_outcome_unknown".to_owned(),
                message,
            }),
            Outcome::ReplayUnavailable { .. } => Err(WorkflowError {
                status: StatusCode::CONFLICT,
                code: "tool_outcome_unknown".to_owned(),
                message: "The prior tool result is unavailable.".to_owned(),
            }),
            Outcome::Replayed { result, .. } | Outcome::Completed { result, .. } => {
                serde_json::to_vec(&result).map_err(|_| err_ledger().into())
            }
        }
    }
}

#[derive(serde::Deserialize)]
struct GenConfig {
    #[serde(rename = "candidateCount")]
    candidate_count: Option<i64>,
    candidate_count_snake: Option<i64>,
}

pub fn workflow_request_refusal(request: &WireRequest) -> Option<&'static str> {
    if !matches!(
        request.family,
        WireFormat::Chat | WireFormat::Responses | WireFormat::Anthropic
    ) && request.family.surface() != "gemini"
    {
        return Some("tool_execution_unsupported");
    }
    if request.family == WireFormat::Chat
        && let Some(raw) = request.field("n")
        && serde_json::from_str::<i64>(raw).ok() != Some(1)
    {
        return Some("tool_execution_choices_unsupported");
    }
    if request.family.surface() != "gemini" {
        return None;
    }
    for field in ["generationConfig", "generation_config"] {
        let Some(raw) = request.field(field) else {
            continue;
        };
        let Ok(cfg) = serde_json::from_str::<GenConfig>(raw) else {
            return Some("tool_execution_choices_unsupported");
        };
        if cfg.candidate_count.is_some_and(|n| n != 1)
            || cfg.candidate_count_snake.is_some_and(|n| n != 1)
        {
            return Some("tool_execution_choices_unsupported");
        }
    }
    None
}

pub fn select_workflow_toolsets(
    allowed: &[String],
    raw: Option<&[u8]>,
) -> Result<Vec<String>, WorkflowSelectionError> {
    let Some(bytes) = raw.filter(|b| !b.is_empty()) else {
        return Ok(allowed.to_vec());
    };
    let selected: Vec<String> =
        serde_json::from_slice(bytes).map_err(|_| WorkflowSelectionError::Invalid)?;
    for (idx, id) in selected.iter().enumerate() {
        if !allowed.contains(id) || selected[..idx].contains(id) {
            return Err(WorkflowSelectionError::Denied);
        }
    }
    Ok(selected)
}
