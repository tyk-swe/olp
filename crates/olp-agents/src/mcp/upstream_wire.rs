use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use olp_domain::oif::Limits;
use olp_platform::egress::{EgressClient, FingerprintConfig, Policy as EgressPolicy};
use olp_protocols::sse::SseDecoder;
use olp_routing::McpTransport;
use serde_json::value::RawValue;
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::sync::Mutex;

use crate::auth::BoxFuture;
use crate::mcp::messages::{self, MessageKind, RpcRequest};
use crate::mcp::stdio::StdioProcess;
use crate::mcp::upstream::{
    MAX_UPSTREAM_BODY_BYTES, TransportOptions, Upstream, UpstreamError, WireConnection,
    finish_transport, matching_reply,
};

pub async fn dial_transport(
    policy: &EgressPolicy,
    endpoint: &str,
    credential: &[u8],
    opts: TransportOptions,
) -> Result<Box<dyn Upstream>, UpstreamError> {
    if opts.client_name.is_empty() || opts.timeout.is_zero() {
        return Err(UpstreamError::Transport);
    }
    if opts.transport == McpTransport::Stdio {
        return dial_stdio(&opts).await;
    }
    let validated = policy
        .validate_endpoint(endpoint)
        .map_err(|_| UpstreamError::Transport)?;
    let client = policy
        .build_client(&FingerprintConfig::default(), None, &[], Some(opts.timeout))
        .map_err(|_| UpstreamError::Transport)?;
    let token = String::from_utf8(credential.to_vec()).map_err(|_| UpstreamError::Transport)?;
    let wire = Box::new(HttpWire {
        client,
        endpoint: validated.to_string(),
        token,
        session: Mutex::new(String::new()),
        list_changed: AtomicBool::new(false),
    });
    finish_transport(wire, &opts).await
}

async fn dial_stdio(opts: &TransportOptions) -> Result<Box<dyn Upstream>, UpstreamError> {
    let Some(starter) = opts.executables.as_ref() else {
        return Err(UpstreamError::Transport);
    };
    let Some(binding) = opts.stdio.as_ref() else {
        return Err(UpstreamError::Transport);
    };
    let mut proc = starter
        .start(binding, opts.timeout)
        .await
        .map_err(|_| UpstreamError::Transport)?;
    let stdin = proc.stdin.take().ok_or(UpstreamError::Transport)?;
    let stdout = proc.stdout.take().ok_or(UpstreamError::Transport)?;
    let wire = Box::new(StdioWire {
        state: Mutex::new(StdioWireState {
            stdin,
            stdout: BufReader::new(stdout),
            process: proc,
        }),
        list_changed: AtomicBool::new(false),
    });
    finish_transport(wire, opts).await
}

pub struct HttpWire {
    client: EgressClient,
    endpoint: String,
    token: String,
    session: Mutex<String>,
    list_changed: AtomicBool,
}

impl HttpWire {
    fn observe_notification(&self, raw: &[u8]) {
        if let Ok(note) = messages::parse_message(
            raw,
            Limits {
                max_bytes: MAX_UPSTREAM_BODY_BYTES,
                max_depth: 64,
                max_nodes: 1 << 16,
            },
        ) && note.kind == MessageKind::Notification
            && note.method == "notifications/tools/list_changed"
        {
            self.list_changed.store(true, Ordering::Relaxed);
        }
    }

