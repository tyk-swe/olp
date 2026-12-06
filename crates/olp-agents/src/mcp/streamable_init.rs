use axum::http::{HeaderMap, HeaderValue, StatusCode};
use axum::response::Response;
use olp_domain::authority::Authority;
use olp_routing::View;
use serde::{Deserialize, Serialize};

use crate::auth::bearer_token;
use crate::mcp::messages::{CODE_INVALID_PARAMS, CODE_SERVER_ERROR, Message, negotiate_protocol};
use crate::mcp::response::{RpcErrorData, RpcFailure, write_rpc_failure, write_rpc_result};
use crate::mcp::server::{
    ApiError, McpServer, ResolvedToolset, err_toolset_not_found, release_id_for,
};
use crate::mcp::sessions::{
    Certification, MAX_PER_KEY, SessionBinding, SessionRecord, new_session_id,
};

#[derive(Deserialize)]
struct InitParams {
    #[serde(rename = "protocolVersion")]
    protocol_version: String,
}

#[derive(Serialize)]
struct InitResult<'a> {
    #[serde(rename = "protocolVersion")]
    protocol_version: &'a str,
    capabilities: InitCaps,
    #[serde(rename = "serverInfo")]
    server_info: ServerInfo<'a>,
}

#[derive(Serialize)]
struct InitCaps {
    tools: ToolsCap,
}

#[derive(Serialize)]
struct ToolsCap {
    #[serde(rename = "listChanged")]
    list_changed: bool,
}

#[derive(Serialize)]
struct ServerInfo<'a> {
    name: &'a str,
    version: &'a str,
}

pub(crate) async fn initialize_session(
    server: &McpServer,
    headers: &HeaderMap,
    requested_toolset: Option<&str>,
    authority: &Authority,
    message: &Message,
) -> Response {
    let parsed: Option<InitParams> = message
        .params
        .as_deref()
        .and_then(|raw| serde_json::from_str(raw.get()).ok());
    let Some(params) = parsed.filter(|p| !p.protocol_version.is_empty()) else {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure {
                status: StatusCode::BAD_REQUEST,
                code: CODE_INVALID_PARAMS,
                message: "Supply initialize parameters with a protocol version.".to_owned(),
                data: RpcErrorData {
                    code: "invalid_params".to_owned(),
                    ..RpcErrorData::default()
                },
            },
        );
    };
    let protocol = negotiate_protocol(&params.protocol_version).to_owned();
    let candidate = match create_session_record(
        server,
        headers,
        requested_toolset,
        authority,
        protocol,
    )
    .await
    {
        Ok(rec) => rec,
        Err(refused) => return write_rpc_failure(message.id.as_deref(), &refused),
    };
    let mut resp = write_rpc_result(
        StatusCode::OK,
        message.id.as_deref(),
        &InitResult {
            protocol_version: &candidate.protocol,
            capabilities: InitCaps {
                tools: ToolsCap {
                    list_changed: false,
                },
            },
            server_info: ServerInfo {
                name: "openllmproxy-tools",
                version: "1",
            },
        },
    );
    if let Ok(val) = HeaderValue::from_str(&candidate.id) {
        resp.headers_mut().insert("mcp-session-id", val);
    }
    resp
}

async fn create_session_record(
    server: &McpServer,
    headers: &HeaderMap,
    requested_toolset: Option<&str>,
    authority: &Authority,
    protocol: String,
) -> Result<SessionRecord, Box<RpcFailure>> {
    let (release, snapshot) = server
        .snapshot()
        .map_err(|f| Box::new(RpcFailure::from_api(f.status, CODE_SERVER_ERROR, &f)))?;
    let resolved =
        session_toolset(server, authority, &snapshot, requested_toolset).map_err(|f| {
            if f.code == "tool_definition_changed" {
                Box::new(RpcFailure::from_api(StatusCode::OK, CODE_SERVER_ERROR, &f))
            } else {
                Box::new(RpcFailure::from_api(f.status, CODE_INVALID_PARAMS, &f))
            }
        })?;
    let Some(sessions) = server.sessions.as_ref() else {
        return Err(Box::new(err_session_create_unavailable()));
    };
    let bearer = bearer_token(headers).unwrap_or_default();
    let certifications = server
        .certify_toolset_servers(authority, &resolved, &bearer)
        .await;
    if certifications
        .values()
        .any(|state| *state == Certification::Invalid)
    {
        return Err(Box::new(RpcFailure {
            status: StatusCode::BAD_GATEWAY,
            code: CODE_SERVER_ERROR,
            message: "The upstream MCP server catalog could not be verified, so the session was not opened.".to_owned(),
            data: RpcErrorData {
                code: "upstream_unavailable".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    }
    let candidate = SessionRecord {
        id: new_session_id(),
        binding: SessionBinding::of(authority),
        protocol,
        toolset_id: resolved.id,
        toolset_revision_id: resolved.revision_id,
        release_id: release_id_for(&release, &snapshot),
        certifications,
        initialized: false,
    };
    let created = sessions
        .create(&candidate)
        .await
        .map_err(|_| Box::new(err_session_create_unavailable()))?;
    if !created {
        return Err(Box::new(RpcFailure {
            status: StatusCode::TOO_MANY_REQUESTS,
            code: CODE_SERVER_ERROR,
            message: "This key already has the maximum number of active sessions.".to_owned(),
            data: RpcErrorData {
                code: "session_limit_exceeded".to_owned(),
                limit: MAX_PER_KEY,
                ..RpcErrorData::default()
            },
        }));
    }
    Ok(candidate)
}

fn session_toolset(
    server: &McpServer,
    authority: &Authority,
    snapshot: &View,
    requested: Option<&str>,
) -> Result<ResolvedToolset, ApiError> {
    if let Some(id) = requested.filter(|s| !s.is_empty()) {
        return server.resolve_toolset(authority, snapshot, id);
    }
    let mut resolved = Vec::new();
    for toolset_id in &authority.policy.allowed_toolsets {
        match server.resolve_toolset(authority, snapshot, toolset_id) {
            Ok(candidate) => resolved.push(candidate),
            Err(err) if err.status == StatusCode::SERVICE_UNAVAILABLE => return Err(err),
            Err(_) => {}
        }
    }
    match resolved.len() {
        1 => Ok(resolved.remove(0)),
        0 => Err(err_toolset_not_found()),
        _ => Err(ApiError::new(
            StatusCode::BAD_REQUEST,
            "toolset_id_required",
            "invalid_request_error",
            "This key may use more than one toolset, so select one with the toolset_id query parameter.",
        )),
    }
}

fn err_session_create_unavailable() -> RpcFailure {
    RpcFailure {
        status: StatusCode::SERVICE_UNAVAILABLE,
        code: CODE_SERVER_ERROR,
        message: "A session could not be created, so nothing was dispatched.".to_owned(),
        data: RpcErrorData {
            code: "session_unavailable".to_owned(),
            ..RpcErrorData::default()
        },
    }
}
