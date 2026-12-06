use std::collections::BTreeMap;

use http::HeaderMap;
use serde::{Deserialize, Serialize};
use serde_json::Value;

pub const A2A_PROTOCOL_VERSION: &str = "a2a-1.0.0";
pub const A2A_SPEC_VERSION: &str = "1.0";
pub const A2A_TRANSPORT_JSONRPC: &str = "JSONRPC";
pub const MAX_A2A_RPC_BYTES: usize = 1 << 20;

pub fn supported_protocol(version: &str) -> bool {
    version == A2A_PROTOCOL_VERSION
}

pub fn normalize_protocol_version(version: &str) -> Option<&'static str> {
    match version {
        A2A_SPEC_VERSION | "1.0.0" => Some(A2A_PROTOCOL_VERSION),
        _ => None,
    }
}

pub fn request_protocol(headers: &HeaderMap, query_version: Option<&str>) -> Option<&'static str> {
    let header = headers
        .get("a2a-version")
        .and_then(|v| v.to_str().ok())
        .filter(|s| !s.is_empty());
    let query = query_version.filter(|s| !s.is_empty());
    if let (Some(h), Some(q)) = (header, query) {
        let hv = normalize_protocol_version(h)?;
        let qv = normalize_protocol_version(q)?;
        if hv != qv {
            return None;
        }
        return Some(hv);
    }
    if let Some(h) = header {
        return normalize_protocol_version(h);
    }
    if let Some(q) = query {
        return normalize_protocol_version(q);
    }
    Some(A2A_PROTOCOL_VERSION)
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AgentInterface {
    pub url: String,
    #[serde(rename = "protocolBinding")]
    pub protocol_binding: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tenant: String,
    #[serde(rename = "protocolVersion")]
    pub protocol_version: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AgentCapabilities {
    #[serde(default, skip_serializing_if = "is_false")]
    pub streaming: bool,
    #[serde(
        default,
        rename = "pushNotifications",
        skip_serializing_if = "is_false"
    )]
    pub push_notifications: bool,
    #[serde(
        default,
        rename = "extendedAgentCard",
        skip_serializing_if = "is_false"
    )]
    pub extended_agent_card: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AgentSkill {
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub description: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tags: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub examples: Vec<String>,
    #[serde(default, rename = "inputModes", skip_serializing_if = "Vec::is_empty")]
    pub input_modes: Vec<String>,
    #[serde(default, rename = "outputModes", skip_serializing_if = "Vec::is_empty")]
    pub output_modes: Vec<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct HttpAuthSecurityScheme {
    pub scheme: String,
    #[serde(
        default,
        rename = "bearerFormat",
        skip_serializing_if = "String::is_empty"
    )]
    pub bearer_format: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub description: String,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct SecuritySchemeEnvelope {
    #[serde(
        default,
        rename = "httpAuthSecurityScheme",
        skip_serializing_if = "Option::is_none"
    )]
    pub http_auth: Option<HttpAuthSecurityScheme>,
    #[serde(flatten)]
    pub extra: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SecurityScopeList {
    #[serde(default)]
    pub list: Vec<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SecurityRequirement {
    #[serde(default)]
    pub schemes: BTreeMap<String, SecurityScopeList>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct AgentCard {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub version: String,
    #[serde(default, rename = "supportedInterfaces")]
    pub supported_interfaces: Vec<AgentInterface>,
    #[serde(default)]
    pub capabilities: AgentCapabilities,
    #[serde(
        default,
        rename = "defaultInputModes",
        skip_serializing_if = "Vec::is_empty"
    )]
    pub default_input_modes: Vec<String>,
    #[serde(
        default,
        rename = "defaultOutputModes",
        skip_serializing_if = "Vec::is_empty"
    )]
    pub default_output_modes: Vec<String>,
    #[serde(default)]
    pub skills: Vec<AgentSkill>,
    #[serde(
        default,
        rename = "securitySchemes",
        skip_serializing_if = "BTreeMap::is_empty"
    )]
    pub security_schemes: BTreeMap<String, SecuritySchemeEnvelope>,
    #[serde(
        default,
        rename = "securityRequirements",
        skip_serializing_if = "Vec::is_empty"
    )]
    pub security_requirements: Vec<SecurityRequirement>,
}

impl AgentCard {
    pub fn public_card(&self, public_origin: &str, publication_id: &str) -> Self {
        let mut schemes = BTreeMap::new();
        schemes.insert(
            "olp".to_owned(),
            SecuritySchemeEnvelope {
                http_auth: Some(HttpAuthSecurityScheme {
                    scheme: "Bearer".to_owned(),
                    bearer_format: String::new(),
                    description: String::new(),
                }),
                extra: BTreeMap::new(),
            },
        );
        let mut req_schemes = BTreeMap::new();
        req_schemes.insert("olp".to_owned(), SecurityScopeList { list: Vec::new() });
        Self {
            name: self.name.clone(),
            description: self.description.clone(),
            version: self.version.clone(),
            supported_interfaces: vec![AgentInterface {
                url: format!(
                    "{}/a2a/{publication_id}",
                    public_origin.trim_end_matches('/')
                ),
                protocol_binding: A2A_TRANSPORT_JSONRPC.to_owned(),
                tenant: String::new(),
                protocol_version: A2A_SPEC_VERSION.to_owned(),
            }],
            capabilities: AgentCapabilities {
                streaming: self.capabilities.streaming,
                push_notifications: false,
                extended_agent_card: false,
            },
            default_input_modes: self.default_input_modes.clone(),
            default_output_modes: self.default_output_modes.clone(),
            skills: self
                .skills
                .iter()
                .map(|s| AgentSkill {
                    id: s.id.clone(),
                    name: s.name.clone(),
                    description: s.description.clone(),
                    tags: s.tags.clone(),
                    examples: s.examples.clone(),
                    input_modes: s.input_modes.clone(),
                    output_modes: s.output_modes.clone(),
                })
                .collect(),
            security_schemes: schemes,
            security_requirements: vec![SecurityRequirement {
                schemes: req_schemes,
            }],
        }
    }
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if signature"
)]
const fn is_false(v: &bool) -> bool {
    !*v
}
