use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::{Query, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode};
use axum::response::{IntoResponse, Response};
use olp_domain::authority::Authority;
use olp_domain::oif::Limits;
use serde::Deserialize;

use crate::mcp::messages::{
    self, CODE_INVALID_REQUEST, CODE_METHOD_NOT_FOUND, CODE_NOT_INITIALIZED, CODE_SERVER_ERROR,
    Message, MessageKind,
};
pub use crate::mcp::response::{
    RpcErrorData, RpcFailure, api_failure, write_execution_response, write_rpc_failure,
    write_rpc_result, write_session_execution,
};
use crate::mcp::server::{ExecutionSelection, MAX_CALL_BODY_BYTES, McpServer};
use crate::mcp::session_tools::{
    pinned_toolset, reauthorize_session, session_call_tool, session_list_tools,
    write_session_failure,
};
use crate::mcp::sessions::{SessionBinding, SessionRecord};
use crate::mcp::streamable_init::initialize_session;

#[derive(Deserialize)]
pub(crate) struct StreamableQuery {
    toolset_id: Option<String>,
}

fn accepts_streamable_http(headers: &HeaderMap) -> bool {
    let media = headers
        .get(http::header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .and_then(|ct| ct.split(';').next())
        .map(str::trim)
        .unwrap_or_default()
        .to_ascii_lowercase();
    if media != "application/json" {
        return false;
    }
    let accept = headers
        .get(http::header::ACCEPT)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    accept.is_empty()
        || accept.contains("application/json")
        || accept.contains("text/event-stream")
        || accept.contains("*/*")
}

fn parse_rpc_message(raw: &[u8]) -> Result<Message, i32> {
    let message = messages::parse_message(
        raw,
        Limits {
            max_bytes: MAX_CALL_BODY_BYTES,
            max_depth: 64,
            max_nodes: 1 << 16,
        },
    )?;
    let selection: ExecutionSelection =
        serde_json::from_slice(raw).map_err(|_| CODE_INVALID_REQUEST)?;
    if selection.supplied() {
        return Err(CODE_INVALID_REQUEST);
    }
    Ok(message)
}

pub(crate) async fn serve_streamable_get(
    State(server): State<Arc<McpServer>>,
    headers: HeaderMap,
) -> Response {
    if let Err(failure) = server.authenticate(&headers, true).await {
        return write_rpc_failure(
            None,
            &RpcFailure::from_api(failure.status, CODE_SERVER_ERROR, &failure),
        );
    }
    let mut resp = write_rpc_failure(
        None,
        &RpcFailure {
            status: StatusCode::METHOD_NOT_ALLOWED,
            code: CODE_SERVER_ERROR,
            message: "This endpoint does not offer a standalone event stream.".to_owned(),
            data: RpcErrorData {
                code: "method_not_allowed".to_owned(),
                ..RpcErrorData::default()
            },
        },
    );
    resp.headers_mut().insert(
        http::header::ALLOW,
        HeaderValue::from_static("POST, DELETE"),
    );
    resp
}

pub(crate) async fn serve_streamable_delete(
    State(server): State<Arc<McpServer>>,
    headers: HeaderMap,
) -> Response {
    let has_session = headers.contains_key("mcp-session-id");
    let authority = match server.authenticate(&headers, has_session).await {
        Ok(a) => a,
        Err(failure) => {
            return write_rpc_failure(
                None,
                &RpcFailure::from_api(failure.status, CODE_SERVER_ERROR, &failure),
            );
        }
    };
    let (record, binding) = match require_session(&server, &headers, &authority).await {
        Ok(pair) => pair,
        Err(refused) => return write_rpc_failure(None, &refused),
    };
    let Some(sessions) = server.sessions.as_ref() else {
        return write_rpc_failure(None, &err_session_unavailable());
    };
    match sessions.delete(&record.id, &binding).await {
        Ok(true) => StatusCode::NO_CONTENT.into_response(),
        Ok(false) => write_rpc_failure(None, &err_session_not_found()),
        Err(_) => write_rpc_failure(None, &err_session_unavailable()),
    }
}

fn parse_streamable_body(headers: &HeaderMap, body: &[u8]) -> Result<Message, Box<RpcFailure>> {
    if !accepts_streamable_http(headers) {
        return Err(Box::new(RpcFailure {
            status: StatusCode::NOT_ACCEPTABLE,
            code: CODE_INVALID_REQUEST,
            message: "Send application/json and accept application/json or text/event-stream."
                .to_owned(),
            data: RpcErrorData {
                code: "not_acceptable".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    }
    if body.len() > MAX_CALL_BODY_BYTES {
        return Err(Box::new(RpcFailure {
            status: StatusCode::PAYLOAD_TOO_LARGE,
            code: CODE_INVALID_REQUEST,
            message: "The message exceeds the 1 MiB bound.".to_owned(),
            data: RpcErrorData {
                code: "request_too_large".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    }
    parse_rpc_message(body).map_err(|code| {
        Box::new(RpcFailure {
            status: StatusCode::BAD_REQUEST,
            code,
            message: "Supply one JSON-RPC 2.0 message.".to_owned(),
            data: RpcErrorData {
                code: "invalid_request".to_owned(),
                ..RpcErrorData::default()
            },
        })
    })
}

pub(crate) async fn serve_streamable_http(
    State(server): State<Arc<McpServer>>,
    headers: HeaderMap,
    Query(query): Query<StreamableQuery>,
    body: Bytes,
) -> Response {
    let message = match parse_streamable_body(&headers, &body) {
        Ok(m) => m,
        Err(refused) => return write_rpc_failure(None, &refused),
    };
    let is_init = message.kind != MessageKind::Response && message.method == "initialize";
    let reauth = !is_init && headers.contains_key("mcp-session-id");
    let authority = match server.authenticate(&headers, reauth).await {
        Ok(a) => a,
        Err(failure) => {
            return write_rpc_failure(
                message.id.as_deref(),
                &RpcFailure::from_api(failure.status, CODE_SERVER_ERROR, &failure),
            );
        }
    };
    if is_init {
        if message.id.is_none() {
            return write_rpc_failure(
                None,
                &RpcFailure {
                    status: StatusCode::BAD_REQUEST,
                    code: CODE_INVALID_REQUEST,
                    message: "Initialize requires a request ID.".to_owned(),
                    data: RpcErrorData {
                        code: "invalid_request".to_owned(),
                        ..RpcErrorData::default()
                    },
                },
            );
        }
        return initialize_session(
            &server,
            &headers,
            query.toolset_id.as_deref(),
            &authority,
            &message,
        )
        .await;
    }
    let (record, binding) = match require_session(&server, &headers, &authority).await {
        Ok(pair) => pair,
        Err(refused) => return write_rpc_failure(message.id.as_deref(), &refused),
    };
    if message.kind == MessageKind::Response {
        return StatusCode::ACCEPTED.into_response();
    }
    if message.id.is_none() {
        if message.method == "notifications/initialized"
            && let Some(sessions) = server.sessions.as_ref()
        {
            let _ = sessions.initialize(&record.id, &binding).await;
        }
        return StatusCode::ACCEPTED.into_response();
    }
    Box::pin(serve_session_request(
        &server, &headers, &authority, &record, &message,
    ))
    .await
}

async fn require_session(
    server: &McpServer,
    headers: &HeaderMap,
    authority: &Authority,
) -> Result<(SessionRecord, SessionBinding), Box<RpcFailure>> {
    let binding = SessionBinding::of(authority);
    let Some(sessions) = server.sessions.as_ref() else {
        return Err(Box::new(err_session_unavailable()));
    };
    let session_id = headers
        .get("mcp-session-id")
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    if session_id.is_empty() {
        return Err(Box::new(RpcFailure {
            status: StatusCode::BAD_REQUEST,
            code: CODE_INVALID_REQUEST,
            message: "Supply the session in the Mcp-Session-Id header.".to_owned(),
            data: RpcErrorData {
                code: "session_required".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    }
    let record = sessions
        .access(session_id, &binding)
        .await
        .map_err(|_| Box::new(err_session_unavailable()))?
        .ok_or_else(|| Box::new(err_session_not_found()))?;
    if let Some(proto) = headers
        .get("mcp-protocol-version")
        .and_then(|v| v.to_str().ok())
        .filter(|s| !s.is_empty())
        && proto != record.protocol
    {
        return Err(Box::new(RpcFailure {
            status: StatusCode::BAD_REQUEST,
            code: CODE_INVALID_REQUEST,
            message: "The protocol version does not match the session.".to_owned(),
            data: RpcErrorData {
                code: "protocol_version_mismatch".to_owned(),
                ..RpcErrorData::default()
            },
        }));
    }
    Ok((record, binding))
}

pub fn unsupported_capability(method: &str) -> Option<&'static str> {
    [
        ("sampling/", "sampling"),
        ("elicitation/", "elicitation"),
        ("roots/", "roots"),
        ("resources/", "resources"),
        ("prompts/", "prompts"),
        ("completion/", "completion"),
        ("logging/", "logging"),
        ("tasks/", "tasks"),
    ]
    .into_iter()
    .find_map(|(prefix, cap)| method.starts_with(prefix).then_some(cap))
}

async fn serve_session_request(
    server: &McpServer,
    headers: &HeaderMap,
    authority: &Authority,
    current: &SessionRecord,
    message: &Message,
) -> Response {
    if !current.initialized {
        return write_rpc_failure(
            message.id.as_deref(),
            &RpcFailure {
                status: StatusCode::OK,
                code: CODE_NOT_INITIALIZED,
                message: "Send notifications/initialized before using this session.".to_owned(),
                data: RpcErrorData {
                    code: "session_not_initialized".to_owned(),
                    ..RpcErrorData::default()
                },
            },
        );
    }
    match message.method.as_str() {
        "ping" => {
            let (resolved, _, _) = match pinned_toolset(server, current) {
                Ok(res) => res,
                Err(failure) => {
                    return write_session_failure(server, current, message.id.as_deref(), &failure)
                        .await;
                }
            };
            if let Err(failure) = reauthorize_session(server, authority, current, &resolved) {
                return write_session_failure(server, current, message.id.as_deref(), &failure)
                    .await;
            }
            write_rpc_result(
                StatusCode::OK,
                message.id.as_deref(),
                &serde_json::json!({}),
            )
        }
        "tools/list" => session_list_tools(server, authority, current, message).await,
        "tools/call" => {
            Box::pin(session_call_tool(
                server, headers, authority, current, message,
            ))
            .await
        }
        other => {
            if let Some(cap) = unsupported_capability(other) {
                return write_rpc_failure(
                    message.id.as_deref(),
                    &RpcFailure {
                        status: StatusCode::OK,
                        code: CODE_METHOD_NOT_FOUND,
                        message: format!("The {cap} capability is not supported at this endpoint."),
                        data: RpcErrorData {
                            code: "unsupported_capability".to_owned(),
                            capability: cap.to_owned(),
                            ..RpcErrorData::default()
                        },
                    },
                );
            }
            write_rpc_failure(
                message.id.as_deref(),
                &RpcFailure {
                    status: StatusCode::OK,
                    code: CODE_METHOD_NOT_FOUND,
                    message: "Method not found.".to_owned(),
                    data: RpcErrorData {
                        code: "method_not_found".to_owned(),
                        ..RpcErrorData::default()
                    },
                },
            )
        }
    }
}

fn err_session_unavailable() -> RpcFailure {
    RpcFailure {
        status: StatusCode::SERVICE_UNAVAILABLE,
        code: CODE_SERVER_ERROR,
        message: "The session store is unavailable; retry shortly.".to_owned(),
        data: RpcErrorData {
            code: "session_unavailable".to_owned(),
            ..RpcErrorData::default()
        },
    }
}

fn err_session_not_found() -> RpcFailure {
    RpcFailure {
        status: StatusCode::NOT_FOUND,
        code: CODE_INVALID_REQUEST,
        message: "The session does not exist.".to_owned(),
        data: RpcErrorData {
            code: "session_not_found".to_owned(),
            ..RpcErrorData::default()
        },
    }
}
