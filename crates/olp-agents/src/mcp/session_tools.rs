use std::sync::Arc;

use axum::http::{HeaderMap, StatusCode};
use axum::response::Response;
use olp_domain::authority::Authority;
use olp_routing::{McpToolsetTool, View};
use olp_runtime::Release;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use serde_json::value::RawValue;

use crate::auth::{AuthError, bearer_token};
use crate::mcp::executor::CallRequest;
use crate::mcp::messages::{CODE_INVALID_PARAMS, CODE_SERVER_ERROR, Message};
use crate::mcp::outcome::{Execution, Outcome};
use crate::mcp::response::{
    RpcErrorData, RpcFailure, write_rpc_failure, write_rpc_result, write_session_execution,
};
use crate::mcp::server::{
    ApiError, ExecutionSelection, McpServer, ResolvedToolset, ToolLookup, call_id_failure,
    err_ledger, err_tool_definition_changed, err_toolset_not_found, normalized_arguments,
    tool_lookup_failure,
};
use crate::mcp::sessions::{Certification, SessionRecord};

pub(crate) async fn session_list_tools(
    server: &McpServer,
    authority: &Authority,
    current: &SessionRecord,
    message: &Message,
) -> Response {
    #[derive(Default, Deserialize)]
    struct ListParams {
        #[serde(default)]
        cursor: String,
    }
    let params = match message.params.as_deref() {
        Some(raw) if raw.get() != "null" => match serde_json::from_str::<ListParams>(raw.get()) {
            Ok(p) => p,
            Err(_) => {
                return write_rpc_failure(
                    message.id.as_deref(),
                    &RpcFailure {
                        status: StatusCode::OK,
                        code: CODE_INVALID_PARAMS,
                        message: "Supply valid tools/list parameters.".to_owned(),
                        data: RpcErrorData {
                            code: "invalid_params".to_owned(),
                            ..RpcErrorData::default()
                        },
                    },
                );
            }
        },
        _ => ListParams::default(),
    };
    if !params.cursor.is_empty() {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure {
                status: StatusCode::OK,
                code: CODE_INVALID_PARAMS,
                message: "The cursor was not issued by this endpoint.".to_owned(),
                data: RpcErrorData {
                    code: "invalid_cursor".to_owned(),
                    ..RpcErrorData::default()
                },
            },
        );
    }
    let (resolved, _, _) = match pinned_toolset(server, current) {
        Ok(res) => res,
        Err(failure) => {
            return write_session_failure(server, current, message.id.as_deref(), &failure).await;
        }
    };
    if let Err(failure) = reauthorize_session(server, authority, current, &resolved) {
        return write_session_failure(server, current, message.id.as_deref(), &failure).await;
    }
    if let Some(failure) = resolved.listing_failure() {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure::from_api(StatusCode::OK, CODE_SERVER_ERROR, &failure),
        );
    }
    let tools = resolved
        .tools
        .iter()
        .map(|t| WireTool {
            name: &t.alias,
            description: &t.description,
            input_schema: &t.input_schema,
        })
        .collect();
    write_rpc_result(
        StatusCode::OK,
        message.id.as_deref(),
        &ListToolsResultBody { tools },
    )
}

#[derive(Serialize)]
struct WireTool<'a> {
    name: &'a str,
    description: &'a str,
    #[serde(rename = "inputSchema")]
    input_schema: &'a Value,
}

#[derive(Serialize)]
struct ListToolsResultBody<'a> {
    tools: Vec<WireTool<'a>>,
}

#[derive(Deserialize)]
struct CallMetaIn {
    #[serde(rename = "olp.call_id")]
    call_id: Option<String>,
}

#[derive(Deserialize)]
struct SessionCallParams {
    #[serde(flatten)]
    selection: ExecutionSelection,
    #[serde(default)]
    name: String,
    arguments: Option<Box<RawValue>>,
    #[serde(rename = "_meta")]
    meta: Option<CallMetaIn>,
}

