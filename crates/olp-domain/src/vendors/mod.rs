use std::collections::BTreeMap;
use std::sync::LazyLock;

use serde::{Deserialize, Serialize};
use serde_json::Value;
use url::Url;

pub const MEDIA_OPERATIONS: &[&str] = &[
    "image_generation",
    "image_edit",
    "image_variation",
    "speech",
    "transcription",
    "translation",
    "video_create",
    "video_list",
    "video_get",
    "video_content",
    "video_delete",
];

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct BatchWindow {
    pub min_hours: u32,
    pub max_hours: u32,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ErrorClass {
    pub status: u16,
    #[serde(rename = "type", default)]
    pub kind: String,
    pub class: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Credential {
    pub header: String,
    #[serde(default)]
    pub scheme: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Link {
    pub label: String,
    pub url: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProfileRef {
    pub id: String,
    pub revision: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Preset {
    pub auth_mode: String,
    #[serde(default)]
    pub placeholder: bool,
    #[serde(default)]
    pub profile: Option<ProfileRef>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Rewrite {
    pub from: String,
    pub to: String,
    #[serde(default)]
    pub value: Option<Value>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RequestShape {
    #[serde(default)]
    pub unsupported: Vec<String>,
    #[serde(default)]
    pub drop: Vec<String>,
    #[serde(default)]
    pub rewrites: Vec<Rewrite>,
    #[serde(default)]
    pub text_input: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Contract {
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub maintainer: String,
    #[serde(default)]
    pub description: String,
    pub connector: String,
    #[serde(default)]
    pub kind_default: bool,
    #[serde(default)]
    pub endpoint: String,
    pub documentation: Link,
    #[serde(default)]
    pub discovery: bool,
    #[serde(default)]
    pub operations: Vec<String>,
    #[serde(default)]
    pub dialects: Vec<String>,
    #[serde(default)]
    pub parameters: Vec<String>,
    #[serde(default)]
    pub unsupported: Vec<String>,
    #[serde(default)]
    pub requests: BTreeMap<String, RequestShape>,
    #[serde(default)]
    pub operation_endpoints: BTreeMap<String, String>,
    #[serde(default)]
    pub probe_operation: String,
    #[serde(default)]
    pub credential: Option<Credential>,
    #[serde(default)]
    pub headers: BTreeMap<String, String>,
    #[serde(default)]
    pub media_wires: BTreeMap<String, String>,
    #[serde(default)]
    pub error_classes: Vec<ErrorClass>,
    #[serde(default)]
    pub account_probe: String,
    #[serde(default)]
    pub batch_window: Option<BatchWindow>,
    #[serde(default)]
    pub batch_endpoints: Vec<String>,
    #[serde(default)]
    pub batch_api: String,
    #[serde(default)]
    pub batch_documentation: String,
    #[serde(default)]
    pub batch_operations: Vec<String>,
    #[serde(default)]
    pub batch_refusal: String,
    #[serde(default)]
    pub preset: Option<Preset>,
}

impl Contract {
    pub fn serves(&self, operation: &str) -> bool {
        self.operations.iter().any(|op| op == operation)
    }

    pub fn speaks(&self, dialect: &str) -> bool {
        self.dialects.iter().any(|d| d == dialect)
    }

    pub fn request(&self, operation: &str) -> RequestShape {
        let mut shape = self.requests.get(operation).cloned().unwrap_or_default();
        let mut unsupported = self.unsupported.clone();
        unsupported.append(&mut shape.unsupported);
        shape.unsupported = unsupported;
        shape
    }

    pub fn validate(&self) -> Result<(), String> {
        if self.id.is_empty()
            || self.name.is_empty()
            || self.connector.is_empty()
            || self.operations.is_empty()
        {
            return Err("identity, name, connector and operations are required".to_owned());
        }
        if !is_https(&self.documentation.url) || self.documentation.label.is_empty() {
            return Err("a labelled HTTPS documentation URL is required".to_owned());
        }
        if !self.probe_operation.is_empty() && !self.serves(&self.probe_operation) {
            return Err(format!(
                "the probe operation {:?} is not served",
                self.probe_operation
            ));
        }
        for op in self.requests.keys() {
            if !self.serves(op) {
                return Err(format!("a request shape names unserved operation {op:?}"));
            }
        }
        for (op, endpoint) in &self.operation_endpoints {
            if !is_https(endpoint) || !self.serves(op) {
                return Err(format!(
                    "operation endpoint {op:?} must be an HTTPS URL of a served operation"
                ));
            }
        }
        self.validate_headers_and_rules()?;
        self.validate_batch()?;
        self.validate_preset()
    }

    fn validate_headers_and_rules(&self) -> Result<(), String> {
        if let Some(cred) = &self.credential
            && (cred.header.is_empty() || cred.scheme.contains(['\r', '\n']))
        {
            return Err("a credential placement needs a canonical header".to_owned());
        }
        if self.headers.keys().any(|name| name == "Authorization") {
            return Err("static header must carry no credential".to_owned());
        }
        for (op, wire) in &self.media_wires {
            if !self.serves(op) || wire.is_empty() {
                return Err(format!(
                    "media wire {wire:?} names an unserved operation {op:?}"
                ));
            }
        }
        for rule in &self.error_classes {
            if !(400..=599).contains(&rule.status)
                || !matches!(
                    rule.class.as_str(),
                    "credential"
                        | "rate_limit"
                        | "upstream_server"
                        | "upstream_client"
                        | "content_filter"
                )
            {
                return Err(
                    "an error class needs an unsuccessful status and a routing class".to_owned(),
                );
            }
        }
        if !self.account_probe.is_empty()
            && (self.account_probe.starts_with('/')
                || self.account_probe.contains("..")
                || self.account_probe.contains(['#', '\\']))
        {
            return Err("the account probe must be a relative path".to_owned());
        }
        Ok(())
    }

    fn validate_batch(&self) -> Result<(), String> {
        if !self.batch_refusal.is_empty() && (!self.batch_api.is_empty() || self.serves("batch")) {
            return Err("a vendor that refuses batches serves none".to_owned());
        }
        if self.batch_api.is_empty() {
            if !self.batch_documentation.is_empty() || !self.batch_operations.is_empty() {
                return Err("batch documentation and operations need a batch API".to_owned());
            }
            return Ok(());
        }
        if !is_https(&self.batch_documentation) {
            return Err("a batch API needs an HTTPS documentation URL".to_owned());
        }
        if !self.serves("batch")
            || self.batch_operations.is_empty()
            || self.batch_operations.iter().any(|op| !self.serves(op))
        {
            return Err("a batch API serves batches of operations the vendor serves".to_owned());
        }
        Ok(())
    }

    fn validate_preset(&self) -> Result<(), String> {
        let Some(preset) = &self.preset else {
            return Ok(());
        };
        if self.kind_default {
            return Err("a kind's default vendor is not a preset".to_owned());
        }
        let valid_url = Url::parse(&self.endpoint).is_ok_and(|u| {
            u.scheme() == "https"
                && u.host_str().is_some()
                && u.query().is_none()
                && u.fragment().is_none()
        });
        if !valid_url {
            return Err("a preset endpoint must be an HTTPS base URL".to_owned());
        }
        if self.description.is_empty()
            || self.maintainer.is_empty()
            || !matches!(preset.auth_mode.as_str(), "api_key" | "headers" | "none")
        {
            return Err(
                "a preset needs a description, a maintainer and a supported authentication"
                    .to_owned(),
            );
        }
        if let Some(profile) = &preset.profile
            && (profile.id.is_empty() || profile.revision.is_empty())
        {
            return Err("a preset profile needs an identity and revision".to_owned());
        }
        Ok(())
    }
}

fn is_https(raw: &str) -> bool {
    Url::parse(raw).is_ok_and(|u| u.scheme() == "https")
}

struct Catalog {
    contracts: Vec<Contract>,
    index: BTreeMap<String, usize>,
    shapes: Vec<BTreeMap<String, RequestShape>>,
    sole_speakers: BTreeMap<String, String>,
    kind_defaults: BTreeMap<String, String>,
}

const CATALOG_JSON: &str = include_str!("catalog.json");

#[allow(clippy::expect_used)] // Static embedded catalog validated by unit tests at build/test time
static CATALOG: LazyLock<Catalog> = LazyLock::new(|| {
    let contracts: Vec<Contract> =
        serde_json::from_str(CATALOG_JSON).expect("embedded vendor catalog must be valid JSON");
    let mut index = BTreeMap::new();
    let mut shapes = Vec::with_capacity(contracts.len());
    let mut kind_defaults = BTreeMap::new();
    for (idx, contract) in contracts.iter().enumerate() {
        contract
            .validate()
            .unwrap_or_else(|e| panic!("vendor contract {:?}: {e}", contract.id));
        let prev = index.insert(contract.id.clone(), idx);
        assert!(
            prev.is_none(),
            "vendor contract {:?} is declared twice",
            contract.id
        );
        let contract_shapes = contract
            .requests
            .keys()
            .map(|op| (op.clone(), contract.request(op)))
            .collect();
        shapes.push(contract_shapes);
        if contract.kind_default {
            kind_defaults
                .entry(contract.connector.clone())
                .or_insert_with(|| contract.id.clone());
        }
    }
    let mut sole_speakers = BTreeMap::new();
    for contract in &contracts {
        for dialect in &contract.dialects {
            let shared = contracts
                .iter()
                .any(|other| other.id != contract.id && other.speaks(dialect));
            if !shared {
                sole_speakers.insert(dialect.clone(), contract.id.clone());
            }
        }
    }
    Catalog {
        contracts,
        index,
        shapes,
        sole_speakers,
        kind_defaults,
    }
});

pub fn all() -> &'static [Contract] {
    &CATALOG.contracts
}

pub fn lookup(id: &str) -> Option<&'static Contract> {
    CATALOG.index.get(id).map(|&idx| &CATALOG.contracts[idx])
}

pub fn is_media_operation(op: &str) -> bool {
    MEDIA_OPERATIONS.contains(&op)
}

pub fn media_wire(vendor: &str, operation: &str) -> Option<&'static str> {
    lookup(vendor).and_then(|c| c.media_wires.get(operation).map(String::as_str))
}

pub fn headers_for(vendor: &str) -> Option<&'static BTreeMap<String, String>> {
    lookup(vendor).map(|c| &c.headers)
}

pub fn credential_for(vendor: &str) -> Option<&'static Credential> {
    lookup(vendor).and_then(|c| c.credential.as_ref())
}

pub fn batch_window_for(vendor: &str) -> (BatchWindow, bool) {
    match lookup(vendor).and_then(|c| c.batch_window.as_ref()) {
        Some(window) => (window.clone(), true),
        None => (
            BatchWindow {
                min_hours: 24,
                max_hours: 24,
            },
            false,
        ),
    }
}

pub fn batch_endpoints_for(vendor: &str) -> &'static [String] {
    lookup(vendor).map_or(&[], |c| c.batch_endpoints.as_slice())
}

pub fn batch_api_for(vendor: &str) -> Option<&'static str> {
    lookup(vendor)
        .filter(|c| !c.batch_api.is_empty())
        .map(|c| c.batch_api.as_str())
}

pub fn batch_refusal_for(vendor: &str) -> Option<&'static str> {
    lookup(vendor)
        .filter(|c| !c.batch_refusal.is_empty())
        .map(|c| c.batch_refusal.as_str())
}

