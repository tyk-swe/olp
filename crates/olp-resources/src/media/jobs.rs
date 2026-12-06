use chrono::{DateTime, Duration, Utc};
use olp_domain::media::MediaOperation;
use olp_protocols::wire::VideoJobState;
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::media::transform::VideoJobResult;
use crate::media::{Order, valid_upstream_job_id};

pub use crate::media::job_service::{MediaJobService, MediaJobTransport};
pub use crate::media::job_store::MediaJobStore;

pub const POLL_GATE_SECONDS: i64 = 5;
pub const POLL_INTERVAL_SECS: i64 = 5;
pub const RETENTION_SECS: i64 = 30 * 24 * 3600;
pub const LEASE_SLACK_SECS: i64 = 60;
const MAX_BACKOFF_SECS: i64 = 300;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum JobLifecycle {
    Creating,
    Active,
    CreateAmbiguous,
    CreateCleanupPending,
    DeletePending,
    Deleted,
}

impl JobLifecycle {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Creating => "creating",
            Self::Active => "active",
            Self::CreateAmbiguous => "create_ambiguous",
            Self::CreateCleanupPending => "create_cleanup_pending",
            Self::DeletePending => "delete_pending",
            Self::Deleted => "deleted",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "creating" => Some(Self::Creating),
            "active" => Some(Self::Active),
            "create_ambiguous" => Some(Self::CreateAmbiguous),
            "create_cleanup_pending" => Some(Self::CreateCleanupPending),
            "delete_pending" => Some(Self::DeletePending),
            "deleted" => Some(Self::Deleted),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum JobState {
    Queued,
    Running,
    Succeeded,
    Failed,
    Cancelled,
}

impl JobState {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Queued => "queued",
            Self::Running => "running",
            Self::Succeeded => "succeeded",
            Self::Failed => "failed",
            Self::Cancelled => "cancelled",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "queued" => Some(Self::Queued),
            "running" => Some(Self::Running),
            "succeeded" => Some(Self::Succeeded),
            "failed" => Some(Self::Failed),
            "cancelled" => Some(Self::Cancelled),
            _ => None,
        }
    }

    pub const fn polling(self) -> bool {
        matches!(self, Self::Queued | Self::Running)
    }

    pub const fn is_terminal(self) -> bool {
        matches!(self, Self::Succeeded | Self::Failed | Self::Cancelled)
    }
}

pub const fn can_transition_lifecycle(from: JobLifecycle, to: JobLifecycle) -> bool {
    matches!(
        (from, to),
        (
            JobLifecycle::Creating,
            JobLifecycle::Active
                | JobLifecycle::CreateAmbiguous
                | JobLifecycle::CreateCleanupPending
                | JobLifecycle::Deleted,
        ) | (
            JobLifecycle::CreateAmbiguous,
            JobLifecycle::CreateAmbiguous
                | JobLifecycle::CreateCleanupPending
                | JobLifecycle::Deleted,
        ) | (
            JobLifecycle::CreateCleanupPending,
            JobLifecycle::CreateCleanupPending | JobLifecycle::Deleted,
        ) | (JobLifecycle::Active, JobLifecycle::DeletePending)
            | (JobLifecycle::DeletePending, JobLifecycle::Deleted)
    )
}

pub const fn can_transition_state(from: JobState, to: JobState) -> bool {
    match from {
        JobState::Queued => true,
        JobState::Running => !matches!(to, JobState::Queued),
        JobState::Succeeded | JobState::Failed | JobState::Cancelled => {
            matches!(
                (from, to),
                (JobState::Succeeded, JobState::Succeeded)
                    | (JobState::Failed, JobState::Failed)
                    | (JobState::Cancelled, JobState::Cancelled)
            )
        }
    }
}

