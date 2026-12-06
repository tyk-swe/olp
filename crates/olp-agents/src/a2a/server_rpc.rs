use std::sync::Arc;

use axum::body::{Body, Bytes};
use axum::extract::{Path, RawQuery, State};
use axum::http::{Extensions, HeaderMap, StatusCode, header};
use axum::response::{IntoResponse, Response};
use futures_util::stream;
use olp_domain::ids::valid as valid_id;
use olp_runtime::Release;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use tokio::sync::mpsc;

use crate::auth::bearer_token;

use super::executor::{AgentCall, AgentExecutor, AgentFailure, CallRevalidator};
use super::protocol::{
    CancelTaskRequest, GetTaskRequest, MAX_A2A_RPC_BYTES, SendMessageRequest, StreamEvent,
    SubscribeToTaskRequest, Task, request_protocol,
};
use super::server::{A2aServer, StreamRevalidator, json_error, remote_ip_from, status_error};

#[derive(Deserialize)]
struct RpcRequest {
    #[serde(default)]
    jsonrpc: String,
    #[serde(default)]
    id: Option<Box<RawValue>>,
    #[serde(default)]
    method: String,
    #[serde(default)]
    params: Option<Box<RawValue>>,
}

#[derive(Serialize)]
struct RpcResponse<'a> {
    jsonrpc: &'static str,
    id: &'a RawValue,
    #[serde(skip_serializing_if = "Option::is_none")]
    result: Option<Box<RawValue>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<RpcError>,
}

#[derive(Serialize)]
struct RpcError {
    code: i32,
    message: String,
}

enum Command {
    Send {
        params: Box<SendMessageRequest>,
        streaming: bool,
    },
    Get(GetTaskRequest),
    Cancel(CancelTaskRequest),
    Subscribe(SubscribeToTaskRequest),
}

enum DecodeError {
    MethodNotDeclared,
    InvalidParams,
}

pub(crate) async fn handle_rpc(
    State(server): State<Arc<A2aServer>>,
    Path(agent_id): Path<String>,
    RawQuery(raw_query): RawQuery,
    headers: HeaderMap,
    extensions: Extensions,
    body: Bytes,
) -> Response {
    let remote_ip = remote_ip_from(&extensions);
    let (authority, revision, release) = match server.resolve(&agent_id, &headers, remote_ip).await
    {
        Ok(res) => res,
        Err(status) => return status_error(status),
    };
    let query_ver = query_param(raw_query.as_deref(), "A2A-Version");
    let Some(version) = request_protocol(&headers, query_ver.as_deref()) else {
        return json_error(
            StatusCode::BAD_REQUEST,
            "unsupported_a2a_version",
            "Unsupported A2A version",
        );
    };
    if !is_json_content_type(&headers) {
        return json_error(
            StatusCode::UNSUPPORTED_MEDIA_TYPE,
            "unsupported_binding",
            "Unsupported binding",
        );
    }
    if body.len() > MAX_A2A_RPC_BYTES {
        return rpc_fail(None, -32600, "Request payload validation error");
    }
    let Ok(request) = serde_json::from_slice::<RpcRequest>(&body) else {
        return rpc_fail(None, -32700, "Invalid JSON payload");
    };
    let Some(req_id) = request.id.as_deref().filter(|id| valid_request_id(id)) else {
        return rpc_fail(None, -32600, "Request payload validation error");
    };
    let Some(params_raw) = request.params.as_deref() else {
        return rpc_fail(Some(req_id), -32600, "Request payload validation error");
    };
    if request.jsonrpc != "2.0" || request.method.is_empty() {
        return rpc_fail(Some(req_id), -32600, "Request payload validation error");
    }
    let command = match decode_command(&request.method, params_raw) {
        Ok(cmd) => cmd,
        Err(DecodeError::MethodNotDeclared) => {
            return rpc_fail(Some(req_id), -32601, "Method not found");
        }
        Err(DecodeError::InvalidParams) => {
            return rpc_fail(Some(req_id), -32602, "Invalid parameters");
        }
    };
    let assertion = bearer_token(&headers).unwrap_or_default();
    let revalidate = server.runtime.as_ref().map(|rt| {
        Arc::new(StreamRevalidator {
            runtime: Arc::clone(rt),
            headers: headers.clone(),
            remote_ip,
            trusted_proxies: server.trusted_proxies.clone(),
            authority: authority.clone(),
        }) as Arc<dyn CallRevalidator>
    });
    let call = AgentCall {
        authority,
        publication: revision,
        revisions: release.routing().agent_publications().to_vec(),
        release_id: release_affinity(&release),
        version: version.to_owned(),
        assertion,
        revalidate,
    };
    Box::pin(dispatch_command(&server.executor, req_id, call, command)).await
}