pub fn error_classes_for(vendor: &str) -> &'static [ErrorClass] {
    lookup(vendor).map_or(&[], |c| c.error_classes.as_slice())
}

pub fn shape(vendor: &str, operation: &str) -> Option<(&'static str, RequestShape)> {
    let &idx = CATALOG.index.get(vendor)?;
    let contract = &CATALOG.contracts[idx];
    let shape = CATALOG.shapes[idx]
        .get(operation)
        .cloned()
        .unwrap_or_else(|| RequestShape {
            unsupported: contract.unsupported.clone(),
            ..RequestShape::default()
        });
    Some((contract.name.as_str(), shape))
}

pub fn serves(vendor: &str, operation: &str) -> bool {
    lookup(vendor).is_none_or(|c| c.serves(operation))
}

pub fn speaks(vendor: &str, dialect: &str) -> bool {
    lookup(vendor).is_none_or(|c| c.speaks(dialect))
}

pub fn sole_speaker(dialect: &str) -> Option<&'static str> {
    CATALOG.sole_speakers.get(dialect).map(String::as_str)
}

pub fn default_for(kind: &str) -> &str {
    CATALOG.kind_defaults.get(kind).map_or(kind, String::as_str)
}

pub fn kind(vendor: &str) -> Option<&'static str> {
    lookup(vendor).map(|c| c.connector.as_str())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn loads_and_validates_embedded_vendor_catalog() {
        let contracts = all();
        assert!(contracts.len() >= 50);
        assert_eq!(default_for("gemini"), "google");
        assert_eq!(default_for("bedrock"), "amazon-bedrock");
        assert_eq!(kind("groq"), Some("openai_compatible"));
        assert_eq!(sole_speaker("bedrock-converse"), Some("amazon-bedrock"));
        assert_eq!(media_wire("google", "speech"), Some("gemini"));
        assert_eq!(batch_api_for("mistral"), Some("mistral"));
        assert!(batch_refusal_for("fireworks").is_some());

        let (name, req_shape) = shape("mistral", "generation").expect("mistral shape");
        assert_eq!(name, "Mistral");
        assert!(
            req_shape
                .rewrites
                .iter()
                .any(|r| r.from == "seed" && r.to == "random_seed")
        );
    }
}
