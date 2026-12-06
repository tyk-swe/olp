use std::collections::HashSet;
use std::time::Duration;

use olp_platform::egress::Policy as EgressPolicy;
use olp_routing::{McpTool, validate_tool_schema};
use serde_json::Value;
use sha2::{Digest, Sha256};

use crate::mcp::upstream::{
    Catalog, ListedTool, MAX_UPSTREAM_BODY_BYTES, TransportOptions, Upstream, UpstreamError,
    dial_transport,
};

pub async fn certify_options(
    policy: &EgressPolicy,
    endpoint: &str,
    credential: &[u8],
    opts: TransportOptions,
) -> Result<Catalog, UpstreamError> {
    let certify_opts = TransportOptions {
        client_name: "openllmproxy-certifier".to_owned(),
        timeout: Duration::from_secs(10),
        ..opts
    };
    let peer = tokio::time::timeout(
        Duration::from_secs(10),
        dial_transport(policy, endpoint, credential, certify_opts),
    )
    .await
    .map_err(|_| UpstreamError::Certification)?
    .map_err(|_| UpstreamError::Certification)?;
    let result = tokio::time::timeout(
        Duration::from_secs(10),
        certify_catalog(peer.as_ref(), credential),
    )
    .await
    .map_err(|_| UpstreamError::Certification)?;
    peer.close().await;
    result
}

pub async fn certify_catalog(
    upstream: &dyn Upstream,
    credential: &[u8],
) -> Result<Catalog, UpstreamError> {
    let token = std::str::from_utf8(credential).unwrap_or_default();
    let mut tools = Vec::new();
    let mut seen = HashSet::new();
    let mut cursors = HashSet::new();
    let mut cursor = String::new();

    for _ in 0..16 {
        let listing = upstream
            .list_tools(&cursor)
            .await
            .map_err(|_| UpstreamError::Certification)?;
        let Some(page_tools) = listing.tools else {
            return Err(UpstreamError::Certification);
        };
        for tool in page_tools {
            validate_listed_tool(&tool, token, credential, &seen, tools.len())?;
            let schema: Value = serde_json::from_str(tool.input_schema.get())
                .map_err(|_| UpstreamError::Certification)?;
            if !token.is_empty() && reflects_credential(&schema, token) {
                return Err(UpstreamError::Certification);
            }
            seen.insert(tool.name.clone());
            tools.push(McpTool {
                name: tool.name,
                description: tool.description,
                input_schema: schema,
            });
        }
        if listing.next_cursor.is_empty() {
            tools.sort_by(|a, b| a.name.cmp(&b.name));
            let encoded = serde_json::to_vec(&tools).map_err(|_| UpstreamError::Certification)?;
            if encoded.len() > MAX_UPSTREAM_BODY_BYTES {
                return Err(UpstreamError::Certification);
            }
            let digest = hex::encode(Sha256::digest(&encoded));
            return Ok(Catalog {
                protocol_version: upstream.protocol().to_owned(),
                tools,
                digest,
            });
        }
        if listing.next_cursor.len() > 1024 || !cursors.insert(listing.next_cursor.clone()) {
            return Err(UpstreamError::Certification);
        }
        cursor = listing.next_cursor;
    }
    Err(UpstreamError::Certification)
}

fn validate_listed_tool(
    tool: &ListedTool,
    token: &str,
    credential: &[u8],
    seen: &HashSet<String>,
    count: usize,
) -> Result<(), UpstreamError> {
    if !valid_tool_name(&tool.name)
        || seen.contains(&tool.name)
        || tool.description.len() > 4096
        || tool.input_schema.get().len() > (64 << 10)
        || count >= 128
    {
        return Err(UpstreamError::Certification);
    }
    if !token.is_empty()
        && (tool.name.contains(token)
            || tool.description.contains(token)
            || contains_subslice(tool.input_schema.get().as_bytes(), credential))
    {
        return Err(UpstreamError::Certification);
    }
    validate_tool_schema(tool.input_schema.get().as_bytes())
        .map_err(|_| UpstreamError::Certification)
}

fn valid_tool_name(name: &str) -> bool {
    (1..=128).contains(&name.len())
        && name
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'.' | b'-'))
}

fn contains_subslice(haystack: &[u8], needle: &[u8]) -> bool {
    !needle.is_empty() && haystack.windows(needle.len()).any(|w| w == needle)
}

fn reflects_credential(value: &Value, credential: &str) -> bool {
    match value {
        Value::String(s) => s.contains(credential),
        Value::Array(items) => items.iter().any(|i| reflects_credential(i, credential)),
        Value::Object(map) => map
            .iter()
            .any(|(k, v)| k.contains(credential) || reflects_credential(v, credential)),
        _ => false,
    }
}