async fn dispatch_command(
    executor: &AgentExecutor,
    req_id: &RawValue,
    call: AgentCall,
    command: Command,
) -> Response {
    match command {
        Command::Send {
            params,
            streaming: false,
        } => match executor.send(&call, *params).await {
            Ok(event) => reply_event(req_id, &event),
            Err(err) => rpc_reply(req_id, None, Some(rpc_failure(&err))),
        },
        Command::Send {
            params,
            streaming: true,
        } => match executor.send_stream(call, *params).await {
            Ok((first, rest)) => sse_stream_response(req_id.to_owned(), &first, rest),
            Err(err) => rpc_reply(req_id, None, Some(rpc_failure(&err))),
        },
        Command::Get(params) => reply_task(req_id, executor.get(&call, params).await),
        Command::Cancel(params) => reply_task(req_id, executor.cancel(&call, params).await),
        Command::Subscribe(params) => match executor.subscribe(call, params).await {
            Ok((first, rest)) => sse_stream_response(req_id.to_owned(), &first, rest),
            Err(err) => rpc_reply(req_id, None, Some(rpc_failure(&err))),
        },
    }
}

fn sse_stream_response(
    req_id: Box<RawValue>,
    first: &StreamEvent,
    rest: mpsc::Receiver<Result<StreamEvent, AgentFailure>>,
) -> Response {
    let first_frame = encode_sse_event(&req_id, first);
    let byte_stream = stream::unfold(
        (Some(first_frame), rest, req_id, false),
        |(mut pending, mut rx, id, mut terminated)| async move {
            if let Some(frame) = pending.take() {
                let stop_after = !frame.1;
                return Some((
                    Ok::<Bytes, std::io::Error>(frame.0),
                    (None, rx, id, stop_after),
                ));
            }
            if terminated {
                return None;
            }
            let item = rx.recv().await?;
            let frame = match item {
                Ok(ev) => {
                    let (bytes, keep_going) = encode_sse_event(&id, &ev);
                    if !keep_going {
                        terminated = true;
                    }
                    bytes
                }
                Err(err) => {
                    terminated = true;
                    encode_sse_failure(&id, &rpc_failure(&err).message)
                }
            };
            Some((Ok(frame), (None, rx, id, terminated)))
        },
    );
    Response::builder()
        .status(StatusCode::OK)
        .header(header::CONTENT_TYPE, "text/event-stream")
        .header(header::CACHE_CONTROL, "no-store")
        .header("X-Accel-Buffering", "no")
        .body(Body::from_stream(byte_stream))
        .unwrap_or_else(|_| StatusCode::INTERNAL_SERVER_ERROR.into_response())
}

fn encode_sse_event(id: &RawValue, event: &StreamEvent) -> (Bytes, bool) {
    let Ok(result) = serde_json::value::to_raw_value(event) else {
        return (encode_sse_failure(id, "Invalid upstream stream"), false);
    };
    let Ok(payload) = serde_json::to_vec(&RpcResponse {
        jsonrpc: "2.0",
        id,
        result: Some(result),
        error: None,
    }) else {
        return (encode_sse_failure(id, "Invalid upstream stream"), false);
    };
    if payload.len() + 8 > MAX_A2A_RPC_BYTES {
        return (
            encode_sse_failure(id, "Stream event exceeds one MiB"),
            false,
        );
    }
    let mut frame = Vec::with_capacity(payload.len() + 8);
    frame.extend_from_slice(b"data: ");
    frame.extend_from_slice(&payload);
    frame.extend_from_slice(b"\n\n");
    (Bytes::from(frame), true)
}

fn encode_sse_failure(id: &RawValue, message: &str) -> Bytes {
    let payload = serde_json::to_vec(&RpcResponse {
        jsonrpc: "2.0",
        id,
        result: None,
        error: Some(RpcError {
            code: -32603,
            message: message.to_owned(),
        }),
    })
    .unwrap_or_default();
    let mut frame = Vec::with_capacity(payload.len() + 8);
    frame.extend_from_slice(b"data: ");
    frame.extend_from_slice(&payload);
    frame.extend_from_slice(b"\n\n");
    Bytes::from(frame)
}

