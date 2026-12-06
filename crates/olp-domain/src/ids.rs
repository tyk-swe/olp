use std::cmp::Ordering;
use std::fmt;
use std::hash::{Hash, Hasher};
use std::marker::PhantomData;
use std::str::FromStr;

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use sha2::{Digest, Sha256};
use uuid::Uuid;

use crate::problem::Problem;

pub struct Id<Tag>(Uuid, PhantomData<fn() -> Tag>);

impl<Tag> Id<Tag> {
    pub fn new_v7() -> Self {
        Self(Uuid::now_v7(), PhantomData)
    }

    pub const fn from_uuid(uuid: Uuid) -> Self {
        Self(uuid, PhantomData)
    }

    pub const fn as_uuid(self) -> Uuid {
        self.0
    }

    pub const fn is_nil(self) -> bool {
        self.0.is_nil()
    }

    pub fn parse_field(value: &str, field: &'static str) -> Result<Self, Problem> {
        Uuid::parse_str(value)
            .map(Self::from_uuid)
            .map_err(|_| Problem::invalid(field, "Use a valid UUID."))
    }
}

impl<Tag> Copy for Id<Tag> {}

impl<Tag> Clone for Id<Tag> {
    fn clone(&self) -> Self {
        *self
    }
}

impl<Tag> PartialEq for Id<Tag> {
    fn eq(&self, other: &Self) -> bool {
        self.0 == other.0
    }
}

impl<Tag> Eq for Id<Tag> {}

impl<Tag> PartialOrd for Id<Tag> {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

impl<Tag> Ord for Id<Tag> {
    fn cmp(&self, other: &Self) -> Ordering {
        self.0.cmp(&other.0)
    }
}

impl<Tag> Hash for Id<Tag> {
    fn hash<H: Hasher>(&self, state: &mut H) {
        self.0.hash(state);
    }
}

impl<Tag> fmt::Debug for Id<Tag> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&self.0, f)
    }
}

impl<Tag> fmt::Display for Id<Tag> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        fmt::Display::fmt(&self.0, f)
    }
}

impl<Tag> FromStr for Id<Tag> {
    type Err = Problem;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        Self::parse_field(s, "id")
    }
}

impl<Tag> Serialize for Id<Tag> {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.0.serialize(serializer)
    }
}

impl<'de, Tag> Deserialize<'de> for Id<Tag> {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        Uuid::deserialize(deserializer).map(Self::from_uuid)
    }
}

macro_rules! define_id {
    ($name:ident, $tag:ident) => {
        pub struct $tag;
        pub type $name = Id<$tag>;
    };
}

define_id!(InstallationId, InstallationTag);
define_id!(OrgId, OrgTag);
define_id!(ProjectId, ProjectTag);
define_id!(ProviderId, ProviderTag);
define_id!(RouteId, RouteTag);
define_id!(ApiKeyId, ApiKeyTag);
define_id!(UserId, UserTag);
define_id!(SessionId, SessionTag);
define_id!(ReleaseId, ReleaseTag);
define_id!(CredentialId, CredentialTag);
define_id!(SecretId, SecretTag);
define_id!(GuardrailId, GuardrailTag);
define_id!(PluginId, PluginTag);
define_id!(AgentId, AgentTag);
define_id!(BudgetGroupId, BudgetGroupTag);
define_id!(MediaJobId, MediaJobTag);
define_id!(McpServerId, McpServerTag);

pub fn new_uuid_v7() -> String {
    Uuid::now_v7().to_string()
}

pub fn valid(raw: &str) -> bool {
    Uuid::parse_str(raw).is_ok_and(|id| !id.is_nil() && id.to_string() == raw)
}

pub fn valid_or_nil(raw: &str) -> bool {
    Uuid::parse_str(raw).is_ok_and(|id| id.to_string() == raw)
}

pub fn parse(value: &str) -> Result<String, Problem> {
    Uuid::parse_str(value)
        .map(|id| id.to_string())
        .map_err(|_| Problem::invalid("id", "Use a valid UUID."))
}

pub fn parse_all(values: &[String]) -> Result<Vec<String>, Problem> {
    values.iter().map(|raw| parse(raw)).collect()
}

pub fn parse_optional(value: Option<&str>) -> Result<Option<String>, Problem> {
    value.map(parse).transpose()
}

pub fn parse_project(value: Option<&str>) -> Result<Option<String>, Problem> {
    value
        .map(|raw| {
            Uuid::parse_str(raw)
                .map(|id| id.to_string())
                .map_err(|_| Problem::invalid("project_id", "Use a valid UUID."))
        })
        .transpose()
}

pub fn valid_route_slug(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=100).contains(&bytes.len())
        && is_lower_alnum(bytes[0])
        && bytes[1..]
            .iter()
            .all(|&b| is_lower_alnum(b) || matches!(b, b'.' | b'_' | b'-'))
}

pub fn valid_selector_id(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=63).contains(&bytes.len())
        && is_lower_alnum(bytes[0])
        && bytes[1..].iter().all(|&b| is_lower_alnum(b) || b == b'-')
}

