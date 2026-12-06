pub mod jsonl;
pub mod manifest;
pub mod reconcile;
pub mod reconcile_types;
pub mod result;
pub mod result_store;
pub mod store;

use chrono::{DateTime, Utc};
use olp_protocols::wire::LineOperation;
use olp_usage::Event;
use serde::{Deserialize, Serialize};
use thiserror::Error;
use uuid::Uuid;

use crate::retained::Resource;

pub use jsonl::{hash_jsonl_lines, parse_result_line, read_result_pages};
pub use manifest::{
    BatchManifest, BatchWindow, CreateBatchRequest, FileObject, FileRecord, LINE_LIMIT, MAX_LINES,
    build_batch_request_body, file_metadata, translate_batch_lines, validate_create_batch_request,
};
pub use reconcile::BatchReconcileWorker;
pub use reconcile_types::{
    Adoption, BatchUpstreamReader, PassSummary, ReadPageBatch, ReconcileOutcome, UpstreamError,
    UpstreamSnapshot, adopted_expected, error_backoff, poll_backoff,
};
pub use result::{
    BatchResult, CloseDecision, Closing, PageResult, ResultCounts, ResultKind, build_result_event,
    close_decision, compute_gap, custom_id_digest, evidence_digest,
};
pub use store::BatchStore;

pub const MAX_LINE_BYTES: usize = 1 << 20;
pub const MAX_BATCH_BYTES: usize = 512 << 20;
pub const PAGE_SIZE: usize = 100;
pub const MAX_PAGE_BYTES: usize = 1 << 20;
const MAX_ERROR_CLASS_BYTES: usize = 120;

