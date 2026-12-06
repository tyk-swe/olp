use std::collections::{BTreeMap, HashMap, HashSet};
use std::sync::Arc;

use jsonschema::Validator;
use olp_domain::agent::{EntraObo, OAuth, Revision as AgentRevision};
use olp_domain::{ids, oif, pricing};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::error::RoutingError;
use crate::types::valid_uuid;

pub const DEFAULT_TOOL_CALLS_PER_MINUTE: i64 = 60;
pub const DEFAULT_TOOL_MAX_CONCURRENCY: i64 = 8;
pub const MAX_TOOL_CALLS_PER_MINUTE: i64 = 60_000;
pub const MAX_TOOL_CONCURRENCY: i64 = 1_024;

pub type McpEntraObo = EntraObo;
pub type McpOAuth = OAuth;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct McpTool {
    pub name: String,
    #[serde(default)]
    pub description: String,
    pub input_schema: Value,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum McpTransport {
    #[default]
    #[serde(rename = "streamable_http", alias = "")]
    StreamableHttp,
    Stdio,
}

impl McpTransport {
    pub const fn as_str(&self) -> &'static str {
        match self {
            Self::StreamableHttp => "streamable_http",
            Self::Stdio => "stdio",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct McpStdioBinding {
    pub executable: String,
    pub digest: String,
}

impl McpStdioBinding {
    pub fn is_valid(&self) -> bool {
        ids::valid_executable(&self.executable) && ids::valid_executable_digest(&self.digest)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct McpDelegation {
    pub issuer: String,
    pub audience: String,
}

impl McpDelegation {
    pub fn is_valid(&self) -> bool {
        if self.issuer.len() > 2048
            || self.audience.is_empty()
            || self.audience.len() > 2048
            || self.audience.contains(['\r', '\n', '\0'])
        {
            return false;
        }
        let Some(rest) = self.issuer.strip_prefix("https://") else {
            return false;
        };
        if rest.is_empty() || rest.contains(['?', '#', '@']) {
            return false;
        }
        let host = rest.split('/').next().unwrap_or("");
        !host.is_empty()
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct McpServer {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub delegation: Option<McpDelegation>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub stdio: Option<McpStdioBinding>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub oauth: Option<McpOAuth>,
    pub id: String,
    pub project_id: String,
    pub revision_id: String,
    #[serde(default)]
    pub endpoint: String,
    #[serde(default)]
    pub transport: McpTransport,
    pub protocol_version: String,
    pub digest: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credential_id: Option<String>,
    #[serde(default)]
    pub unit_price: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub tool_prices: BTreeMap<String, String>,
    #[serde(default)]
    pub calls_per_minute: i64,
    #[serde(default)]
    pub max_concurrency: i64,
    #[serde(default)]
    pub per_key_calls_per_minute: i64,
    #[serde(default)]
    pub per_key_max_concurrency: i64,
    #[serde(default)]
    pub tools: Vec<McpTool>,
}

#[derive(Debug, Clone)]
pub struct McpToolsetTool {
    pub classification: String,
    pub delegation: Option<McpDelegation>,
    pub stdio: Option<McpStdioBinding>,
    pub transport: McpTransport,
    pub oauth: Option<McpOAuth>,
    pub alias: String,
    pub name: String,
    pub description: String,
    pub input_schema: Value,
    pub server_id: String,
    pub server_revision_id: String,
    pub catalog_digest: String,
    pub endpoint: String,
    pub credential_id: Option<String>,
    pub unit_price: Option<String>,
    pub calls_per_minute: i64,
    pub max_concurrency: i64,
    pub per_key_calls_per_minute: i64,
    pub per_key_max_concurrency: i64,
    schema: Option<Arc<Validator>>,
}

impl McpToolsetTool {
    pub fn validate_arguments(&self, raw: &[u8]) -> Result<(), RoutingError> {
        let Some(validator) = &self.schema else {
            return Err(RoutingError::invalid("tool schema is not compiled"));
        };
        oif::parse_json(
            raw,
            oif::Limits {
                max_bytes: 1 << 20,
                max_depth: 64,
                max_nodes: 1 << 16,
            },
        )
        .map_err(|e| RoutingError::invalid(e.to_string()))?;
        let value: Value =
            serde_json::from_slice(raw).map_err(|e| RoutingError::invalid(e.to_string()))?;
        validator
            .validate(&value)
            .map_err(|e| RoutingError::invalid(e.to_string()))
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ToolLimits {
    pub calls_per_minute: i64,
    pub max_concurrency: i64,
    pub per_key_calls_per_minute: i64,
    pub per_key_max_concurrency: i64,
}

pub fn effective_tool_limits(
    calls_per_minute: i64,
    max_concurrency: i64,
    per_key_calls_per_minute: i64,
    per_key_max_concurrency: i64,
) -> ToolLimits {
    let or_default = |v: i64, fallback: i64| if v <= 0 { fallback } else { v };
    ToolLimits {
        calls_per_minute: or_default(calls_per_minute, DEFAULT_TOOL_CALLS_PER_MINUTE),
        max_concurrency: or_default(max_concurrency, DEFAULT_TOOL_MAX_CONCURRENCY),
        per_key_calls_per_minute: or_default(
            per_key_calls_per_minute,
            DEFAULT_TOOL_CALLS_PER_MINUTE,
        ),
        per_key_max_concurrency: or_default(per_key_max_concurrency, DEFAULT_TOOL_MAX_CONCURRENCY),
    }
}

impl ToolLimits {
    pub const fn within_installation(&self) -> bool {
        self.calls_per_minute >= 1
            && self.calls_per_minute <= MAX_TOOL_CALLS_PER_MINUTE
            && self.per_key_calls_per_minute >= 1
            && self.per_key_calls_per_minute <= MAX_TOOL_CALLS_PER_MINUTE
            && self.max_concurrency >= 1
            && self.max_concurrency <= MAX_TOOL_CONCURRENCY
            && self.per_key_max_concurrency >= 1
            && self.per_key_max_concurrency <= MAX_TOOL_CONCURRENCY
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct McpDriftedTool {
    pub alias: String,
    pub name: String,
    pub server_id: String,
    pub server_revision_id: String,
    pub catalog_digest: String,
}

#[derive(Debug, Clone, Default)]
pub struct McpToolsetResolution {
    pub tools: Vec<McpToolsetTool>,
    pub drifted: Vec<McpDriftedTool>,
    pub invalid: Vec<McpDriftedTool>,
    pub missing: Vec<McpDriftedTool>,
}

pub fn valid_tool_price(value: &str) -> bool {
    pricing::valid_amount(value)
}

fn valid_tool_limit(value: i64, ceiling: i64) -> bool {
    (0..=ceiling).contains(&value)
}

pub fn compile_mcp_schema(raw: &[u8]) -> Result<Arc<Validator>, RoutingError> {
    oif::parse_json(
        raw,
        oif::Limits {
            max_bytes: 64 << 10,
            max_depth: 32,
            max_nodes: 4096,
        },
    )
    .map_err(|e| RoutingError::invalid(e.to_string()))?;
    let doc: Value =
        serde_json::from_slice(raw).map_err(|e| RoutingError::invalid(e.to_string()))?;
    compile_mcp_schema_value(&doc)
}

pub fn compile_mcp_schema_value(doc: &Value) -> Result<Arc<Validator>, RoutingError> {
    if doc.get("type").and_then(Value::as_str) != Some("object") {
        return Err(RoutingError::invalid("tool schema must describe an object"));
    }
    let validator = jsonschema::options()
        .build(doc)
        .map_err(|e| RoutingError::invalid(format!("invalid or remote tool schema: {e}")))?;
    Ok(Arc::new(validator))
}

pub fn validate_tool_schema(raw: &[u8]) -> Result<(), RoutingError> {
    compile_mcp_schema(raw).map(|_| ())
}

pub(crate) fn validate_mcp_servers(servers: &[McpServer]) -> Result<(), RoutingError> {
    if servers.len() > 128 {
        return Err(RoutingError::invalid("too many MCP servers in snapshot"));
    }
    let mut seen = HashSet::new();
    for server in servers {
        validate_single_mcp_server(server, &mut seen)?;
    }
    Ok(())
}

fn validate_single_mcp_server<'a>(
    server: &'a McpServer,
    seen: &mut HashSet<&'a str>,
) -> Result<(), RoutingError> {
    if let Some(delegation) = &server.delegation
        && (!delegation.is_valid() || server.oauth.is_none())
    {
        return Err(RoutingError::invalid(
            "MCP delegation requires personal OAuth and valid metadata",
        ));
    }
    if server.transport == McpTransport::Stdio {
        if server.stdio.as_ref().is_none_or(|s| !s.is_valid())
            || !server.endpoint.is_empty()
            || server.credential_id.is_some()
            || server.oauth.is_some()
        {
            return Err(RoutingError::invalid("invalid stdio binding"));
        }
    } else if server.stdio.is_some() {
        return Err(RoutingError::invalid(
            "stdio binding requires stdio transport",
        ));
    }
    if server.oauth.as_ref().is_some_and(|o| !o.is_valid()) {
        return Err(RoutingError::invalid(
            "MCP server has invalid OAuth configuration",
        ));
    }
    if !valid_uuid(&server.id)
        || !valid_uuid(&server.project_id)
        || !valid_uuid(&server.revision_id)
        || (server.transport != McpTransport::Stdio && server.endpoint.is_empty())
        || server.endpoint.len() > 2048
        || server.protocol_version.is_empty()
        || !ids::valid_tool_catalog_digest(&server.digest)
        || !seen.insert(server.id.as_str())
        || server.tools.len() > 128
    {
        return Err(RoutingError::invalid(format!(
            "MCP server {:?} is malformed",
            server.id
        )));
    }
    if server
        .credential_id
        .as_deref()
        .is_some_and(|id| !valid_uuid(id))
    {
        return Err(RoutingError::invalid(format!(
            "MCP server {:?} credential reference is malformed",
            server.id
        )));
    }
    if server
        .unit_price
        .as_deref()
        .is_some_and(|p| !valid_tool_price(p))
    {
        return Err(RoutingError::invalid(format!(
            "MCP server {:?} unit price is malformed",
            server.id
        )));
    }
    if !valid_tool_limit(server.calls_per_minute, MAX_TOOL_CALLS_PER_MINUTE)
        || !valid_tool_limit(server.per_key_calls_per_minute, MAX_TOOL_CALLS_PER_MINUTE)
        || !valid_tool_limit(server.max_concurrency, MAX_TOOL_CONCURRENCY)
        || !valid_tool_limit(server.per_key_max_concurrency, MAX_TOOL_CONCURRENCY)
    {
        return Err(RoutingError::invalid(format!(
            "MCP server {:?} tool limits exceed installation limits",
            server.id
        )));
    }
    validate_mcp_server_tools(server)
}

fn validate_mcp_server_tools(server: &McpServer) -> Result<(), RoutingError> {
    let mut names = HashSet::new();
    for tool in &server.tools {
        let schema_len = serde_json::to_vec(&tool.input_schema).map_or(0, |b| b.len());
        if tool.name.is_empty()
            || tool.name.len() > 128
            || tool.description.len() > 4096
            || schema_len == 0
            || schema_len > (64 << 10)
            || !names.insert(tool.name.as_str())
        {
            return Err(RoutingError::invalid(format!(
                "MCP server {:?} tool is malformed",
                server.id
            )));
        }
    }
    if server.tool_prices.len() > 128 {
        return Err(RoutingError::invalid(format!(
            "MCP server {:?} has too many tool prices",
            server.id
        )));
    }
    for (name, price) in &server.tool_prices {
        if !names.contains(name.as_str()) || !valid_tool_price(price) {
            return Err(RoutingError::invalid(format!(
                "MCP server {:?} tool price is malformed",
                server.id
            )));
        }
    }
    Ok(())
}

pub(crate) fn compile_mcp(
    servers: &[McpServer],
    publications: &[AgentRevision],
) -> BTreeMap<String, McpToolsetResolution> {
    let by_id: HashMap<&str, &McpServer> = servers.iter().map(|s| (s.id.as_str(), s)).collect();
    let mut compiled: HashMap<String, Option<Arc<Validator>>> = HashMap::new();
    let mut out = BTreeMap::new();

    for revision in publications {
        if revision.kind != "toolset" {
            continue;
        }
        let Some(toolset) = &revision.definition.toolset else {
            continue;
        };
        let mut resolution = McpToolsetResolution::default();
        for pin in &toolset.tools {
            let drifted = McpDriftedTool {
                alias: pin.alias.clone(),
                name: pin.name.clone(),
                server_id: pin.server_id.clone(),
                server_revision_id: pin.revision_id.clone(),
                catalog_digest: pin.catalog_digest.clone(),
            };
            let Some(&server) = by_id.get(pin.server_id.as_str()) else {
                resolution.missing.push(drifted);
                continue;
            };
            if server.project_id != revision.project_id {
                resolution.missing.push(drifted);
                continue;
            }
            if server.revision_id != pin.revision_id || server.digest != pin.catalog_digest {
                resolution.drifted.push(drifted);
                continue;
            }
            let Some(catalog) = server.tools.iter().find(|t| t.name == pin.name) else {
                resolution.drifted.push(drifted);
                continue;
            };
            let cache_key = format!("{}\0{}", pin.server_id, pin.name);
            let schema = compiled
                .entry(cache_key)
                .or_insert_with(|| {
                    serde_json::to_vec(&catalog.input_schema)
                        .ok()
                        .and_then(|bytes| compile_mcp_schema(&bytes).ok())
                })
                .clone();
            let Some(validator) = schema else {
                resolution.invalid.push(drifted);
                continue;
            };
            let limits = effective_tool_limits(
                server.calls_per_minute,
                server.max_concurrency,
                server.per_key_calls_per_minute,
                server.per_key_max_concurrency,
            );
            let unit_price = server
                .tool_prices
                .get(&pin.name)
                .cloned()
                .or_else(|| server.unit_price.clone());
            resolution.tools.push(McpToolsetTool {
                classification: pin.classification.clone(),
                delegation: server.delegation.clone(),
                stdio: server.stdio.clone(),
                transport: server.transport.clone(),
                oauth: server.oauth.clone(),
                alias: pin.alias.clone(),
                name: pin.name.clone(),
                description: catalog.description.clone(),
                input_schema: catalog.input_schema.clone(),
                server_id: pin.server_id.clone(),
                server_revision_id: pin.revision_id.clone(),
                catalog_digest: pin.catalog_digest.clone(),
                endpoint: server.endpoint.clone(),
                credential_id: server.credential_id.clone(),
                unit_price,
                calls_per_minute: limits.calls_per_minute,
                max_concurrency: limits.max_concurrency,
                per_key_calls_per_minute: limits.per_key_calls_per_minute,
                per_key_max_concurrency: limits.per_key_max_concurrency,
                schema: Some(validator),
            });
        }
        out.insert(revision.id.clone(), resolution);
    }
    out
}
