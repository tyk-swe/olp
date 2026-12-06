mod health;
pub mod instance;
pub mod store;

use std::sync::atomic::{AtomicI64, Ordering};
use std::time::Duration;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const CONSUMER_STALE_AFTER: Duration = Duration::from_secs(20);
pub const EPOCH_STALE_AFTER: Duration = Duration::from_secs(60);
pub const EPOCH_CONFIRM_AFTER: Duration = Duration::from_secs(10);
pub const RECOVERY_INTERVAL: Duration = Duration::from_secs(5);
pub const EPOCH_LOCK_SEED: i64 = 0x4f4c_505f_5545;

#[derive(Debug, Error)]
pub enum CompletenessError {
    #[error("invalid request metadata gap: {0}")]
    InvalidGap(String),
    #[error("invalid request metadata checkpoint: {0}")]
    InvalidCheckpoint(String),
    #[error("budget accounting has lost events")]
    IncompleteBudgetAccounting,
    #[error("completeness database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("worker health error: {0}")]
    Worker(#[from] olp_platform::worker::WorkerError),
    #[error("stored completeness data is invalid: {0}")]
    InvalidData(String),
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "Snapshot mirrors Go completeness.Snapshot orthogonal delivery flags"
)]
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Snapshot {
    pub process_epoch: String,
    pub region: String,
    pub started_at: DateTime<Utc>,
    pub accepted: i64,
    pub persisted: i64,
    pub dropped: i64,
    pub abandoned: i64,
    pub retrying: bool,
    pub unclean: bool,
    pub closed: bool,
    pub first_loss_at: Option<DateTime<Utc>>,
    pub last_loss_at: Option<DateTime<Utc>>,
}

impl Snapshot {
    pub fn pending(&self) -> i64 {
        (self.accepted - self.persisted - self.abandoned).max(0)
    }

    pub const fn lost(&self) -> i64 {
        self.dropped + self.abandoned
    }

    pub const fn complete(&self) -> bool {
        self.dropped == 0 && self.abandoned == 0 && !self.retrying && !self.closed && !self.unclean
    }

    pub fn gracefully_drained(&self) -> bool {
        self.closed && self.pending() == 0 && !self.unclean
    }
}

pub trait SnapshotSource: Send + Sync {
    fn snapshot(&self) -> Snapshot;
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Gap {
    pub gateway_instance: String,
    pub event_count: i64,
    pub reason: String,
    pub first_observed_at: DateTime<Utc>,
    pub last_observed_at: DateTime<Utc>,
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct LossReport {
    pub reported_events: i64,
    pub reported_dropped: i64,
    pub reported_abandoned: i64,
    pub process_epoch_changed: bool,
}

#[derive(Debug, Default)]
pub struct LossCounters {
    events: AtomicI64,
    dropped: AtomicI64,
    abandoned: AtomicI64,
}

impl LossCounters {
    pub const fn new() -> Self {
        Self {
            events: AtomicI64::new(0),
            dropped: AtomicI64::new(0),
            abandoned: AtomicI64::new(0),
        }
    }

    pub fn record(&self, report: LossReport) {
        self.events
            .fetch_add(report.reported_events, Ordering::Relaxed);
        self.dropped
            .fetch_add(report.reported_dropped, Ordering::Relaxed);
        self.abandoned
            .fetch_add(report.reported_abandoned, Ordering::Relaxed);
    }

    pub fn totals(&self) -> (i64, i64, i64) {
        (
            self.events.load(Ordering::Relaxed),
            self.dropped.load(Ordering::Relaxed),
            self.abandoned.load(Ordering::Relaxed),
        )
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EpochState {
    Open,
    GracefullyClosed,
    Unresolved,
    Acknowledged,
}

impl EpochState {
    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "open" => Some(Self::Open),
            "gracefully_closed" => Some(Self::GracefullyClosed),
            "unresolved" => Some(Self::Unresolved),
            "acknowledged" => Some(Self::Acknowledged),
            _ => None,
        }
    }

    pub const fn sql_predicate(self) -> &'static str {
        match self {
            Self::Open => " AND gracefully_closed_at IS NULL AND stale_detected_at IS NULL",
            Self::GracefullyClosed => " AND gracefully_closed_at IS NOT NULL",
            Self::Unresolved => " AND stale_detected_at IS NOT NULL AND acknowledged_at IS NULL",
            Self::Acknowledged => {
                " AND stale_detected_at IS NOT NULL AND acknowledged_at IS NOT NULL"
            }
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct GatewayEpoch {
    pub gateway_instance: String,
    pub process_epoch: String,
    pub state: EpochState,
    pub started_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    pub accepted: i64,
    pub persisted: i64,
    pub dropped: i64,
    pub abandoned: i64,
    pub uncertain_event_lower_bound: i64,
    pub retrying: bool,
    pub writer_closed: bool,
    pub gracefully_closed_at: Option<DateTime<Utc>>,
    pub stale_detected_at: Option<DateTime<Utc>>,
    pub acknowledged_at: Option<DateTime<Utc>>,
    pub acknowledged_by: Option<String>,
    pub uncertainty_gap_id: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Acknowledgement {
    pub process_epoch: String,
    pub gateway_instance: String,
    pub acknowledged_at: DateTime<Utc>,
    pub acknowledged_by: Option<String>,
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Detection {
    pub candidate_epochs: i64,
    pub detected_epochs: i64,
    pub uncertain_event_lower_bound: i64,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ConsumerState {
    Unknown,
    Healthy,
    Backlogged,
    Stale,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ConsumerStatus {
    pub state: ConsumerState,
    pub pending_events: i64,
    pub lag_events: i64,
    pub oldest_pending_at: Option<DateTime<Utc>>,
    pub checked_at: Option<DateTime<Utc>>,
    pub heartbeat_age_seconds: Option<i64>,
}

impl ConsumerStatus {
    pub const fn complete(&self) -> bool {
        matches!(self.state, ConsumerState::Healthy)
    }
}

pub use instance::{gateway_instance, process_name, sanitize_host};
pub use store::{
    acknowledge_gateway_epoch, check_budget_accounting, checkpoint_epoch, classify_consumer_status,
    classify_epoch_state, detect_stale_epochs, list_gateway_epochs, loss_window_start,
    read_consumer_status, record_budget_loss, report_consumer_health, report_gap_once,
    validate_checkpoint,
};