#[derive(Debug, Clone)]
pub struct JobRecord {
    pub id: String,
    pub strict_contract: bool,
    pub caller_credential: bool,
    pub upstream_job_id: Option<String>,
    pub api_key_id: String,
    pub project_id: Option<String>,
    pub provider_id: String,
    pub provider_name: String,
    pub upstream_model: String,
    pub route_slug: String,
    pub operation: MediaOperation,
    pub surface: String,
    pub state: JobState,
    pub lifecycle: JobLifecycle,
    pub progress_percent: Option<f32>,
    pub expires_at: Option<DateTime<Utc>>,
    pub error_class: Option<String>,
    pub completed_at: Option<DateTime<Utc>>,
    pub last_polled_at: Option<DateTime<Utc>>,
    pub reconciliation_error: Option<String>,
    pub deleted_at: Option<DateTime<Utc>>,
    pub runtime_generation_id: String,
    pub provider_revision_id: String,
    pub credential_version_id: Option<String>,
    pub slot_id: String,
    pub reconciliation_claim_id: Option<String>,
    pub reconciliation_attempts: i32,
    pub next_reconciliation_at: DateTime<Utc>,
    pub last_reconciliation_at: Option<DateTime<Utc>>,
    pub etag: String,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
}

impl JobRecord {
    pub const fn content_available(&self) -> bool {
        matches!(self.state, JobState::Succeeded) && matches!(self.lifecycle, JobLifecycle::Active)
    }

    pub fn upstream(&self) -> Option<&str> {
        self.upstream_job_id
            .as_deref()
            .filter(|id| valid_upstream_job_id(id))
    }
}

#[derive(Debug, Clone)]
pub struct ClaimedJob {
    pub record: JobRecord,
    pub claim_id: String,
}

impl ClaimedJob {
    pub fn fence(&self) -> Fence {
        Fence {
            claim: Some(self.claim_id.clone()),
        }
    }
}

#[derive(Debug, Clone, Default)]
pub struct Fence {
    pub claim: Option<String>,
}

impl Fence {
    pub const fn unfenced() -> Self {
        Self { claim: None }
    }
}

#[derive(Debug, Clone)]
pub struct Reservation {
    pub id: String,
    pub strict_contract: bool,
    pub runtime_generation_id: String,
    pub provider_revision_id: String,
    pub api_key_id: String,
    pub provider_id: String,
    pub upstream_model: String,
    pub route_slug: String,
    pub surface: String,
    pub credential_version_id: Option<String>,
    pub slot_id: String,
    pub stale_after: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone)]
pub struct JobUpdate {
    pub state: JobState,
    pub progress: Option<f32>,
    pub expires: Option<DateTime<Utc>>,
    pub failure: Option<String>,
    pub polled: DateTime<Utc>,
}

pub fn observe_video_result(video: &VideoJobResult, at: DateTime<Utc>) -> Option<JobUpdate> {
    let observed = VideoJobState::of(&video.status)?;
    if let Some(p) = video.progress
        && (!p.is_finite() || !(0.0..=100.0).contains(&p))
    {
        return None;
    }
    let state = match observed {
        VideoJobState::Queued => JobState::Queued,
        VideoJobState::Running => JobState::Running,
        VideoJobState::Succeeded => JobState::Succeeded,
        VideoJobState::Failed => JobState::Failed,
    };
    let failure = if state == JobState::Failed {
        video.error_code.clone()
    } else {
        None
    };
    let expires = video
        .expires_at
        .and_then(|ts| DateTime::from_timestamp(ts, 0));
    Some(JobUpdate {
        state,
        progress: video.progress,
        expires,
        failure,
        polled: at,
    })
}

pub fn refreshable(record: &JobRecord, now: DateTime<Utc>) -> bool {
    match record.lifecycle {
        JobLifecycle::CreateAmbiguous
        | JobLifecycle::CreateCleanupPending
        | JobLifecycle::DeletePending => true,
        JobLifecycle::Creating => record.next_reconciliation_at <= now,
        JobLifecycle::Active => record.upstream_job_id.is_some() && record.state.polling(),
        JobLifecycle::Deleted => false,
    }
}

pub fn job_retired(record: &JobRecord, now: DateTime<Utc>) -> bool {
    record.expires_at.is_some_and(|exp| exp <= now)
        || record.created_at < now - Duration::seconds(RETENTION_SECS)
}