fn decode_command(method: &str, params: &RawValue) -> Result<Command, DecodeError> {
    let raw = params.get();
    match method {
        "SendMessage" | "SendStreamingMessage" => {
            let parsed: SendMessageRequest =
                serde_json::from_str(raw).map_err(|_| DecodeError::InvalidParams)?;
            Ok(Command::Send {
                params: Box::new(parsed),
                streaming: method == "SendStreamingMessage",
            })
        }
        "GetTask" => serde_json::from_str(raw)
            .map(Command::Get)
            .map_err(|_| DecodeError::InvalidParams),
        "CancelTask" => serde_json::from_str(raw)
            .map(Command::Cancel)
            .map_err(|_| DecodeError::InvalidParams),
        "SubscribeToTask" => serde_json::from_str(raw)
            .map(Command::Subscribe)
            .map_err(|_| DecodeError::InvalidParams),
        _ => Err(DecodeError::MethodNotDeclared),
    }
}

fn release_affinity(release: &Release) -> String {
    if valid_id(&release.id) {
        return release.id.clone();
    }
    release.routing().generation().id.clone()
}

fn reply_event(id: &RawValue, event: &StreamEvent) -> Response {
    match serde_json::value::to_raw_value(event) {
        Ok(raw) => rpc_reply(id, Some(raw), None),
        Err(_) => rpc_reply(id, None, Some(rpc_failure(&AgentFailure::Internal))),
    }
}

fn reply_task(id: &RawValue, task: Result<Task, AgentFailure>) -> Response {
    match task {
        Ok(t) => match serde_json::value::to_raw_value(&t) {
            Ok(raw) => rpc_reply(id, Some(raw), None),
            Err(_) => rpc_reply(id, None, Some(rpc_failure(&AgentFailure::Internal))),
        },
        Err(err) => rpc_reply(id, None, Some(rpc_failure(&err))),
    }
}

fn rpc_failure(err: &AgentFailure) -> RpcError {
    let code = match err {
        AgentFailure::InvalidParameters => -32602,
        AgentFailure::TaskNotFound => -32001,
        AgentFailure::UnboundedWork | AgentFailure::TaskLimit | AgentFailure::RateLimit => -32002,
        AgentFailure::Revoked
        | AgentFailure::Credential
        | AgentFailure::Internal
        | AgentFailure::Streaming
        | AgentFailure::InvalidStream
        | AgentFailure::StreamSize => -32603,
    };
    RpcError {
        code,
        message: err.to_string(),
    }
}

fn rpc_fail(id: Option<&RawValue>, code: i32, message: &str) -> Response {
    let null_id = RawValue::from_string("null".to_owned());
    let id_ref = match (id, &null_id) {
        (Some(v), _) => v,
        (None, Ok(n)) => n.as_ref(),
        (None, Err(_)) => return StatusCode::INTERNAL_SERVER_ERROR.into_response(),
    };
    rpc_reply(
        id_ref,
        None,
        Some(RpcError {
            code,
            message: message.to_owned(),
        }),
    )
}

fn rpc_reply(id: &RawValue, result: Option<Box<RawValue>>, error: Option<RpcError>) -> Response {
    let Ok(body) = serde_json::to_vec(&RpcResponse {
        jsonrpc: "2.0",
        id,
        result,
        error,
    }) else {
        return StatusCode::INTERNAL_SERVER_ERROR.into_response();
    };
    Response::builder()
        .status(StatusCode::OK)
        .header(header::CONTENT_TYPE, "application/json")
        .header(header::CACHE_CONTROL, "no-store")
        .body(Body::from(body))
        .unwrap_or_else(|_| StatusCode::INTERNAL_SERVER_ERROR.into_response())
}

fn valid_request_id(id: &RawValue) -> bool {
    let raw = id.get().trim();
    if raw.is_empty() || raw == "null" {
        return false;
    }
    if serde_json::from_str::<String>(raw).is_ok() {
        return true;
    }
    serde_json::from_str::<serde_json::Number>(raw).is_ok()
}

fn is_json_content_type(headers: &HeaderMap) -> bool {
    headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .and_then(|s| s.split(';').next())
        .is_some_and(|media| media.trim().eq_ignore_ascii_case("application/json"))
}

fn query_param(query: Option<&str>, key: &str) -> Option<String> {
    let query = query?;
    for pair in query.split('&') {
        let mut parts = pair.splitn(2, '=');
        if parts.next() == Some(key) {
            return Some(parts.next().unwrap_or("").to_owned());
        }
    }
    None
}
