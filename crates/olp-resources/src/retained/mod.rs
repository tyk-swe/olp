pub mod continuation;
pub mod durable;
pub mod enrichment;
pub mod evidence;
pub mod expiry;
pub mod handles;
pub mod interactions;
pub mod lifecycle;
pub mod mutations;
pub mod observation;
pub mod pending;
pub mod refs;
pub mod resolver;
pub mod settlement;
pub mod store;

use chrono::{DateTime, Utc};
use olp_domain::retained;
use serde::{Deserialize, Serialize};
use thiserror::Error;
use uuid::Uuid;

pub use continuation::{
    CONTINUATION_LIFETIME_SECS, DURABLE_CONTRACT_VERSION, DURABLE_LIFETIME_SECS,
    INTERACTION_CONTRACT, MAX_CONTINUATION_BYTES, SealedContinuation, SealedHandleClaims,
    batch_update_regresses, open_continuation_handle, seal_continuation_handle, submission_id,
    validate_contract_at, validate_durable_at, validate_interaction_contract, validate_submission,
};
pub use lifecycle::{CreationObservation, CreationResult, Lifecycle, PreparedCreation, Submission};
pub use observation::{
    DEFAULT_RETAINED_CONTAINER_MEMORY_TIER, RETAINED_SUBMISSION_MARKER_FIELD, RetainedEvidenceLine,
    RetainedObservation, enrich_retained, normalize_retained_evidence, normalize_retained_lines,
    observe_retained, observe_retained_expiry, retained_component, retained_deletion_terminates,
    retained_file_metadata_fields, retained_observation_digest,
    valid_retained_container_memory_tier,
};
pub use resolver::{
    PinResolver, Reference, ResolvedPin, correlate_adoption, match_pinned_target, poll_path,
    references_in_request,
};
pub use settlement::{
    EvidenceSubmission, RetainedAccounting, RetainedClaim, SettlementStore,
    validate_evidence_submission, validate_retained_accounting,
};
pub use store::{
    BatchRecovery, BatchRecoveryEvidence, ExpiryFailures, ListCursor, ResourceStore,
    prepare_resource_for_put,
};

pub const KIND_FILE: &str = "file";
pub const KIND_BATCH: &str = "batch";
pub const KIND_RESPONSE: &str = "response";
pub const KIND_CONTINUATION: &str = "continuation";
pub const KIND_STRICT_RESPONSE: &str = "strict_response";
pub const KIND_INTERACTION: &str = "interaction";
pub const KIND_STRICT_FILE: &str = "strict_file";
pub const KIND_STRICT_BATCH: &str = "strict_batch";
pub const KIND_ANTHROPIC_FILE: &str = "anthropic_file";
pub const KIND_ANTHROPIC_BATCH: &str = "anthropic_batch";
pub const KIND_GEMINI_UPLOAD: &str = "gemini_upload";
pub const KIND_GEMINI_FILE: &str = "gemini_file";
pub const KIND_GEMINI_BATCH: &str = "gemini_batch";
pub const KIND_CLOUD_BATCH: &str = "cloud_batch";

pub const STATE_DELETED: &str = "deleted";
pub const STATE_DISPATCHING: &str = "dispatching";
pub const STATE_READY: &str = "ready";
pub const STATE_UNKNOWN: &str = "outcome_unknown";

pub const METADATA_LIMIT: usize = 16_384;