pub fn valid_plugin_digest(value: &str) -> bool {
    is_lower_hex(value, 64)
}

pub fn tool_alias(server: &str, name: &str) -> String {
    let digest = Sha256::digest(name.as_bytes());
    let compact_server: String = server.chars().filter(|&c| c != '-').collect();
    format!("t_{compact_server}_{}", hex::encode(&digest[..16]))
}

pub fn valid_tool_alias(value: &str) -> bool {
    let Some(rest) = value.strip_prefix("t_") else {
        return false;
    };
    let Some((server_part, hash_part)) = rest.split_once('_') else {
        return false;
    };
    is_lower_hex(server_part, 32) && is_lower_hex(hash_part, 32)
}

pub fn valid_tool_catalog_digest(value: &str) -> bool {
    is_lower_hex(value, 64)
}

pub fn valid_executable_digest(value: &str) -> bool {
    is_lower_hex(value, 64)
}

pub fn valid_executable(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=128).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

pub fn valid_metered_tool(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && bytes[0].is_ascii_lowercase()
        && bytes[1..].iter().all(|&b| is_lower_alnum(b) || b == b'_')
}

pub const RETRIEVAL_BEDROCK: &str = "bedrock_knowledge_base";
pub const RETRIEVAL_VERTEX: &str = "vertex_rag";
pub const RETRIEVAL_AZURE: &str = "azure_ai_search";

pub fn valid_retrieval_resource(backend: &str, resource: &str) -> bool {
    match backend {
        RETRIEVAL_BEDROCK => {
            resource.len() == 10 && resource.bytes().all(|b| b.is_ascii_alphanumeric())
        }
        RETRIEVAL_VERTEX => valid_vertex_corpus(resource),
        RETRIEVAL_AZURE => {
            let bytes = resource.as_bytes();
            (1..=128).contains(&bytes.len())
                && is_lower_alnum(bytes[0])
                && bytes[1..]
                    .iter()
                    .all(|&b| is_lower_alnum(b) || matches!(b, b'_' | b'-'))
        }
        _ => false,
    }
}

fn valid_vertex_corpus(resource: &str) -> bool {
    let Some(rest) = resource.strip_prefix("projects/") else {
        return false;
    };
    let Some((project, rest)) = rest.split_once("/locations/") else {
        return false;
    };
    let Some((location, corpus)) = rest.split_once("/ragCorpora/") else {
        return false;
    };
    is_word_hyphen(project)
        && !location.is_empty()
        && location.bytes().all(|b| is_lower_alnum(b) || b == b'-')
        && is_word_hyphen(corpus)
}

fn is_word_hyphen(value: &str) -> bool {
    !value.is_empty()
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
}

const fn is_lower_alnum(b: u8) -> bool {
    b.is_ascii_lowercase() || b.is_ascii_digit()
}

pub(crate) fn is_lower_hex(value: &str, len: usize) -> bool {
    value.len() == len
        && value
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn uuid_validation_and_normalization() {
        let generated = new_uuid_v7();
        assert!(valid(&generated));
        assert!(valid_or_nil("00000000-0000-0000-0000-000000000000"));
        assert!(!valid("00000000-0000-0000-0000-000000000000"));
        let upper = generated.to_uppercase();
        assert!(!valid(&upper));
        assert_eq!(parse(&upper).expect("parse upper"), generated);
        assert_eq!(
            parse_project(Some(&upper)).expect("parse project"),
            Some(generated)
        );
        let err = parse_project(Some("bad")).expect_err("invalid project");
        assert_eq!(err.field.as_deref(), Some("project_id"));
    }

    #[test]
    fn route_slug_selector_and_tool_aliases() {
        assert!(valid_route_slug("gpt-4o.mini_1"));
        assert!(!valid_route_slug("-bad"));
        assert!(!valid_route_slug("Bad"));
        assert!(valid_selector_id("prod-us-1"));
        assert!(!valid_selector_id("prod_us"));

        let server = "01955555-5555-7555-8555-555555555555";
        let alias = tool_alias(server, "search_docs");
        assert!(valid_tool_alias(&alias));
        assert!(valid_metered_tool("web_search_1"));
        assert!(!valid_metered_tool("1bad"));
        assert!(valid_executable("my.Tool-1_a"));
    }

    #[test]
    fn retrieval_resources_match_backend_formats() {
        assert!(valid_retrieval_resource(RETRIEVAL_BEDROCK, "AB12cd34EF"));
        assert!(!valid_retrieval_resource(RETRIEVAL_BEDROCK, "short"));
        assert!(valid_retrieval_resource(
            RETRIEVAL_VERTEX,
            "projects/my-proj_1/locations/us-central1/ragCorpora/corpus-42"
        ));
        assert!(!valid_retrieval_resource(
            RETRIEVAL_VERTEX,
            "projects/my-proj/locations/US-EAST1/ragCorpora/c1"
        ));
        assert!(valid_retrieval_resource(RETRIEVAL_AZURE, "docs-index_1"));
        assert!(!valid_retrieval_resource("unknown", "anything"));
    }
}