    async fn read_http_reply(
        &self,
        resp: &mut reqwest::Response,
        id: i64,
        method: &str,
    ) -> Result<Vec<u8>, UpstreamError> {
        let media = resp
            .headers()
            .get(http::header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .and_then(|ct| ct.split(';').next())
            .map(str::trim)
            .unwrap_or_default()
            .to_ascii_lowercase();
        let mut raw = Vec::new();
        while let Some(chunk) = resp.chunk().await.map_err(|_| UpstreamError::Transport)? {
            if raw.len().saturating_add(chunk.len()) > MAX_UPSTREAM_BODY_BYTES {
                return Err(UpstreamError::Transport);
            }
            raw.extend_from_slice(&chunk);
        }
        if media == "application/json" {
            return Ok(raw);
        }
        if media != "text/event-stream" {
            return Err(UpstreamError::Transport);
        }
        let limit = if method == "tools/call" {
            MAX_UPSTREAM_BODY_BYTES
        } else {
            128 << 10
        };
        let mut decoder =
            SseDecoder::new(raw.as_slice(), limit).map_err(|_| UpstreamError::Transport)?;
        while let Some(frame) = decoder.next_event().map_err(|_| UpstreamError::Transport)? {
            let bytes = frame.data.as_bytes();
            if matching_reply(bytes, id).is_some() {
                return Ok(bytes.to_vec());
            }
            self.observe_notification(bytes);
        }
        Err(UpstreamError::Transport)
    }
}

impl WireConnection for HttpWire {
    fn exchange<'a>(
        &'a self,
        protocol: &'a str,
        id: i64,
        method: &'a str,
        params: Option<Box<RawValue>>,
    ) -> BoxFuture<'a, Result<Vec<u8>, UpstreamError>> {
        Box::pin(async move {
            let req_id = if id == 0 {
                None
            } else {
                Some(RawValue::from_string(id.to_string()).map_err(|_| UpstreamError::Transport)?)
            };
            let body = serde_json::to_vec(&RpcRequest {
                jsonrpc: "2.0".to_owned(),
                id: req_id,
                method: method.to_owned(),
                params,
            })
            .map_err(|_| UpstreamError::Transport)?;

            let session = self.session.lock().await.clone();
            let mut builder = self
                .client
                .reqwest_client()
                .post(&self.endpoint)
                .header(http::header::CONTENT_TYPE, "application/json")
                .header(http::header::ACCEPT, "application/json, text/event-stream");
            if !self.token.is_empty() {
                builder = builder.header(
                    http::header::AUTHORIZATION,
                    format!("Bearer {}", self.token),
                );
            }
            if !session.is_empty() {
                builder = builder.header("Mcp-Session-Id", session);
            }
            if !protocol.is_empty() {
                builder = builder.header("MCP-Protocol-Version", protocol);
            }
            let req = builder
                .body(body)
                .build()
                .map_err(|_| UpstreamError::Transport)?;
            let mut resp = self
                .client
                .execute(req)
                .await
                .map_err(|_| UpstreamError::Transport)?;
            let status = resp.status();
            if id == 0 {
                return if matches!(status.as_u16(), 200 | 202 | 204) {
                    Ok(Vec::new())
                } else {
                    Err(UpstreamError::Transport)
                };
            }
            if status != http::StatusCode::OK {
                return Err(UpstreamError::Transport);
            }
            if method == "initialize"
                && let Some(sid) = resp
                    .headers()
                    .get("mcp-session-id")
                    .and_then(|v| v.to_str().ok())
            {
                if sid.len() > 256 || sid.contains(['\r', '\n', '\0']) {
                    return Err(UpstreamError::Transport);
                }
                *self.session.lock().await = sid.to_owned();
            }
            self.read_http_reply(&mut resp, id, method).await
        })
    }

    fn changed(&self) -> bool {
        self.list_changed.load(Ordering::Relaxed)
    }

    fn close<'a>(&'a self, protocol: &'a str) -> BoxFuture<'a, ()> {
        Box::pin(async move {
            let session = self.session.lock().await.clone();
            if session.is_empty() {
                return;
            }
            let mut builder = self.client.reqwest_client().delete(&self.endpoint);
            if !self.token.is_empty() {
                builder = builder.header(
                    http::header::AUTHORIZATION,
                    format!("Bearer {}", self.token),
                );
            }
            builder = builder.header("Mcp-Session-Id", session);
            if !protocol.is_empty() {
                builder = builder.header("MCP-Protocol-Version", protocol);
            }
            if let Ok(req) = builder.build() {
                let _ = tokio::time::timeout(Duration::from_millis(500), self.client.execute(req))
                    .await;
            }
        })
    }
}

struct StdioWireState {
    stdin: tokio::process::ChildStdin,
    stdout: BufReader<tokio::process::ChildStdout>,
    process: StdioProcess,
}

pub struct StdioWire {
    state: Mutex<StdioWireState>,
    list_changed: AtomicBool,
}

impl WireConnection for StdioWire {
    fn exchange<'a>(
        &'a self,
        _protocol: &'a str,
        id: i64,
        method: &'a str,
        params: Option<Box<RawValue>>,
    ) -> BoxFuture<'a, Result<Vec<u8>, UpstreamError>> {
        Box::pin(async move {
            let mut state = self.state.lock().await;
            let req_id = if id == 0 {
                None
            } else {
                Some(RawValue::from_string(id.to_string()).map_err(|_| UpstreamError::Transport)?)
            };
            let mut line = serde_json::to_vec(&RpcRequest {
                jsonrpc: "2.0".to_owned(),
                id: req_id,
                method: method.to_owned(),
                params,
            })
            .map_err(|_| UpstreamError::Transport)?;
            line.push(b'\n');
            state
                .stdin
                .write_all(&line)
                .await
                .map_err(|_| UpstreamError::Transport)?;
            state
                .stdin
                .flush()
                .await
                .map_err(|_| UpstreamError::Transport)?;
            if id == 0 {
                return Ok(Vec::new());
            }
            let expected = id.to_string();
            loop {
                let mut buf = Vec::new();
                let n = state
                    .stdout
                    .read_until(b'\n', &mut buf)
                    .await
                    .map_err(|_| UpstreamError::Transport)?;
                if n == 0 || buf.len() > MAX_UPSTREAM_BODY_BYTES {
                    return Err(UpstreamError::Transport);
                }
                let parsed = messages::parse_message(
                    &buf,
                    Limits {
                        max_bytes: MAX_UPSTREAM_BODY_BYTES,
                        max_depth: 64,
                        max_nodes: 1 << 16,
                    },
                )
                .map_err(|_| UpstreamError::Transport)?;
                match parsed.kind {
                    MessageKind::Notification
                        if parsed.method == "notifications/tools/list_changed" =>
                    {
                        self.list_changed.store(true, Ordering::Relaxed);
                    }
                    MessageKind::Response
                        if parsed.id.as_deref().map(RawValue::get) == Some(&expected) =>
                    {
                        return Ok(buf);
                    }
                    _ => return Err(UpstreamError::Transport),
                }
            }
        })
    }

    fn changed(&self) -> bool {
        self.list_changed.load(Ordering::Relaxed)
    }

    fn close<'a>(&'a self, _protocol: &'a str) -> BoxFuture<'a, ()> {
        Box::pin(async move {
            let mut state = self.state.lock().await;
            state.process.close().await;
        })
    }
}
