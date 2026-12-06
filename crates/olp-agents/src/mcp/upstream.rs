use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::{AtomicI64, Ordering};
use std::time::Duration;

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use olp_domain::oif::{self, Limits};
use olp_platform::egress::Policy as EgressPolicy;
use olp_routing::{McpStdioBinding, McpTool, McpTransport};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use serde_json::value::RawValue;
use thiserror::Error;

use crate::auth::BoxFuture;
use crate::mcp::messages::{self, Message, MessageKind};
use crate::mcp::stdio::ExecutableStarter;
pub use crate::mcp::upstream_certify::{certify_catalog, certify_options};
pub use crate::mcp::upstream_wire::dial_transport;

pub const MAX_UPSTREAM_BODY_BYTES: usize = 1 << 20;

#[derive(Debug, Error)]
pub enum UpstreamError {
    #[error("upstream MCP transport failed")]
    Transport,
    #[error("upstream MCP certification failed")]
    Certification,
}

#[derive(Clone)]
pub struct TransportOptions {
    pub stdio: Option<McpStdioBinding>,
    pub executables: Option<Arc<dyn ExecutableStarter>>,
    pub client_name: String,
    pub timeout: Duration,
    pub transport: McpTransport,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ListedTool {
    pub name: String,
    #[serde(default)]
    pub description: String,
    #[serde(rename = "inputSchema")]
    pub input_schema: Box<RawValue>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct ToolList {
    pub tools: Option<Vec<ListedTool>>,
    #[serde(default, rename = "nextCursor")]
    pub next_cursor: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ToolContent {
    pub kind: String,
    pub text: String,
    pub data: String,
    pub mime_type: String,
}

impl Serialize for ToolContent {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        if self.kind == "text" {
            #[derive(Serialize)]
            struct TextPart<'a> {
                #[serde(rename = "type")]
                kind: &'a str,
                text: &'a str,
            }
            TextPart {
                kind: &self.kind,
                text: &self.text,
            }
            .serialize(serializer)
        } else {
            #[derive(Serialize)]
            struct MediaPart<'a> {
                #[serde(rename = "type")]
                kind: &'a str,
                data: &'a str,
                #[serde(rename = "mimeType")]
                mime_type: &'a str,
            }
            MediaPart {
                kind: &self.kind,
                data: &self.data,
                mime_type: &self.mime_type,
            }
            .serialize(serializer)
        }
    }
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct ToolResult {
    pub content: Vec<ToolContent>,
    #[serde(rename = "structuredContent", skip_serializing_if = "Option::is_none")]
    pub structured_content: Option<Box<RawValue>>,
    #[serde(rename = "isError", skip_serializing_if = "is_false")]
    pub is_error: bool,
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if"
)]
const fn is_false(v: &bool) -> bool {
    !*v
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Catalog {
    pub protocol_version: String,
    pub tools: Vec<McpTool>,
    pub digest: String,
}

pub trait Upstream: Send + Sync {
    fn protocol(&self) -> &str;
    fn list_tools<'a>(&'a self, cursor: &'a str) -> BoxFuture<'a, Result<ToolList, UpstreamError>>;
    fn call_tool<'a>(
        &'a self,
        name: &'a str,
        arguments: &'a [u8],
    ) -> BoxFuture<'a, Result<ToolResult, UpstreamError>>;
    fn list_changed(&self) -> bool;
    fn close(&self) -> BoxFuture<'_, ()>;
}

pub trait UpstreamDialer: Send + Sync {
    fn dial<'a>(
        &'a self,
        endpoint: &'a str,
        credential: &'a [u8],
        options: TransportOptions,
    ) -> BoxFuture<'a, Result<Box<dyn Upstream>, UpstreamError>>;
}

pub struct PolicyDialer {
    policy: EgressPolicy,
    executables: Option<Arc<dyn ExecutableStarter>>,
}

impl PolicyDialer {
    pub fn new(policy: EgressPolicy, executables: Option<Arc<dyn ExecutableStarter>>) -> Self {
        Self {
            policy,
            executables,
        }
    }
}