#[derive(Debug, Error)]
pub enum BatchError {
    #[error("batch submission outcome unknown")]
    SubmissionInFlight,
    #[error("batch settlement claim lost")]
    ClaimLost,
    #[error("batch result evidence conflicts")]
    ResultConflict,
    #[error("batch submission matches competing work")]
    SubmissionAmbiguous,
    #[error("batch result prefix changed")]
    CursorConflict,
    #[error("batch result line exceeds the limit")]
    LineTooLarge,
    #[error("batch result files exceed the limit")]
    BatchTooLarge,
    #[error("invalid batch request: {0}")]
    Invalid(String),
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("serialization error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("resource error: {0}")]
    Resource(#[from] crate::retained::ResourceError),
    #[error("usage error: {0}")]
    Usage(String),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BatchState {
    Submitting,
    SubmissionUnknown,
    Active,
    Settling,
    Settled,
    Uncertain,
    Conflict,
}

impl BatchState {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Submitting => "submitting",
            Self::SubmissionUnknown => "submission_unknown",
            Self::Active => "active",
            Self::Settling => "settling",
            Self::Settled => "settled",
            Self::Uncertain => "uncertain",
            Self::Conflict => "conflict",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "submitting" => Some(Self::Submitting),
            "submission_unknown" => Some(Self::SubmissionUnknown),
            "active" => Some(Self::Active),
            "settling" => Some(Self::Settling),
            "settled" => Some(Self::Settled),
            "uncertain" => Some(Self::Uncertain),
            "conflict" => Some(Self::Conflict),
            _ => None,
        }
    }

    pub const fn is_closed(self) -> bool {
        matches!(self, Self::Settled | Self::Uncertain)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BatchSurface {
    OpenAi,
    Anthropic,
    Gemini,
    Native,
}

impl BatchSurface {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::OpenAi => "openai",
            Self::Anthropic => "anthropic",
            Self::Gemini => "gemini",
            Self::Native => "native",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "openai" => Some(Self::OpenAi),
            "anthropic" => Some(Self::Anthropic),
            "gemini" => Some(Self::Gemini),
            "native" => Some(Self::Native),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BatchAdapter {
    #[serde(rename = "openai")]
    OpenAi,
    Together,
    Mistral,
    GeminiManaged,
    Anthropic,
    Gemini,
    Vertex,
    Bedrock,
}

impl BatchAdapter {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::OpenAi => "openai",
            Self::Together => "together",
            Self::Mistral => "mistral",
            Self::GeminiManaged => "gemini_managed",
            Self::Anthropic => "anthropic",
            Self::Gemini => "gemini",
            Self::Vertex => "vertex",
            Self::Bedrock => "bedrock",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "openai" => Some(Self::OpenAi),
            "together" => Some(Self::Together),
            "mistral" => Some(Self::Mistral),
            "gemini_managed" => Some(Self::GeminiManaged),
            "anthropic" => Some(Self::Anthropic),
            "gemini" => Some(Self::Gemini),
            "vertex" => Some(Self::Vertex),
            "bedrock" => Some(Self::Bedrock),
            _ => None,
        }
    }

    pub const fn is_managed(self) -> bool {
        matches!(self, Self::Together | Self::Mistral | Self::GeminiManaged)
    }

    pub const fn custom_id_limit(self) -> usize {
        match self {
            Self::Together => 64,
            _ => 128,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CursorPhase {
    Output,
    Error,
    VertexDone,
    Done,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct BatchCursor {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub phase: Option<CursorPhase>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub file: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub line: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub prefix_sha256: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub output_prefix_sha256: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub late_output_file: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub late_output_line: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vertex_bytes: Option<i64>,
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if requires &T"
)]
const fn is_zero(value: &i64) -> bool {
    *value == 0
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "type", content = "identity", rename_all = "snake_case")]
pub enum BatchSubmission {
    Files {
        input_file_id: String,
        local_input_file_id: String,
        endpoint: String,
        completion_window: String,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        client_metadata: Option<serde_json::Value>,
    },
    GeminiManaged {
        gemini_file: String,
        local_input_file_id: String,
        endpoint: String,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        gemini_metadata: Option<serde_json::Value>,
    },
    GeminiFile {
        gemini_file: String,
        local_input_file_id: String,
    },
    GeminiInline {},
    Vertex {
        vertex_label: String,
    },
    Bedrock {
        bedrock_client_request_token: String,
        create_body: serde_json::Value,
    },
    Anthropic {},
}

impl BatchSubmission {
    pub fn source(&self) -> &str {
        match self {
            Self::Files { input_file_id, .. } => input_file_id,
            Self::GeminiManaged { gemini_file, .. } | Self::GeminiFile { gemini_file, .. } => {
                gemini_file
            }
            Self::GeminiInline {}
            | Self::Vertex { .. }
            | Self::Bedrock { .. }
            | Self::Anthropic {} => "",
        }
    }
}

#[derive(Debug, Clone)]
pub struct BatchBinding {
    pub kind: String,
    pub api_key_id: String,
    pub route_slug: String,
    pub route_revision_id: String,
    pub provider_id: String,
    pub provider_revision_id: String,
    pub target_id: String,
    pub slot_id: String,
    pub credential_id: Option<String>,
}

impl BatchBinding {
    pub fn to_resource(&self, id: Uuid, upstream_id: impl Into<String>) -> Resource {
        let now = Utc::now();
        Resource {
            id: crate::retained::local_id(&self.kind, id),
            uuid: id,
            kind: self.kind.clone(),
            api_key_id: self.api_key_id.clone(),
            route_slug: self.route_slug.clone(),
            provider_id: self.provider_id.clone(),
            provider_revision_id: self.provider_revision_id.clone(),
            route_revision_id: self.route_revision_id.clone(),
            target_id: self.target_id.clone(),
            slot_id: self.slot_id.clone(),
            credential_id: self.credential_id.clone(),
            upstream_id: upstream_id.into(),
            state: String::new(),
            metadata: serde_json::json!({}),
            expires_at: None,
            created_at: now,
            updated_at: now,
            mutation_version: 0,
            contract_version: None,
            parent_id: None,
            submission_id: None,
            retained_accounting: None,
        }
    }
}

#[derive(Debug, Clone)]
pub struct BatchIntent {
    pub resource_id: Uuid,
    pub adapter: BatchAdapter,
    pub binding: BatchBinding,
    pub surface: BatchSurface,
    pub submission_digest: Vec<u8>,
    pub line_operation: LineOperation,
    pub template: Event,
    pub expected_results: Option<i64>,
    pub submission: BatchSubmission,
    pub creator_deadline: DateTime<Utc>,
    pub close_after: DateTime<Utc>,
}

#[derive(Debug, Clone)]
pub struct BatchSettlement {
    pub intent: BatchIntent,
    pub claim_id: Uuid,
    pub upstream_id: String,
    pub state: BatchState,
    pub cursor: BatchCursor,
    pub attempts: i32,
    pub created_at: DateTime<Utc>,
}

impl BatchSettlement {
    pub fn activated(&self, upstream_id: impl Into<String>) -> Self {
        let mut next = self.clone();
        next.upstream_id = upstream_id.into();
        next.state = BatchState::Active;
        next
    }

    pub fn with_expected(&self, expected: Option<i64>) -> Self {
        let mut next = self.clone();
        next.intent.expected_results = expected;
        next
    }

    pub fn model(&self) -> &str {
        self.intent
            .template
            .upstream_model
            .as_deref()
            .unwrap_or_default()
    }
}

pub fn clamp_error_class(class: &str) -> String {
    class.chars().take(MAX_ERROR_CLASS_BYTES).collect()
}

pub fn line_operation_str(op: LineOperation) -> &'static str {
    match op {
        LineOperation::Generation => "generation",
        LineOperation::Embeddings => "embeddings",
    }
}

pub fn parse_line_operation(raw: &str) -> Option<LineOperation> {
    match raw {
        "generation" => Some(LineOperation::Generation),
        "embeddings" => Some(LineOperation::Embeddings),
        _ => None,
    }
}
