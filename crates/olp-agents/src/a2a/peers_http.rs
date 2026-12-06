use std::time::Duration;

use olp_domain::agent::Definition as AgentDefinition;
use olp_platform::egress::{EgressClient, FingerprintConfig, Policy as EgressPolicy};
use olp_protocols::sse::SseDecoder;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use sha2::{Digest, Sha256};
use tokio::sync::mpsc;

use crate::auth::BoxFuture;

use super::peers::{EventReceiver, Peer, PeerError};
use super::protocol::{
    A2A_SPEC_VERSION, A2A_TRANSPORT_JSONRPC, AgentCard, CancelTaskRequest, GetTaskRequest,
    MAX_A2A_RPC_BYTES, SendMessageRequest, StreamEvent, SubscribeToTaskRequest, Task,
    supported_protocol,
};

pub async fn load_card(
    policy: &EgressPolicy,
    definition: &AgentDefinition,
    credential: &[u8],
) -> Result<AgentCard, PeerError> {
    let endpoint = policy
        .validate_endpoint(&definition.endpoint)
        .map_err(|e| PeerError::Card(e.to_string()))?;
    let mut card_url = endpoint.clone();
    card_url.set_path("/.well-known/agent-card.json");
    let client = policy
        .build_client(
            &FingerprintConfig::default(),
            None,
            &[],
            Some(Duration::from_secs(30)),
        )
        .map_err(|e| PeerError::Card(e.to_string()))?;
    let mut builder = client.reqwest_client().get(card_url.as_str());
    if !credential.is_empty() {
        let token = std::str::from_utf8(credential).map_err(|_| PeerError::Credential)?;
        builder = builder.header(http::header::AUTHORIZATION, format!("Bearer {token}"));
    }
    let req = builder
        .build()
        .map_err(|e| PeerError::Card(e.to_string()))?;
    let mut resp = client
        .execute(req)
        .await
        .map_err(|e| PeerError::Card(e.to_string()))?;
    if resp.status() != http::StatusCode::OK {
        return Err(PeerError::Card("card response".to_owned()));
    }
    let mut body = Vec::new();
    while let Some(chunk) = resp
        .chunk()
        .await
        .map_err(|e| PeerError::Card(e.to_string()))?
    {
        if body.len().saturating_add(chunk.len()) > MAX_A2A_RPC_BYTES {
            return Err(PeerError::Card("card size".to_owned()));
        }
        body.extend_from_slice(&chunk);
    }
    let digest = hex::encode(Sha256::digest(&body));
    if digest != definition.card_digest {
        return Err(PeerError::Card("card changed".to_owned()));
    }
    if !supported_protocol(&definition.protocol) {
        return Err(PeerError::Card("unsupported protocol".to_owned()));
    }
    let parsed: AgentCard =
        serde_json::from_slice(&body).map_err(|_| PeerError::Card("invalid card".to_owned()))?;
    let matches = parsed.supported_interfaces.iter().any(|binding| {
        binding.url == definition.endpoint
            && binding.protocol_binding == A2A_TRANSPORT_JSONRPC
            && binding.protocol_version == A2A_SPEC_VERSION
    });
    if !matches {
        return Err(PeerError::Card("interface not declared".to_owned()));
    }
    Ok(parsed)
}

#[derive(Clone)]
pub(crate) struct HttpPeer {
    client: EgressClient,
    endpoint: String,
    credential: String,
    streaming: bool,
}

#[derive(Serialize)]
struct UpstreamRpcRequest<'a, P: Serialize> {
    jsonrpc: &'static str,
    id: &'static str,
    method: &'a str,
    params: &'a P,
}

#[derive(Deserialize)]
struct UpstreamRpcError {
    code: i32,
    message: String,
}

#[derive(Deserialize)]
struct UpstreamRpcResponse {
    result: Option<Box<RawValue>>,
    error: Option<UpstreamRpcError>,
}

impl HttpPeer {
    pub(crate) const fn new(
        client: EgressClient,
        endpoint: String,
        credential: String,
        streaming: bool,
    ) -> Self {
        Self {
            client,
            endpoint,
            credential,
            streaming,
        }
    }