impl UpstreamDialer for PolicyDialer {
    fn dial<'a>(
        &'a self,
        endpoint: &'a str,
        credential: &'a [u8],
        mut options: TransportOptions,
    ) -> BoxFuture<'a, Result<Box<dyn Upstream>, UpstreamError>> {
        if options.executables.is_none() {
            options.executables.clone_from(&self.executables);
        }
        Box::pin(async move { dial_transport(&self.policy, endpoint, credential, options).await })
    }
}

pub(crate) trait WireConnection: Send + Sync {
    fn exchange<'a>(
        &'a self,
        protocol: &'a str,
        id: i64,
        method: &'a str,
        params: Option<Box<RawValue>>,
    ) -> BoxFuture<'a, Result<Vec<u8>, UpstreamError>>;
    fn changed(&self) -> bool;
    fn close<'a>(&'a self, protocol: &'a str) -> BoxFuture<'a, ()>;
}

struct Transport {
    wire: Box<dyn WireConnection>,
    protocol: String,
    next_id: AtomicI64,
}

pub(crate) async fn finish_transport(
    wire: Box<dyn WireConnection>,
    opts: &TransportOptions,
) -> Result<Box<dyn Upstream>, UpstreamError> {
    #[derive(Serialize)]
    struct InitParams<'a> {
        #[serde(rename = "protocolVersion")]
        protocol_version: &'a str,
        capabilities: HashMap<&'static str, Value>,
        #[serde(rename = "clientInfo")]
        client_info: ClientInfo<'a>,
    }
    #[derive(Serialize)]
    struct ClientInfo<'a> {
        name: &'a str,
        version: &'a str,
    }
    #[derive(Deserialize)]
    struct InitReply {
        #[serde(rename = "protocolVersion")]
        protocol: String,
        capabilities: InitCaps,
    }
    #[derive(Deserialize)]
    struct InitCaps {
        tools: Option<Box<RawValue>>,
    }

    let params = serde_json::value::to_raw_value(&InitParams {
        protocol_version: messages::SUPPORTED_PROTOCOLS[0],
        capabilities: HashMap::new(),
        client_info: ClientInfo {
            name: &opts.client_name,
            version: "1",
        },
    })
    .map_err(|_| UpstreamError::Transport)?;

    let reply_raw = wire
        .exchange("", 1, "initialize", Some(params))
        .await
        .map_err(|_| UpstreamError::Transport)?;
    let init: InitReply = match decode_result(&reply_raw, 1) {
        Ok(val) => val,
        Err(err) => {
            wire.close("").await;
            return Err(err);
        }
    };
    let has_tools = init
        .capabilities
        .tools
        .as_deref()
        .is_some_and(|raw| !raw.get().is_empty() && raw.get() != "null");
    if !messages::SUPPORTED_PROTOCOLS.contains(&init.protocol.as_str()) || !has_tools {
        wire.close(&init.protocol).await;
        return Err(UpstreamError::Transport);
    }
    if wire
        .exchange(&init.protocol, 0, "notifications/initialized", None)
        .await
        .is_err()
    {
        wire.close(&init.protocol).await;
        return Err(UpstreamError::Transport);
    }
    Ok(Box::new(Transport {
        wire,
        protocol: init.protocol,
        next_id: AtomicI64::new(1),
    }))
}

impl Upstream for Transport {
    fn protocol(&self) -> &str {
        &self.protocol
    }

    fn list_tools<'a>(&'a self, cursor: &'a str) -> BoxFuture<'a, Result<ToolList, UpstreamError>> {
        Box::pin(async move {
            #[derive(Serialize)]
            struct Params<'a> {
                #[serde(skip_serializing_if = "str::is_empty")]
                cursor: &'a str,
            }
            let id = self.next_id.fetch_add(1, Ordering::Relaxed) + 1;
            let params = serde_json::value::to_raw_value(&Params { cursor })
                .map_err(|_| UpstreamError::Transport)?;
            let raw = self
                .wire
                .exchange(&self.protocol, id, "tools/list", Some(params))
                .await?;
            decode_result(&raw, id)
        })
    }

    fn call_tool<'a>(
        &'a self,
        name: &'a str,
        arguments: &'a [u8],
    ) -> BoxFuture<'a, Result<ToolResult, UpstreamError>> {
        Box::pin(async move {
            #[derive(Serialize)]
            struct Params<'a> {
                name: &'a str,
                #[serde(skip_serializing_if = "Option::is_none")]
                arguments: Option<&'a RawValue>,
            }
            let id = self.next_id.fetch_add(1, Ordering::Relaxed) + 1;
            let args_raw = if arguments.is_empty() {
                None
            } else {
                let s = std::str::from_utf8(arguments).map_err(|_| UpstreamError::Transport)?;
                Some(RawValue::from_string(s.to_owned()).map_err(|_| UpstreamError::Transport)?)
            };
            let params = serde_json::value::to_raw_value(&Params {
                name,
                arguments: args_raw.as_deref(),
            })
            .map_err(|_| UpstreamError::Transport)?;
            let raw = self
                .wire
                .exchange(&self.protocol, id, "tools/call", Some(params))
                .await?;
            let result_raw = matching_result(&raw, id)?;
            decode_tool_result(result_raw.get().as_bytes())
        })
    }

    fn list_changed(&self) -> bool {
        self.wire.changed()
    }

    fn close(&self) -> BoxFuture<'_, ()> {
        self.wire.close(&self.protocol)
    }
}