#[derive(Debug, Error)]
pub enum ResourceError {
    #[error("provider resource not found")]
    NotFound,
    #[error("provider resource metadata exceeds 16 KiB")]
    MetadataTooLarge,
    #[error("submission identity is invalid or outside its replay window")]
    InvalidSubmission,
    #[error("encrypted resource contract unavailable")]
    ContractUnavailable,
    #[error("resource state transition is not available")]
    InvalidTransition,
    #[error("continuation payload exceeds its bound")]
    PayloadTooLarge,
    #[error("retained submission identity conflicts")]
    SubmissionConflict,
    #[error("retained creation metadata is invalid: {0}")]
    InvalidRetainedMetadata(String),
    #[error("retained usage evidence conflicts with existing coverage")]
    EvidenceConflict,
    #[error("retained settlement is closed")]
    SettlementClosed,
    #[error("cost owner has unsettled background generation usage")]
    PendingUsage,
    #[error("provider resource credential unavailable")]
    CredentialUnavailable,
    #[error("provider resource revision unavailable")]
    RevisionUnavailable,
    #[error("tenant boundary violation: caller does not own resource")]
    TenantBoundaryViolation,
    #[error("resource handle has expired")]
    Expired,
    #[error("reload the active master key before writing secrets")]
    StaleActiveKeyVersion,
    #[error("secret operation failed: {0}")]
    Secret(#[from] olp_platform::secrets::SecretError),
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("serialization error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("usage error: {0}")]
    Usage(String),
    #[error("routing error: {0}")]
    Routing(String),
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct TenantBoundary {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub org_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    pub api_key_id: String,
}

impl TenantBoundary {
    pub fn new(
        org_id: Option<String>,
        project_id: Option<String>,
        api_key_id: impl Into<String>,
    ) -> Self {
        Self {
            org_id,
            project_id,
            api_key_id: api_key_id.into(),
        }
    }

    pub fn for_api_key(api_key_id: impl Into<String>) -> Self {
        Self {
            org_id: None,
            project_id: None,
            api_key_id: api_key_id.into(),
        }
    }

    pub fn verify_owner(&self, expected: &Self) -> Result<(), ResourceError> {
        if self.api_key_id.is_empty() || self.api_key_id != expected.api_key_id {
            return Err(ResourceError::TenantBoundaryViolation);
        }
        if self.org_id != expected.org_id || self.project_id != expected.project_id {
            return Err(ResourceError::TenantBoundaryViolation);
        }
        Ok(())
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Resource {
    pub id: String,
    #[serde(skip)]
    pub uuid: Uuid,
    pub kind: String,
    pub api_key_id: String,
    pub route_slug: String,
    pub provider_id: String,
    pub provider_revision_id: String,
    pub route_revision_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub target_id: String,
    pub slot_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credential_id: Option<String>,
    pub upstream_id: String,
    pub state: String,
    pub metadata: serde_json::Value,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expires_at: Option<DateTime<Utc>>,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    #[serde(skip)]
    pub mutation_version: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub contract_version: Option<String>,
    #[serde(skip)]
    pub parent_id: Option<Uuid>,
    #[serde(skip)]
    pub submission_id: Option<String>,
    #[serde(skip)]
    pub retained_accounting: Option<RetainedAccounting>,
}

impl Resource {
    pub fn native_identity(&self) -> NativeIdentity {
        NativeIdentity {
            kind: self.kind.clone(),
            api_key_id: self.api_key_id.clone(),
            route_slug: self.route_slug.clone(),
            provider_id: self.provider_id.clone(),
            provider_revision_id: self.provider_revision_id.clone(),
            route_revision_id: self.route_revision_id.clone(),
            target_id: self.target_id.clone(),
            slot_id: self.slot_id.clone(),
            credential_id: self.credential_id.clone(),
            upstream_id: self.upstream_id.clone(),
            parent_id: self.parent_id,
        }
    }

    pub fn metadata_bytes(&self) -> Result<Vec<u8>, ResourceError> {
        Ok(serde_json::to_vec(&self.metadata)?)
    }

    pub fn enforce_owner(&self, api_key_id: &str) -> Result<(), ResourceError> {
        if api_key_id.is_empty() || self.api_key_id != api_key_id {
            return Err(ResourceError::TenantBoundaryViolation);
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NativeIdentity {
    pub kind: String,
    pub api_key_id: String,
    pub route_slug: String,
    pub provider_id: String,
    pub provider_revision_id: String,
    pub route_revision_id: String,
    pub target_id: String,
    pub slot_id: String,
    pub credential_id: Option<String>,
    pub upstream_id: String,
    pub parent_id: Option<Uuid>,
}

pub fn local_id(kind: &str, id: Uuid) -> String {
    format!("{kind}_{}", id.simple())
}

pub fn parse_local_id(local: &str) -> Result<(String, Uuid), ResourceError> {
    let Some((kind, rest)) = local.rsplit_once('_') else {
        return Err(ResourceError::NotFound);
    };
    if kind.is_empty() || rest.len() != 32 {
        return Err(ResourceError::NotFound);
    }
    let formatted = format!(
        "{}-{}-{}-{}-{}",
        &rest[0..8],
        &rest[8..12],
        &rest[12..16],
        &rest[16..20],
        &rest[20..32]
    );
    let id = Uuid::parse_str(&formatted).map_err(|_| ResourceError::NotFound)?;
    if id.is_nil() || local_id(kind, id) != local || !known_resource_kind(kind) {
        return Err(ResourceError::NotFound);
    }
    Ok((kind.to_owned(), id))
}

pub fn known_resource_kind(kind: &str) -> bool {
    matches!(
        kind,
        KIND_FILE
            | KIND_BATCH
            | KIND_RESPONSE
            | KIND_CONTINUATION
            | KIND_STRICT_RESPONSE
            | KIND_INTERACTION
            | KIND_STRICT_FILE
            | KIND_STRICT_BATCH
            | KIND_ANTHROPIC_FILE
            | KIND_ANTHROPIC_BATCH
            | KIND_GEMINI_UPLOAD
            | KIND_GEMINI_FILE
            | KIND_GEMINI_BATCH
            | KIND_CLOUD_BATCH
    ) || retained::kinds().contains(&kind)
}

pub fn owns_pending_usage(kind: &str) -> bool {
    matches!(
        kind,
        KIND_RESPONSE | KIND_STRICT_RESPONSE | KIND_INTERACTION
    )
}

pub fn durable_kind(kind: &str) -> bool {
    matches!(kind, KIND_STRICT_FILE | KIND_STRICT_BATCH)
}

pub fn valid_interaction_state(status: &str) -> bool {
    matches!(
        status,
        "created"
            | STATE_DELETED
            | "in_progress"
            | "requires_action"
            | "completed"
            | "failed"
            | "cancelled"
            | "incomplete"
    )
}

pub fn interaction_turn_finished(status: &str) -> bool {
    matches!(
        status,
        "completed" | "failed" | "cancelled" | "incomplete" | "requires_action"
    )
}