    async fn post_rpc<P: Serialize>(
        &self,
        method: &str,
        params: &P,
        capability: &str,
        accept_sse: bool,
    ) -> Result<reqwest::Response, PeerError> {
        let body = serde_json::to_vec(&UpstreamRpcRequest {
            jsonrpc: "2.0",
            id: "1",
            method,
            params,
        })
        .map_err(|e| PeerError::Transport(e.to_string()))?;
        let mut builder = self
            .client
            .reqwest_client()
            .post(&self.endpoint)
            .header(http::header::CONTENT_TYPE, "application/json")
            .header(
                http::header::ACCEPT,
                if accept_sse {
                    "text/event-stream"
                } else {
                    "application/json"
                },
            )
            .header("A2A-Version", A2A_SPEC_VERSION);
        if !self.credential.is_empty() {
            builder = builder.header(
                http::header::AUTHORIZATION,
                format!("Bearer {}", self.credential),
            );
        }
        if !capability.is_empty() {
            builder = builder.header("X-OLP-Task-Capability", capability);
        }
        let req = builder
            .body(body)
            .build()
            .map_err(|e| PeerError::Transport(e.to_string()))?;
        let resp = self
            .client
            .execute(req)
            .await
            .map_err(|e| PeerError::Transport(e.to_string()))?;
        if resp.status() != http::StatusCode::OK {
            return Err(PeerError::Transport(format!("HTTP {}", resp.status())));
        }
        Ok(resp)
    }

    async fn unary_rpc<P: Serialize, R: serde::de::DeserializeOwned>(
        &self,
        method: &str,
        params: &P,
        capability: &str,
    ) -> Result<R, PeerError> {
        let mut resp = self.post_rpc(method, params, capability, false).await?;
        let mut raw = Vec::new();
        while let Some(chunk) = resp
            .chunk()
            .await
            .map_err(|e| PeerError::Transport(e.to_string()))?
        {
            if raw.len().saturating_add(chunk.len()) > MAX_A2A_RPC_BYTES {
                return Err(PeerError::Transport("upstream response size".to_owned()));
            }
            raw.extend_from_slice(&chunk);
        }
        decode_rpc_result(&raw)
    }

    async fn stream_rpc<P: Serialize + Send + Sync + 'static>(
        &self,
        method: &'static str,
        params: P,
        capability: String,
        require_task_or_message_first: bool,
    ) -> Result<EventReceiver, PeerError> {
        let mut resp = self.post_rpc(method, &params, &capability, true).await?;
        let (tx, rx) = mpsc::channel(16);
        tokio::spawn(async move {
            let mut buf = Vec::new();
            let mut first_seen = false;
            loop {
                match resp.chunk().await {
                    Ok(Some(chunk)) => {
                        buf.extend_from_slice(&chunk);
                        if !drain_sse_frames(
                            &mut buf,
                            &tx,
                            &mut first_seen,
                            require_task_or_message_first,
                        )
                        .await
                        {
                            return;
                        }
                    }
                    Ok(None) => {
                        if !buf.is_empty() {
                            buf.extend_from_slice(b"\n\n");
                            let _ = drain_sse_frames(
                                &mut buf,
                                &tx,
                                &mut first_seen,
                                require_task_or_message_first,
                            )
                            .await;
                        }
                        return;
                    }
                    Err(err) => {
                        let _ = tx.send(Err(PeerError::Transport(err.to_string()))).await;
                        return;
                    }
                }
            }
        });
        Ok(rx)
    }
}