pub(crate) fn matching_reply(raw: &[u8], id: i64) -> Option<Message> {
    let reply = messages::parse_message(
        raw,
        Limits {
            max_bytes: MAX_UPSTREAM_BODY_BYTES,
            max_depth: 64,
            max_nodes: 1 << 16,
        },
    )
    .ok()?;
    let expected = id.to_string();
    if reply.kind != MessageKind::Response
        || reply.id.as_deref().map(RawValue::get) != Some(&expected)
    {
        return None;
    }
    Some(reply)
}

fn matching_result(raw: &[u8], id: i64) -> Result<Box<RawValue>, UpstreamError> {
    let reply = matching_reply(raw, id).ok_or(UpstreamError::Transport)?;
    if reply.error.is_some() {
        return Err(UpstreamError::Transport);
    }
    let result = reply.result.ok_or(UpstreamError::Transport)?;
    if result.get().is_empty() || result.get() == "null" {
        return Err(UpstreamError::Transport);
    }
    Ok(result)
}

fn decode_result<T: serde::de::DeserializeOwned>(raw: &[u8], id: i64) -> Result<T, UpstreamError> {
    let result = matching_result(raw, id)?;
    serde_json::from_str(result.get()).map_err(|_| UpstreamError::Transport)
}

pub fn decode_tool_result(raw: &[u8]) -> Result<ToolResult, UpstreamError> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct WirePart {
        #[serde(rename = "type")]
        kind: String,
        text: Option<String>,
        data: Option<String>,
        #[serde(rename = "mimeType")]
        mime_type: Option<String>,
    }
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct WireResult {
        content: Option<Vec<WirePart>>,
        #[serde(default, rename = "structuredContent")]
        structured_content: Option<Box<RawValue>>,
        #[serde(default, rename = "isError")]
        is_error: bool,
    }
    let parsed: WireResult = oif::decode_strict(raw).map_err(|_| UpstreamError::Transport)?;
    let parts = parsed.content.ok_or(UpstreamError::Transport)?;
    if let Some(sc) = parsed.structured_content.as_deref()
        && !sc.get().is_empty()
        && sc.get() != "null"
        && !sc.get().starts_with('{')
    {
        return Err(UpstreamError::Transport);
    }
    let mut content = Vec::with_capacity(parts.len());
    for part in parts {
        match part.kind.as_str() {
            "text" => {
                if part.text.is_none() || part.data.is_some() || part.mime_type.is_some() {
                    return Err(UpstreamError::Transport);
                }
            }
            "image" | "audio" => {
                let (Some(data), Some(mime)) = (part.data.as_deref(), part.mime_type.as_deref())
                else {
                    return Err(UpstreamError::Transport);
                };
                if part.text.is_some() || mime.is_empty() || STANDARD.decode(data).is_err() {
                    return Err(UpstreamError::Transport);
                }
            }
            _ => return Err(UpstreamError::Transport),
        }
        content.push(ToolContent {
            kind: part.kind,
            text: part.text.unwrap_or_default(),
            data: part.data.unwrap_or_default(),
            mime_type: part.mime_type.unwrap_or_default(),
        });
    }
    Ok(ToolResult {
        content,
        structured_content: parsed.structured_content,
        is_error: parsed.is_error,
    })
}
