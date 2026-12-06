use std::future::Future;
use std::pin::Pin;

use chrono::{DateTime, Duration, Utc};
use thiserror::Error;

use crate::batches::{BatchAdapter, BatchCursor, BatchResult, BatchSettlement};

pub const ERROR_ADAPTER_UNAVAILABLE: &str = "batch_adapter_unavailable";
pub const ERROR_SUBMISSION_INTERRUPTED: &str = "submission_interrupted";
pub const ERROR_SUBMISSION_CONFLICT: &str = "submission_conflict";
pub const ERROR_SUBMISSION_AMBIGUOUS: &str = "submission_ambiguous";
pub const ERROR_ADOPTION_UNAVAILABLE: &str = "submission_adoption_unavailable";
pub const ERROR_RECONCILE_UNAVAILABLE: &str = "submission_reconcile_unavailable";
pub const ERROR_POLL_UNAVAILABLE: &str = "batch_poll_unavailable";
pub const ERROR_RESULT_READ_UNAVAILABLE: &str = "batch_result_read_unavailable";
pub const ERROR_CHECKPOINT_UNAVAILABLE: &str = "batch_checkpoint_unavailable";
pub const ERROR_RESULT_CONFLICT: &str = "result_conflict";
pub const ERROR_RESULT_TOO_LARGE: &str = "batch_result_too_large";
pub const ERROR_STORAGE_SCOPE: &str = "storage_scope";

#[derive(Debug, Error)]
pub enum UpstreamError {
    #[error("provider batch identity changed")]
    ProviderConflict,
    #[error("cloud batch output is outside configured storage")]
    StorageScope,
    #[error("provider offers no reconciliation evidence for this submission")]
    NoEvidence,
    #[error("batch result conflict")]
    ResultConflict,
    #[error("batch result too large")]
    TooLarge,
    #[error("upstream batch error: {0}")]
    Transport(String),
}

#[derive(Debug, Clone)]
pub struct UpstreamSnapshot {
    pub id: String,
    pub status: String,
    pub endpoint: String,
    pub input_file_id: String,
    pub output_file_id: String,
    pub error_file_id: String,
    pub expected: Option<i64>,
    pub created_at: DateTime<Utc>,
    pub body: Vec<u8>,
    pub terminal: bool,
}

#[derive(Debug, Clone)]
pub struct Adoption {
    pub state: String,
    pub metadata: serde_json::Value,
}

#[derive(Debug, Clone)]
pub struct ReadPageBatch {
    pub results: Vec<BatchResult>,
    pub next_cursor: BatchCursor,
}

pub type ReadResultsFuture<'a> =
    Pin<Box<dyn Future<Output = Result<(Vec<ReadPageBatch>, bool), UpstreamError>> + Send + 'a>>;

pub trait BatchUpstreamReader: Send + Sync {
    fn supports(&self, adapter: BatchAdapter) -> bool;

    fn poll<'a>(
        &'a self,
        settlement: &'a BatchSettlement,
    ) -> Pin<Box<dyn Future<Output = Result<UpstreamSnapshot, UpstreamError>> + Send + 'a>>;

    fn reconcile<'a>(
        &'a self,
        settlement: &'a BatchSettlement,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<UpstreamSnapshot>, UpstreamError>> + Send + 'a>>;

    fn read_results<'a>(
        &'a self,
        settlement: &'a BatchSettlement,
        snapshot: &'a UpstreamSnapshot,
        cursor: &'a BatchCursor,
    ) -> ReadResultsFuture<'a>;

    fn adopt(
        &self,
        settlement: &BatchSettlement,
        snapshot: &UpstreamSnapshot,
    ) -> Result<Adoption, UpstreamError>;
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ReconcileOutcome {
    Progress,
    Uncertain,
    Failed,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct PassSummary {
    pub claimed: usize,
    pub progressed: usize,
    pub uncertain: usize,
    pub failed: usize,
}

pub fn poll_backoff(attempts: i32) -> Duration {
    let shift = u32::try_from((attempts - 1).clamp(0, 9)).unwrap_or(0);
    let secs = (30_i64 << shift).min(600);
    Duration::seconds(secs)
}

pub fn error_backoff(attempts: i32) -> Duration {
    let shift = u32::try_from((attempts - 1).clamp(0, 6)).unwrap_or(0);
    let secs = (5_i64 << shift).min(300);
    Duration::seconds(secs)
}

pub fn adopted_expected(settlement: &BatchSettlement, snapshot: &UpstreamSnapshot) -> Option<i64> {
    if settlement.intent.expected_results.is_some() {
        return settlement.intent.expected_results;
    }
    if snapshot.expected == Some(0) && !snapshot.terminal {
        return None;
    }
    snapshot.expected
}