async fn drain_sse_frames(
    buf: &mut Vec<u8>,
    tx: &mpsc::Sender<Result<StreamEvent, PeerError>>,
    first_seen: &mut bool,
    require_task_or_message_first: bool,
) -> bool {
    while let Some(pos) = find_event_boundary(buf) {
        if pos > MAX_A2A_RPC_BYTES {
            let _ = tx.send(Err(PeerError::StreamSize)).await;
            return false;
        }
        let frame_bytes: Vec<u8> = buf.drain(..pos).collect();
        let Ok(mut decoder) = SseDecoder::new(frame_bytes.as_slice(), MAX_A2A_RPC_BYTES) else {
            let _ = tx.send(Err(PeerError::InvalidStream)).await;
            return false;
        };
        let frame = match decoder.next_event() {
            Ok(Some(f)) => f,
            Ok(None) => continue,
            Err(_) => {
                let _ = tx.send(Err(PeerError::StreamSize)).await;
                return false;
            }
        };
        match decode_rpc_result::<StreamEvent>(frame.data.as_bytes()) {
            Ok(ev) => {
                if !*first_seen {
                    *first_seen = true;
                    if require_task_or_message_first
                        && !matches!(ev, StreamEvent::Task(_) | StreamEvent::Message(_))
                    {
                        let _ = tx.send(Err(PeerError::InvalidStream)).await;
                        return false;
                    }
                }
                if tx.send(Ok(ev)).await.is_err() {
                    return false;
                }
            }
            Err(err) => {
                let _ = tx.send(Err(err)).await;
                return false;
            }
        }
    }
    if buf.len() > MAX_A2A_RPC_BYTES {
        let _ = tx.send(Err(PeerError::StreamSize)).await;
        return false;
    }
    true
}

fn find_event_boundary(buf: &[u8]) -> Option<usize> {
    for i in 0..buf.len() {
        if i + 1 < buf.len() && buf[i] == b'\n' && buf[i + 1] == b'\n' {
            return Some(i + 2);
        }
        if i + 3 < buf.len()
            && buf[i] == b'\r'
            && buf[i + 1] == b'\n'
            && buf[i + 2] == b'\r'
            && buf[i + 3] == b'\n'
        {
            return Some(i + 4);
        }
    }
    None
}

fn decode_rpc_result<T: serde::de::DeserializeOwned>(raw: &[u8]) -> Result<T, PeerError> {
    let envelope: UpstreamRpcResponse =
        serde_json::from_slice(raw).map_err(|_| PeerError::InvalidStream)?;
    if let Some(err) = envelope.error {
        if err.code == -32002 {
            return Err(PeerError::TaskNotCancelable);
        }
        return Err(PeerError::Transport(err.message));
    }
    let result = envelope.result.ok_or(PeerError::InvalidStream)?;
    serde_json::from_str(result.get()).map_err(|_| PeerError::InvalidStream)
}

impl Peer for HttpPeer {
    fn streaming(&self) -> bool {
        self.streaming
    }

    fn send<'a>(
        &'a self,
        request: &'a SendMessageRequest,
        capability: &'a str,
    ) -> BoxFuture<'a, Result<StreamEvent, PeerError>> {
        Box::pin(async move { self.unary_rpc("SendMessage", request, capability).await })
    }

    fn stream(
        &self,
        request: SendMessageRequest,
        capability: String,
    ) -> BoxFuture<'_, Result<EventReceiver, PeerError>> {
        let first_task_or_msg = request
            .message
            .as_ref()
            .is_some_and(|m| m.task_id.is_empty());
        Box::pin(async move {
            self.stream_rpc(
                "SendStreamingMessage",
                request,
                capability,
                first_task_or_msg,
            )
            .await
        })
    }

    fn get<'a>(&'a self, request: &'a GetTaskRequest) -> BoxFuture<'a, Result<Task, PeerError>> {
        Box::pin(async move { self.unary_rpc("GetTask", request, "").await })
    }

    fn cancel<'a>(
        &'a self,
        request: &'a CancelTaskRequest,
    ) -> BoxFuture<'a, Result<Task, PeerError>> {
        Box::pin(async move { self.unary_rpc("CancelTask", request, "").await })
    }

    fn subscribe(
        &self,
        request: SubscribeToTaskRequest,
    ) -> BoxFuture<'_, Result<EventReceiver, PeerError>> {
        Box::pin(async move {
            self.stream_rpc("SubscribeToTask", request, String::new(), false)
                .await
        })
    }
}