fn parse_session_call_params(
    message: &Message,
) -> Result<(SessionCallParams, String), Box<RpcFailure>> {
    let parsed: Option<SessionCallParams> = message
        .params
        .as_deref()
        .and_then(|raw| serde_json::from_str(raw.get()).ok());
    let Some(params) = parsed.filter(|p| !p.name.is_empty()) else {
        return Err(Box::new(RpcFailure {
            status: StatusCode::OK,
            code: CODE_INVALID_PARAMS,
            message: "Supply the tool name to call.".to_owned(),
            data: RpcErrorData {
                code: "invalid_params".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    };
    if params.selection.supplied() {
        return Err(Box::new(RpcFailure {
            status: StatusCode::OK,
            code: CODE_INVALID_PARAMS,
            message: "The registered server determines transport and executable settings."
                .to_owned(),
            data: RpcErrorData {
                code: "invalid_params".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    }
    let call_id = params.meta.as_ref().and_then(|m| m.call_id.as_deref());
    if let Some(failure) = call_id_failure(call_id) {
        return Err(Box::new(RpcFailure::from_api(
            StatusCode::OK,
            CODE_INVALID_PARAMS,
            &failure,
        )));
    }
    let id_str = call_id.unwrap_or_default().to_owned();
    Ok((params, id_str))
}

pub(crate) async fn session_call_tool(
    server: &McpServer,
    headers: &HeaderMap,
    authority: &Authority,
    current: &SessionRecord,
    message: &Message,
) -> Response {
    let (params, call_id) = match parse_session_call_params(message) {
        Ok(pair) => pair,
        Err(refused) => return write_rpc_failure(message.id.as_deref(), &refused),
    };
    let (resolved, release, snapshot) = match pinned_toolset(server, current) {
        Ok(res) => res,
        Err(failure) => {
            return write_session_failure(server, current, message.id.as_deref(), &failure).await;
        }
    };
    if let Err(failure) = reauthorize_session(server, authority, current, &resolved) {
        return write_session_failure(server, current, message.id.as_deref(), &failure).await;
    }
    let (tool, certification) = match resolve_session_tool(
        server,
        current,
        &resolved,
        &params.name,
        message.id.as_deref(),
    )
    .await
    {
        Ok(pair) => pair,
        Err(resp) => return resp,
    };
    let args = normalized_arguments(params.arguments.as_deref());
    if tool.validate_arguments(&args).is_err() {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure {
                status: StatusCode::OK,
                code: CODE_INVALID_PARAMS,
                message: "The arguments do not match the pinned tool schema.".to_owned(),
                data: RpcErrorData {
                    code: "invalid_tool_arguments".to_owned(),
                    ..RpcErrorData::default()
                },
            },
        );
    }
    let Some(executor) = server.executor.as_ref() else {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure::from_api(StatusCode::OK, CODE_SERVER_ERROR, &err_ledger()),
        );
    };
    let outcome = Box::pin(executor.execute(CallRequest {
        authority: authority.clone(),
        approval: None,
        run_id: String::new(),
        ordinal: 0,
        toolset_id: resolved.id.clone(),
        toolset_revision_id: resolved.revision_id.clone(),
        tool: tool.clone(),
        arguments: args,
        release_id: current.release_id.clone(),
        call_id,
        release: Some(release),
        policies: Some(Arc::new(snapshot)),
        bearer_assertion: bearer_token(headers).unwrap_or_default(),
    }))
    .await;
    if let Outcome::Refused { failure, .. } = &outcome.outcome
        && failure.code == "permission_denied"
        && server.drift_scoped(authority, &resolved)
    {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure::from_api(
                StatusCode::OK,
                CODE_SERVER_ERROR,
                &err_tool_definition_changed(),
            ),
        );
    }
    record_call_certification(server, current, &tool, certification, &outcome).await;
    write_session_execution(message.id.as_deref(), &resolved, &outcome)
}

async fn resolve_session_tool(
    server: &McpServer,
    current: &SessionRecord,
    resolved: &ResolvedToolset,
    name: &str,
    id: Option<&RawValue>,
) -> Result<(McpToolsetTool, Certification), Response> {
    let (tool_opt, found) = resolved.lookup(name);
    if found == ToolLookup::ServerMissing {
        return Err(write_session_failure(server, current, id, &err_toolset_not_found()).await);
    }
    if let Some(failure) = tool_lookup_failure(found) {
        let code = if matches!(found, ToolLookup::Drifted | ToolLookup::InvalidSchema) {
            CODE_SERVER_ERROR
        } else {
            CODE_INVALID_PARAMS
        };
        return Err(write_rpc_failure(
            id,
            &RpcFailure::from_api(StatusCode::OK, code, &failure),
        ));
    }
    let Some(tool) = tool_opt.cloned() else {
        return Err(write_rpc_failure(
            id,
            &RpcFailure::from_api(
                StatusCode::OK,
                CODE_INVALID_PARAMS,
                &err_toolset_not_found(),
            ),
        ));
    };
    let certification = current.certification(&tool.server_id);
    if certification == Certification::Drifted {
        return Err(write_rpc_failure(
            id,
            &RpcFailure::from_api(
                StatusCode::OK,
                CODE_SERVER_ERROR,
                &err_tool_definition_changed(),
            ),
        ));
    }
    Ok((tool, certification))
}

async fn record_call_certification(
    server: &McpServer,
    current: &SessionRecord,
    tool: &McpToolsetTool,
    before: Certification,
    execution: &Execution,
) {
    let Some(sessions) = server.sessions.as_ref() else {
        return;
    };
    if let Outcome::Refused { failure, .. } = &execution.outcome {
        if execution.certification == Some(Certification::Drifted) {
            let _ = sessions
                .certify(
                    &current.id,
                    &current.binding,
                    &tool.server_id,
                    Certification::Drifted,
                )
                .await;
        } else if failure.code == "permission_denied" {
            let _ = sessions.delete(&current.id, &current.binding).await;
        }
        return;
    }
    if execution.list_changed {
        let _ = sessions
            .certify(
                &current.id,
                &current.binding,
                &tool.server_id,
                Certification::Invalid,
            )
            .await;
        return;
    }
    if before == Certification::Invalid && execution.certification == Some(Certification::Certified)
    {
        let _ = sessions
            .certify(
                &current.id,
                &current.binding,
                &tool.server_id,
                Certification::Certified,
            )
            .await;
    }
}

pub(crate) fn pinned_toolset(
    server: &McpServer,
    current: &SessionRecord,
) -> Result<(ResolvedToolset, Arc<Release>, View), ApiError> {
    let (release, snapshot) = server.snapshot()?;
    let pinned = snapshot.agent_publications().iter().any(|rev| {
        rev.id == current.toolset_revision_id
            && rev.publication_id == current.toolset_id
            && rev.project_id == current.binding.project_id
            && rev.kind == "toolset"
    });
    if !pinned {
        return Err(err_toolset_not_found());
    }
    let Some(resolution) = snapshot.mcp_toolset(&current.toolset_revision_id) else {
        return Err(err_toolset_not_found());
    };
    Ok((
        ResolvedToolset::from_resolution(
            &current.toolset_id,
            &current.toolset_revision_id,
            resolution,
        ),
        release,
        snapshot,
    ))
}

pub(crate) fn reauthorize_session(
    server: &McpServer,
    authority: &Authority,
    current: &SessionRecord,
    resolved: &ResolvedToolset,
) -> Result<(), ApiError> {
    let Some(project_id) = authority.project_id.as_deref() else {
        return Err(err_toolset_not_found());
    };
    match server.runtime.authorize_agent_resource(
        authority,
        "tools",
        &current.toolset_id,
        &current.toolset_revision_id,
        project_id,
    ) {
        Ok(()) => Ok(()),
        Err(AuthError::StaleAuthority) => Err(ApiError::new(
            StatusCode::SERVICE_UNAVAILABLE,
            "authority_unavailable",
            "api_error",
            "Key authority is unavailable; retry shortly.",
        )),
        Err(_) => {
            if server.drift_scoped(authority, resolved) {
                if resolved.tools.is_empty() {
                    return Err(err_tool_definition_changed());
                }
                return Ok(());
            }
            Err(err_toolset_not_found())
        }
    }
}

pub(crate) async fn write_session_failure(
    server: &McpServer,
    current: &SessionRecord,
    id: Option<&RawValue>,
    failure: &ApiError,
) -> Response {
    if failure.code == "toolset_not_found"
        && let Some(sessions) = server.sessions.as_ref()
    {
        let _ = sessions.delete(&current.id, &current.binding).await;
    }
    write_rpc_failure(
        id,
        &RpcFailure::from_api(StatusCode::OK, CODE_SERVER_ERROR, failure),
    )
}