pub fn next_terminal(record: &JobRecord, now: DateTime<Utc>) -> DateTime<Utc> {
    let next = now + Duration::hours(24);
    if record.lifecycle != JobLifecycle::Active {
        return next;
    }
    let mut deadline = record.created_at + Duration::seconds(RETENTION_SECS);
    if let Some(exp) = record.expires_at
        && exp < deadline
    {
        deadline = exp;
    }
    if deadline > next {
        next
    } else if deadline < now {
        now
    } else {
        deadline
    }
}

pub fn schedule_next(
    record: &JobRecord,
    attempts: i32,
    error_code: Option<&str>,
    now: DateTime<Utc>,
) -> (DateTime<Utc>, Option<String>) {
    if let Some(err) = error_code {
        let message = if err.is_empty() {
            "reconciliation_failed"
        } else {
            err
        };
        let clamped: String = message.chars().take(120).collect();
        let shift = u32::try_from(attempts.clamp(0, 6)).unwrap_or(0);
        let delay = (5_i64 << shift).min(MAX_BACKOFF_SECS);
        return (now + Duration::seconds(delay), Some(clamped));
    }
    if record.lifecycle == JobLifecycle::Active && record.state.polling() {
        return (now + Duration::seconds(POLL_INTERVAL_SECS), None);
    }
    (next_terminal(record, now), None)
}

#[derive(Debug, Clone)]
pub struct JobPosition {
    pub created_at: DateTime<Utc>,
    pub id: String,
}

#[derive(Debug, Clone, Default)]
pub struct JobScope {
    pub ids: Vec<String>,
    pub restricted: bool,
}

impl JobScope {
    pub const fn everything() -> Self {
        Self {
            ids: Vec::new(),
            restricted: false,
        }
    }

    pub fn only(ids: Vec<String>) -> Self {
        Self {
            ids,
            restricted: true,
        }
    }

    pub fn param(&self) -> Option<&[String]> {
        self.restricted.then_some(self.ids.as_slice())
    }
}

#[derive(Debug, Clone)]
pub struct JobQuery {
    pub projects: JobScope,
    pub routes: JobScope,
    pub api_key_id: Option<String>,
    pub provider_id: Option<String>,
    pub operation: Option<MediaOperation>,
    pub surface: Option<String>,
    pub state: Option<JobState>,
    pub lifecycle: Option<JobLifecycle>,
    pub created_after: Option<DateTime<Utc>>,
    pub created_before: Option<DateTime<Utc>>,
    pub after: Option<JobPosition>,
    pub order: Order,
    pub limit: i64,
}

#[derive(Debug, Clone)]
pub struct JobPage {
    pub items: Vec<JobRecord>,
    pub more: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct JobSummary {
    pub pending: i64,
    pub stale: i64,
    pub failed: i64,
    pub oldest_pending_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum JobErrorKind {
    Database,
    NotFound,
    Changed,
    Conflict,
    Invalid,
    Busy,
    CallerCredential,
}

#[derive(Debug, Error)]
#[error("{message}")]
pub struct JobError {
    pub kind: JobErrorKind,
    pub message: String,
}

impl JobError {
    pub fn new(kind: JobErrorKind, message: impl Into<String>) -> Self {
        Self {
            kind,
            message: message.into(),
        }
    }

    pub fn not_found() -> Self {
        Self::new(JobErrorKind::NotFound, "media job was not found")
    }

    pub fn changed() -> Self {
        Self::new(
            JobErrorKind::Changed,
            "media job changed; refresh and retry",
        )
    }

    pub fn invalid(msg: impl Into<String>) -> Self {
        Self::new(JobErrorKind::Invalid, msg)
    }

    pub fn busy(msg: impl Into<String>) -> Self {
        Self::new(JobErrorKind::Busy, msg)
    }

    pub fn db(err: &sqlx::Error) -> Self {
        if matches!(err, sqlx::Error::RowNotFound) {
            return Self::not_found();
        }
        Self::new(
            JobErrorKind::Database,
            format!("media job store unavailable: {err}"),
        )
    }
}
