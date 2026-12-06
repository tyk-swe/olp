use std::collections::BTreeMap;
use std::sync::LazyLock;

use olp_domain::vendors::{self, Contract};
use olp_protocols::operations::{Dialect as OperationDialect, registry};
use serde::{Deserialize, Serialize};

use crate::kind::{AuthMode, ConnectorKind};

pub const PROFILE_REVISION: &str = "1";
pub const ANTHROPIC_MESSAGES_REVISION: &str = "2023-06-01";
pub const UNVERSIONED_DIALECT: &str = "unversioned-2026-09-22";
pub const VERTEX_BATCH_PROFILE: &str = "vertex-batch-prediction";
pub const BEDROCK_BATCH_PROFILE: &str = "bedrock-batch-inference";

const HOSTED_PROFILES_JSON: &str = include_str!("hosted_profiles.json");

const KEY_HEADERS_OR_NONE: &[AuthMode] = &[AuthMode::ApiKey, AuthMode::Headers, AuthMode::None];
const KEY_ONLY: &[AuthMode] = &[AuthMode::ApiKey];
const AZURE_IDENTITIES: &[AuthMode] = &[
    AuthMode::ApiKey,
    AuthMode::AzureDefault,
    AuthMode::AzureClientSecret,
];
const GOOGLE_IDENTITIES: &[AuthMode] = &[AuthMode::Adc, AuthMode::ServiceAccount];
const AWS_IDENTITIES: &[AuthMode] = &[AuthMode::Static, AuthMode::DefaultChain];
const IBM_IDENTITIES: &[AuthMode] = &[AuthMode::IbmIam];

