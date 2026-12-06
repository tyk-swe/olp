use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::{Path, Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::Response;
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_domain::oif::{self, Limits};
use olp_routing::{McpToolsetTool, effective_tool_limits};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use serde_json::value::RawValue;

use crate::auth::{bearer_token, bind_mcp_grant, cost_boundaries_for};
use crate::mcp::accounting::{PricingState, pricing_state_for};
use crate::mcp::executor::{CallRequest, DEFAULT_CALL_TIMEOUT};
use crate::mcp::response::write_execution_response;
use crate::mcp::server::{
    ApiError, ExecutionSelection, MAX_CALL_BODY_BYTES, McpServer, ResolvedToolset, call_id_failure,
    err_ledger, err_tool_not_found, json_response, normalized_arguments, release_id_for,
    tool_lookup_failure,
};

#[derive(Serialize)]
struct ListToolsReply {
    tools: Vec<ListedToolView>,
}

#[derive(Serialize)]
struct SimReply {
    configuration_valid: bool,
    tool: ListedToolView,
    runtime_checks: [&'static str; 6],
}

#[derive(Deserialize)]
struct GrantEnrollmentInput {
    toolset_id: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RestCallRequest {
    #[serde(flatten)]
    selection: ExecutionSelection,
    #[serde(default)]
    toolset_id: String,
    #[serde(default)]
    name: String,
    call_id: Option<String>,
    arguments: Option<Box<RawValue>>,
}

#[derive(Serialize)]
struct ToolCallLimits {
    server_calls_per_minute: i64,
    server_max_concurrency: i64,
    key_calls_per_minute: i64,
    key_max_concurrency: i64,
    timeout_seconds: i64,
    request_bytes: usize,
    result_bytes: usize,
}

#[derive(Serialize)]
struct ListedToolView {
    toolset_id: String,
    toolset_revision_id: String,
    name: String,
    description: String,
    input_schema: Value,
    unit_price: Option<String>,
    pricing_state: PricingState,
    limits: ToolCallLimits,
    budget_required: bool,
}

fn describe_tool(
    authority: &Authority,
    resolved: &ResolvedToolset,
    tool: &McpToolsetTool,
) -> ListedToolView {
    let effective = effective_tool_limits(
        tool.calls_per_minute,
        tool.max_concurrency,
        tool.per_key_calls_per_minute,
        tool.per_key_max_concurrency,
    );
    let tighter = |server: i64, key: Option<i64>| key.map_or(server, |k| k.min(server));
    ListedToolView {
        toolset_id: resolved.id.clone(),
        toolset_revision_id: resolved.revision_id.clone(),
        name: tool.alias.clone(),
        description: tool.description.clone(),
        input_schema: tool.input_schema.clone(),
        unit_price: tool.unit_price.clone(),
        pricing_state: pricing_state_for(tool.unit_price.as_deref()),
        budget_required: cost_boundaries_for(authority, "").cost_budgeted(),
        limits: ToolCallLimits {
            server_calls_per_minute: effective.calls_per_minute,
            server_max_concurrency: effective.max_concurrency,
            key_calls_per_minute: tighter(
                effective.per_key_calls_per_minute,
                authority.policy.requests_per_minute,
            ),
            key_max_concurrency: tighter(
                effective.per_key_max_concurrency,
                authority.policy.max_concurrency,
            ),
            timeout_seconds: i64::try_from(DEFAULT_CALL_TIMEOUT.as_secs()).unwrap_or(30),
            request_bytes: MAX_CALL_BODY_BYTES,
            result_bytes: MAX_CALL_BODY_BYTES,
        },
    }
}

fn decode_rest_call(body: &[u8]) -> Result<RestCallRequest, ApiError> {
    if body.len() > MAX_CALL_BODY_BYTES {
        return Err(ApiError::new(
            StatusCode::PAYLOAD_TOO_LARGE,
            "request_too_large",
            "invalid_request_error",
            "The call body exceeds the 1 MiB bound.",
        ));
    }
    oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_CALL_BODY_BYTES,
            max_depth: 64,
            max_nodes: 1 << 16,
        },
    )
    .map_err(|_| {
        ApiError::new(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "invalid_request_error",
            "Supply a tool call JSON object.",
        )
    })?;
    let req: RestCallRequest = oif::decode_strict(body).map_err(|_| {
        ApiError::new(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "invalid_request_error",
            "Supply a tool call JSON object.",
        )
    })?;
    if req.selection.supplied() {
        return Err(ApiError::new(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "invalid_request_error",
            "The registered server determines transport and executable settings.",
        ));
    }
    Ok(req)
}

#[derive(Deserialize)]
pub(crate) struct ListToolsQuery {
    toolset_id: Option<String>,
}

pub(crate) async fn list_tools_handler(
    State(server): State<Arc<McpServer>>,
    headers: HeaderMap,
    Query(query): Query<ListToolsQuery>,
) -> Response {
    let authority = match server.authenticate(&headers, false).await {
        Ok(a) => a,
        Err(err) => return err.into_response(),
    };
    let (_, snapshot) = match server.snapshot() {
        Ok(s) => s,
        Err(err) => return err.into_response(),
    };
    let mut tools = Vec::new();
    if let Some(requested) = query.toolset_id.as_deref().filter(|s| !s.is_empty()) {
        let resolved = match server.resolve_toolset(&authority, &snapshot, requested) {
            Ok(r) => r,
            Err(err) => return err.into_response(),
        };
        if let Some(failure) = resolved.listing_failure() {
            return failure.into_response();
        }
        for tool in &resolved.tools {
            tools.push(describe_tool(&authority, &resolved, tool));
        }
    } else {
        for toolset_id in &authority.policy.allowed_toolsets {
            match server.resolve_toolset(&authority, &snapshot, toolset_id) {
                Ok(resolved) => {
                    for tool in &resolved.tools {
                        tools.push(describe_tool(&authority, &resolved, tool));
                    }
                }
                Err(err) if err.status == StatusCode::SERVICE_UNAVAILABLE => {
                    return err.into_response();
                }
                Err(_) => {}
            }
        }
    }
    json_response(StatusCode::OK, &ListToolsReply { tools })
}

pub(crate) async fn simulate_tool_handler(
    State(server): State<Arc<McpServer>>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let authority = match server.authenticate(&headers, false).await {
        Ok(a) => a,
        Err(err) => return err.into_response(),
    };
    let (_, snapshot) = match server.snapshot() {
        Ok(s) => s,
        Err(err) => return err.into_response(),
    };
    let req = match decode_rest_call(&body) {
        Ok(r) => r,
        Err(err) => return err.into_response(),
    };
    let resolved = match server.resolve_toolset(&authority, &snapshot, &req.toolset_id) {
        Ok(r) => r,
        Err(err) => return err.into_response(),
    };
    let (tool_opt, found) = resolved.lookup(&req.name);
    if let Some(err) = tool_lookup_failure(found) {
        return err.into_response();
    }
    let Some(tool) = tool_opt else {
        return err_tool_not_found().into_response();
    };
    let args = normalized_arguments(req.arguments.as_deref());
    if tool.validate_arguments(&args).is_err() {
        return ApiError::new(
            StatusCode::UNPROCESSABLE_ENTITY,
            "invalid_tool_arguments",
            "invalid_request_error",
            "The arguments do not match the pinned tool schema.",
        )
        .into_response();
    }
    let boundaries = cost_boundaries_for(&authority, "");
    if !boundaries.resolved {
        return err_ledger().into_response();
    }
    if tool.unit_price.is_none() && boundaries.cost_budgeted() {
        return ApiError::new(
            StatusCode::UNPROCESSABLE_ENTITY,
            "tool_unpriced",
            "invalid_request_error",
            "The tool has no price and an enforced budget needs a finite bound, so the call cannot be dispatched.",
        )
        .into_response();
    }
    json_response(
        StatusCode::OK,
        &SimReply {
            configuration_valid: true,
            tool: describe_tool(&authority, &resolved, tool),
            runtime_checks: [
                "live_catalog",
                "credentials",
                "guardrails",
                "budget_balance",
                "rate",
                "concurrency",
            ],
        },
    )
}

pub(crate) async fn call_tool_handler(
    State(server): State<Arc<McpServer>>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let authority = match server.authenticate(&headers, false).await {
        Ok(a) => a,
        Err(err) => return err.into_response(),
    };
    let (release, snapshot) = match server.snapshot() {
        Ok(s) => s,
        Err(err) => return err.into_response(),
    };
    let req = match decode_rest_call(&body) {
        Ok(r) => r,
        Err(err) => return err.into_response(),
    };
    if let Some(err) = call_id_failure(req.call_id.as_deref()) {
        return err.into_response();
    }
    let resolved = match server.resolve_toolset(&authority, &snapshot, &req.toolset_id) {
        Ok(r) => r,
        Err(err) => return err.into_response(),
    };
    let (tool_opt, found) = resolved.lookup(&req.name);
    if let Some(err) = tool_lookup_failure(found) {
        return err.into_response();
    }
    let Some(tool) = tool_opt.cloned() else {
        return err_tool_not_found().into_response();
    };
    let args = normalized_arguments(req.arguments.as_deref());
    if tool.validate_arguments(&args).is_err() {
        return ApiError::new(
            StatusCode::UNPROCESSABLE_ENTITY,
            "invalid_tool_arguments",
            "invalid_request_error",
            "The arguments do not match the pinned tool schema.",
        )
        .into_response();
    }
    let Some(executor) = server.executor.as_ref() else {
        return err_ledger().into_response();
    };
    let release_id = release_id_for(&release, &snapshot);
    let outcome = Box::pin(executor.execute(CallRequest {
        authority,
        approval: None,
        run_id: String::new(),
        ordinal: 0,
        toolset_id: resolved.id.clone(),
        toolset_revision_id: resolved.revision_id.clone(),
        tool: tool.clone(),
        arguments: args,
        release_id,
        call_id: req.call_id.unwrap_or_default(),
        release: Some(release),
        policies: Some(Arc::new(snapshot)),
        bearer_assertion: bearer_token(&headers).unwrap_or_default(),
    }))
    .await;
    write_execution_response(&resolved, &tool, outcome)
}

pub(crate) async fn start_grant_enrollment_handler(
    State(server): State<Arc<McpServer>>,
    Path(server_id): Path<String>,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let authority = match server.authenticate(&headers, false).await {
        Ok(a) => a,
        Err(err) => return err.into_response(),
    };
    if authority.workload_issuer_id.is_none() || authority.end_user_digest.is_empty() {
        return ApiError::new(
            StatusCode::FORBIDDEN,
            "verified_individual_required",
            "permission_error",
            "A verified workload identity with an end user is required.",
        )
        .into_response();
    }
    if !ids::valid(&server_id) {
        return ApiError::new(
            StatusCode::BAD_REQUEST,
            "invalid_server_id",
            "invalid_request_error",
            "Use a server UUID.",
        )
        .into_response();
    }
    let Ok(input) = serde_json::from_slice::<GrantEnrollmentInput>(&body) else {
        return ApiError::new(
            StatusCode::BAD_REQUEST,
            "invalid_request",
            "invalid_request_error",
            "Supply a toolset identifier.",
        )
        .into_response();
    };
    let (_, snapshot) = match server.snapshot() {
        Ok(s) => s,
        Err(err) => return err.into_response(),
    };
    let resolved = match server.resolve_toolset(&authority, &snapshot, &input.toolset_id) {
        Ok(r) => r,
        Err(err) => return err.into_response(),
    };
    let Some(tool) = resolved.tools.iter().find(|t| t.server_id == server_id) else {
        return ApiError::new(
            StatusCode::NOT_FOUND,
            "server_not_found",
            "invalid_request_error",
            "The server was not found in this toolset.",
        )
        .into_response();
    };
    let Some(grants) = server.grants.as_ref() else {
        return ApiError::new(
            StatusCode::SERVICE_UNAVAILABLE,
            "grant_store_unavailable",
            "server_error",
            "Grant enrollment is unavailable.",
        )
        .into_response();
    };
    let Some(bound) = bind_mcp_grant(&authority, tool) else {
        return ApiError::new(
            StatusCode::BAD_REQUEST,
            "oauth_not_configured",
            "invalid_request_error",
            "The server has no personal OAuth configuration.",
        )
        .into_response();
    };
    match grants.start(bound).await {
        Ok(handoff) => json_response(StatusCode::CREATED, &handoff),
        Err(_) => ApiError::new(
            StatusCode::CONFLICT,
            "grant_binding_changed",
            "invalid_request_error",
            "The server changed. Start enrollment again.",
        )
        .into_response(),
    }
}