const OPENAI_FAMILY_OPS: &[&str] = &[
    "generation",
    "token_count",
    "embeddings",
    "moderation",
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
const OPENAI_EXTRA_OPS: &[&str] = &[
    "batch",
    "realtime",
    "fine_tuning",
    "vector_store",
    "retrieval",
    "conversation",
    "container",
    "eval",
];
const AZURE_EXTRA_OPS: &[&str] = &[
    "batch",
    "realtime",
    "fine_tuning",
    "vector_store",
    "retrieval",
    "container",
];
const NATIVELY_HOSTED_DIALECTS: &[&str] = &[
    "anthropic-count-tokens",
    "gemini-count-tokens",
    "bedrock-count-tokens",
    "gemini-embeddings",
    "vertex-embeddings",
    "bedrock-embeddings",
    "vertex-document-processing-ocr",
];
const OPENAI_OP_DIALECTS: &[&str] = &[
    "openai-embeddings",
    "openai-moderation",
    "openai-input-tokens",
    "openai-decisions",
];
const KEY_ONLY_DIALECTS: &[&str] = &[
    "cohere-embed-v2",
    "cohere-rerank-v2",
    "mistral-ocr",
    "azure-document-intelligence-ocr",
    "perplexity-search",
    "tavily-search",
    "exa-search",
    "parallel-search",
    "brave-search",
];
const COHERE_DIALECTS: &[&str] = &["cohere-embed-v2", "cohere-rerank-v2"];
const COMPLETIONS_DIALECT: &str = "openai-completions";
const VENDOR_OWNED_OPS: &[&str] = &["realtime", "decision", "ocr", "search"];

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PluginMeta {
    pub digest: String,
    pub name: String,
    pub version: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Profile {
    pub id: String,
    pub revision: String,
    pub label: String,
    pub kind: ConnectorKind,
    pub dialect: String,
    pub dialect_revision: String,
    pub hosting: String,
    pub authentication: Vec<AuthMode>,
    pub transport: String,
    pub operations: Vec<String>,
    pub operation_dialects: BTreeMap<String, String>,
    pub semantic_headers: Vec<String>,
    pub query_settings: Vec<String>,
    pub documentation: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub plugin: Option<PluginMeta>,
    #[serde(default)]
    pub model_discovery: bool,
    #[serde(default)]
    pub strict: bool,
    #[serde(skip)]
    pub(crate) pinned_vendor: Option<String>,
}

impl Profile {
    pub fn operation_dialect(&self, operation: &str) -> String {
        if let Some(dialect) = self.operation_dialects.get(operation)
            && !dialect.is_empty()
        {
            return dialect.clone();
        }
        if operation == "generation" {
            return self.dialect.clone();
        }
        match operation {
            "embeddings" => match self.hosting.as_str() {
                "direct-gemini" => "gemini-embeddings".to_owned(),
                "vertex-google" => "vertex-embeddings".to_owned(),
                "bedrock-converse" => "bedrock-embeddings".to_owned(),
                _ => "openai-embeddings".to_owned(),
            },
            "token_count" => match self.dialect.as_str() {
                "anthropic-messages" => "anthropic-count-tokens".to_owned(),
                "gemini-generate-content" => "gemini-count-tokens".to_owned(),
                "bedrock-converse" => "bedrock-count-tokens".to_owned(),
                _ => "openai-input-tokens".to_owned(),
            },
            "rerank" => "rerank".to_owned(),
            "bedrock_invoke" => "bedrock-invoke".to_owned(),
            "realtime" => {
                if (self.kind == ConnectorKind::OpenAi && self.hosting == "direct-openai")
                    || (self.kind == ConnectorKind::AzureOpenAi && self.hosting == "azure-v1")
                {
                    return "openai-realtime".to_owned();
                }
                if matches!(
                    self.dialect.as_str(),
                    "xai-realtime" | "vertex-realtime" | "bedrock-realtime"
                ) {
                    return self.dialect.clone();
                }
                format!("{}/{operation}", self.hosting)
            }
            _ => format!("{}/{operation}", self.hosting),
        }
    }

    pub fn reviewed_vendor(&self) -> Option<&str> {
        if let Some(vendor) = self.pinned_vendor.as_deref() {
            return Some(vendor);
        }
        if self.operations.len() == 1 && VENDOR_OWNED_OPS.contains(&self.operations[0].as_str()) {
            return vendors::sole_speaker(&self.dialect);
        }
        None
    }

    pub fn vendor_family(&self) -> &'static str {
        if self.dialect == COMPLETIONS_DIALECT {
            return "completions";
        }
        if self.operations.iter().any(|op| op == "realtime") {
            return "native duplex";
        }
        if self.operations.iter().any(|op| op == "decision") {
            return "decision";
        }
        "operation"
    }

    pub fn serves_operation(&self, operation: &str) -> bool {
        self.operations.iter().any(|op| op == operation)
    }
}

#[derive(Deserialize)]
struct HostedSpec {
    id: String,
    label: String,
    kind: ConnectorKind,
    dialect: String,
    #[serde(default)]
    dialect_revision: String,
    hosting: String,
    auth: String,
    #[serde(default)]
    transport: String,
    #[serde(default)]
    op_group: String,
    #[serde(default)]
    ops: Vec<String>,
    #[serde(default)]
    op_dialects: BTreeMap<String, String>,
    #[serde(default)]
    semantic_headers: Vec<String>,
    #[serde(default)]
    query_settings: Vec<String>,
    docs: String,
    #[serde(default)]
    strict: bool,
}

fn expand_auth(group: &str) -> Vec<AuthMode> {
    match group {
        "key_only" => KEY_ONLY.to_vec(),
        "azure" => AZURE_IDENTITIES.to_vec(),
        "google" => GOOGLE_IDENTITIES.to_vec(),
        "aws" => AWS_IDENTITIES.to_vec(),
        "ibm" => IBM_IDENTITIES.to_vec(),
        _ => KEY_HEADERS_OR_NONE.to_vec(),
    }
}

fn expand_ops(group: &str, declared: Vec<String>) -> Vec<String> {
    let mut ops = match group {
        "openai" => OPENAI_FAMILY_OPS
            .iter()
            .chain(OPENAI_EXTRA_OPS.iter())
            .map(|&s| s.to_owned())
            .collect(),
        "compatible" => OPENAI_FAMILY_OPS
            .iter()
            .chain(std::iter::once(&"rerank"))
            .map(|&s| s.to_owned())
            .collect(),
        "azure" => OPENAI_FAMILY_OPS
            .iter()
            .chain(AZURE_EXTRA_OPS.iter())
            .map(|&s| s.to_owned())
            .collect(),
        _ => Vec::new(),
    };
    ops.extend(declared);
    ops
}

fn finalize_profile(mut profile: Profile) -> Profile {
    PROFILE_REVISION.clone_into(&mut profile.revision);
    if profile.transport.is_empty() {
        "http".clone_into(&mut profile.transport);
    }
    if profile.dialect_revision.is_empty() {
        UNVERSIONED_DIALECT.clone_into(&mut profile.dialect_revision);
    }
    for op in &profile.operations {
        let resolved = profile.operation_dialect(op);
        profile.operation_dialects.insert(op.clone(), resolved);
    }
    profile
}

fn build_hosted_profile(spec: HostedSpec) -> Profile {
    finalize_profile(Profile {
        id: spec.id,
        revision: PROFILE_REVISION.to_owned(),
        label: spec.label,
        kind: spec.kind,
        dialect: spec.dialect,
        dialect_revision: spec.dialect_revision,
        hosting: spec.hosting,
        authentication: expand_auth(&spec.auth),
        transport: spec.transport,
        operations: expand_ops(&spec.op_group, spec.ops),
        operation_dialects: spec.op_dialects,
        semantic_headers: spec.semantic_headers,
        query_settings: spec.query_settings,
        documentation: spec.docs,
        plugin: None,
        model_discovery: false,
        strict: spec.strict,
        pinned_vendor: None,
    })
}

fn build_operation_profile(dialect: &OperationDialect) -> Profile {
    let id = dialect.identity.id.as_str();
    let mut kind = ConnectorKind::OpenAiCompatible;
    let mut hosting = "direct-compatible";
    let mut auth = KEY_HEADERS_OR_NONE;
    let mut revision = dialect.identity.revision.clone();
    if OPENAI_OP_DIALECTS.contains(&id) {
        kind = ConnectorKind::OpenAi;
        hosting = "direct-openai";
    } else if id == "gemini-batch-embeddings" {
        kind = ConnectorKind::Gemini;
        hosting = "direct-gemini";
    } else if id == "gemini-decisions" {
        kind = ConnectorKind::Gemini;
        hosting = "direct-gemini";
        auth = KEY_ONLY;
        "v1beta".clone_into(&mut revision);
    } else if COHERE_DIALECTS.contains(&id) {
        auth = KEY_ONLY;
        "v2".clone_into(&mut revision);
    } else if KEY_ONLY_DIALECTS.contains(&id) {
        auth = KEY_ONLY;
    }
    let mut op_dialects = BTreeMap::new();
    op_dialects.insert(dialect.operation.id.clone(), dialect.identity.id.clone());
    finalize_profile(Profile {
        id: dialect.identity.id.clone(),
        revision: PROFILE_REVISION.to_owned(),
        label: dialect.label.clone(),
        kind,
        dialect: dialect.identity.id.clone(),
        dialect_revision: revision,
        hosting: hosting.to_owned(),
        authentication: auth.to_vec(),
        transport: "http".to_owned(),
        operations: vec![dialect.operation.id.clone()],
        operation_dialects: op_dialects,
        semantic_headers: Vec::new(),
        query_settings: Vec::new(),
        documentation: dialect.documentation.clone(),
        plugin: None,
        model_discovery: false,
        strict: true,
        pinned_vendor: None,
    })
}

fn build_cohere_v2() -> Profile {
    let mut op_dialects = BTreeMap::new();
    op_dialects.insert("embeddings".to_owned(), "cohere-embed-v2".to_owned());
    op_dialects.insert("rerank".to_owned(), "cohere-rerank-v2".to_owned());
    op_dialects.insert("generation".to_owned(), "cohere-chat-v2".to_owned());
    finalize_profile(Profile {
        id: "cohere-v2".to_owned(),
        revision: PROFILE_REVISION.to_owned(),
        label: "Cohere native v2".to_owned(),
        kind: ConnectorKind::OpenAiCompatible,
        dialect: "cohere-embed-v2".to_owned(),
        dialect_revision: "v2".to_owned(),
        hosting: "direct-compatible".to_owned(),
        authentication: KEY_ONLY.to_vec(),
        transport: "http".to_owned(),
        operations: vec![
            "embeddings".to_owned(),
            "rerank".to_owned(),
            "generation".to_owned(),
        ],
        operation_dialects: op_dialects,
        semantic_headers: Vec::new(),
        query_settings: Vec::new(),
        documentation: "https://docs.cohere.com/reference/embed".to_owned(),
        plugin: None,
        model_discovery: false,
        strict: true,
        pinned_vendor: None,
    })
}

fn build_completion_profile(contract: &Contract) -> Profile {
    let kind: ConnectorKind = contract
        .connector
        .parse()
        .unwrap_or(ConnectorKind::OpenAiCompatible);
    let hosting = if kind == ConnectorKind::OpenAi {
        "direct-openai"
    } else {
        "direct-compatible"
    };
    let mut op_dialects = BTreeMap::new();
    op_dialects.insert("generation".to_owned(), COMPLETIONS_DIALECT.to_owned());
    finalize_profile(Profile {
        id: format!("{}-completions", contract.id),
        revision: PROFILE_REVISION.to_owned(),
        label: format!("{} text completions", contract.id),
        kind,
        dialect: COMPLETIONS_DIALECT.to_owned(),
        dialect_revision: "m9-baseline-1".to_owned(),
        hosting: hosting.to_owned(),
        authentication: KEY_HEADERS_OR_NONE.to_vec(),
        transport: "http".to_owned(),
        operations: vec!["generation".to_owned()],
        operation_dialects: op_dialects,
        semantic_headers: Vec::new(),
        query_settings: Vec::new(),
        documentation: "https://platform.openai.com/docs/api-reference/completions".to_owned(),
        plugin: None,
        model_discovery: false,
        strict: true,
        pinned_vendor: Some(contract.id.clone()),
    })
}

fn build_files_batches_profile(contract: &Contract) -> Profile {
    let mut ops = contract.batch_operations.clone();
    if !ops.iter().any(|op| op == "batch") {
        ops.push("batch".to_owned());
    }
    finalize_profile(Profile {
        id: format!("{}-files-batches", contract.id),
        revision: PROFILE_REVISION.to_owned(),
        label: format!("{} OpenAI-compatible files and batches", contract.id),
        kind: ConnectorKind::OpenAiCompatible,
        dialect: "openai-chat".to_owned(),
        dialect_revision: String::new(),
        hosting: "direct-compatible".to_owned(),
        authentication: KEY_ONLY.to_vec(),
        transport: "http".to_owned(),
        operations: ops,
        operation_dialects: BTreeMap::new(),
        semantic_headers: Vec::new(),
        query_settings: Vec::new(),
        documentation: contract.batch_documentation.clone(),
        plugin: None,
        model_discovery: false,
        strict: false,
        pinned_vendor: Some(contract.id.clone()),
    })
}

#[allow(
    clippy::expect_used,
    reason = "Embedded hosted_profiles.json is static and verified by unit tests"
)]
static BUILT_IN_PROFILES: LazyLock<Vec<Profile>> = LazyLock::new(|| {
    let specs: Vec<HostedSpec> =
        serde_json::from_str(HOSTED_PROFILES_JSON).expect("embedded hosted profiles must be valid");
    let mut profiles: Vec<Profile> = specs.into_iter().map(build_hosted_profile).collect();
    for dialect in registry::catalog().dialects() {
        if !NATIVELY_HOSTED_DIALECTS.contains(&dialect.identity.id.as_str()) {
            profiles.push(build_operation_profile(&dialect));
        }
    }
    profiles.push(build_cohere_v2());

    let mut completion_profiles: Vec<Profile> = vendors::all()
        .iter()
        .filter(|v| v.speaks(COMPLETIONS_DIALECT))
        .map(build_completion_profile)
        .collect();
    completion_profiles.sort_by(|a, b| a.id.cmp(&b.id));
    profiles.extend(completion_profiles);

    let mut batch_profiles: Vec<Profile> = vendors::all()
        .iter()
        .filter(|v| !v.batch_api.is_empty())
        .map(build_files_batches_profile)
        .collect();
    batch_profiles.sort_by(|a, b| a.id.cmp(&b.id));
    profiles.extend(batch_profiles);

    profiles
});

pub fn profiles() -> &'static [Profile] {
    &BUILT_IN_PROFILES
}

pub fn lookup_profile(id: &str, revision: &str) -> Result<&'static Profile, String> {
    BUILT_IN_PROFILES
        .iter()
        .find(|p| p.id == id && p.revision == revision)
        .ok_or_else(|| "unknown provider profile or unsupported profile revision".to_owned())
}

pub fn profile_hosting(id: &str) -> &'static str {
    BUILT_IN_PROFILES
        .iter()
        .find(|p| p.id == id)
        .map_or("", |p| p.hosting.as_str())
}
