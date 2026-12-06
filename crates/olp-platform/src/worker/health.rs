use std::fmt;
use std::future::Future;
use std::pin::Pin;

use sqlx::{PgPool, Postgres, Transaction};
use thiserror::Error;

pub const CHECKPOINT_TASK_SQL: &str = "INSERT INTO olp.worker_task_health \
    (task, checked_at, last_success_at, last_progress_at, \
     successes_total, failures_total, skipped_total) \
VALUES ($1, clock_timestamp(), \
    CASE WHEN $2 THEN clock_timestamp() ELSE NULL END, \
    CASE WHEN $3 THEN clock_timestamp() ELSE NULL END, $4, $5, $6) \
ON CONFLICT (task) DO UPDATE SET \
    checked_at = GREATEST(worker_task_health.checked_at, EXCLUDED.checked_at), \
    last_success_at = CASE WHEN $2 \
        THEN GREATEST(worker_task_health.last_success_at, EXCLUDED.last_success_at) \
        ELSE worker_task_health.last_success_at END, \
    last_progress_at = CASE WHEN $3 \
        THEN GREATEST(worker_task_health.last_progress_at, EXCLUDED.last_progress_at) \
        ELSE worker_task_health.last_progress_at END, \
    successes_total = worker_task_health.successes_total + EXCLUDED.successes_total, \
    failures_total = worker_task_health.failures_total + EXCLUDED.failures_total, \
    skipped_total = worker_task_health.skipped_total + EXCLUDED.skipped_total";

pub const REGIONAL_CHECKPOINT_TASK_SQL: &str = "INSERT INTO olp.regional_worker_task_health \
    (region, task, checked_at, last_success_at, last_progress_at, \
     successes_total, failures_total, skipped_total) \
VALUES ($7, $1, clock_timestamp(), \
    CASE WHEN $2 THEN clock_timestamp() ELSE NULL END, \
    CASE WHEN $3 THEN clock_timestamp() ELSE NULL END, $4, $5, $6) \
ON CONFLICT (region, task) DO UPDATE SET \
    checked_at = GREATEST(regional_worker_task_health.checked_at, EXCLUDED.checked_at), \
    last_success_at = CASE WHEN $2 \
        THEN GREATEST(regional_worker_task_health.last_success_at, EXCLUDED.last_success_at) \
        ELSE regional_worker_task_health.last_success_at END, \
    last_progress_at = CASE WHEN $3 \
        THEN GREATEST(regional_worker_task_health.last_progress_at, EXCLUDED.last_progress_at) \
        ELSE regional_worker_task_health.last_progress_at END, \
    successes_total = regional_worker_task_health.successes_total + EXCLUDED.successes_total, \
    failures_total = regional_worker_task_health.failures_total + EXCLUDED.failures_total, \
    skipped_total = regional_worker_task_health.skipped_total + EXCLUDED.skipped_total";

#[derive(Debug, Error)]
pub enum WorkerError {
    #[error("checkpoint worker task {task}: {source}")]
    Checkpoint {
        task: Task,
        #[source]
        source: sqlx::Error,
    },
    #[error("checkpoint regional worker task {task}: {source}")]
    RegionalCheckpoint {
        task: Task,
        #[source]
        source: sqlx::Error,
    },
    #[error("checkpoint worker task {task} failed: {message}")]
    Custom { task: Task, message: String },
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Task {
    RequestMetadataConsumer,
    EpochDetection,
    MediaReconciliation,
    BatchSettlement,
    RetainedSettlement,
    Maintenance,
    CostReconciliation,
    ExecutionDebits,
    NotificationDelivery,
    ManagedExportDelivery,
    GrantRefresh,
    HealthProbes,
    ExportDelivery,
    BillingImport,
    FocusExport,
    CodeAllowanceRead,
}

impl Task {
    pub const ALL: [Self; 16] = [
        Self::RequestMetadataConsumer,
        Self::EpochDetection,
        Self::MediaReconciliation,
        Self::BatchSettlement,
        Self::RetainedSettlement,
        Self::Maintenance,
        Self::CostReconciliation,
        Self::ExecutionDebits,
        Self::NotificationDelivery,
        Self::ManagedExportDelivery,
        Self::GrantRefresh,
        Self::HealthProbes,
        Self::ExportDelivery,
        Self::BillingImport,
        Self::FocusExport,
        Self::CodeAllowanceRead,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::RequestMetadataConsumer => "request_metadata_consumer",
            Self::EpochDetection => "request_metadata_gateway_epoch_detection",
            Self::MediaReconciliation => "media_reconciliation",
            Self::BatchSettlement => "batch_settlement",
            Self::RetainedSettlement => "retained_settlement",
            Self::Maintenance => "maintenance",
            Self::CostReconciliation => "cost_reconciliation",
            Self::ExecutionDebits => "execution_debits",
            Self::NotificationDelivery => "notification_delivery",
            Self::ManagedExportDelivery => "managed_export_delivery",
            Self::GrantRefresh => "grant_refresh",
            Self::HealthProbes => "health_probes",
            Self::ExportDelivery => "export_delivery",
            Self::BillingImport => "billing_import",
            Self::FocusExport => "focus_export",
            Self::CodeAllowanceRead => "code_allowance_read",
        }
    }

    pub fn parse(name: &str) -> Option<Self> {
        Self::ALL.iter().copied().find(|task| task.as_str() == name)
    }

    pub const fn stale_after_secs(self) -> i64 {
        match self {
            Self::RequestMetadataConsumer
            | Self::EpochDetection
            | Self::MediaReconciliation
            | Self::GrantRefresh => 20,
            Self::ExportDelivery => 30,
            Self::CodeAllowanceRead => 60,
            _ => 180,
        }
    }

    pub const fn is_regional(self) -> bool {
        matches!(
            self,
            Self::RequestMetadataConsumer | Self::CostReconciliation | Self::HealthProbes
        )
    }
}

impl fmt::Display for Task {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Outcome {
    Success,
    Failure,
    Skipped,
}

impl Outcome {
    pub const fn counters(self) -> (bool, i64, i64, i64) {
        match self {
            Self::Success => (true, 1, 0, 0),
            Self::Failure => (false, 0, 1, 0),
            Self::Skipped => (false, 0, 0, 1),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CheckpointRecord {
    pub task: Task,
    pub region: Option<String>,
    pub outcome: Outcome,
    pub progress: bool,
}

pub trait CheckpointStore: Send + Sync {
    fn record<'a>(
        &'a self,
        record: CheckpointRecord,
    ) -> Pin<Box<dyn Future<Output = Result<(), WorkerError>> + Send + 'a>>;
}

impl CheckpointStore for PgPool {
    fn record<'a>(
        &'a self,
        record: CheckpointRecord,
    ) -> Pin<Box<dyn Future<Output = Result<(), WorkerError>> + Send + 'a>> {
        Box::pin(async move {
            let (success, successes, failures, skipped) = record.outcome.counters();
            sqlx::query(CHECKPOINT_TASK_SQL)
                .bind(record.task.as_str())
                .bind(success)
                .bind(record.progress)
                .bind(successes)
                .bind(failures)
                .bind(skipped)
                .execute(self)
                .await
                .map_err(|source| WorkerError::Checkpoint {
                    task: record.task,
                    source,
                })?;

            if let Some(region) = record.region.as_deref().filter(|r| !r.is_empty())
                && record.task.is_regional()
            {
                sqlx::query(REGIONAL_CHECKPOINT_TASK_SQL)
                    .bind(record.task.as_str())
                    .bind(success)
                    .bind(record.progress)
                    .bind(successes)
                    .bind(failures)
                    .bind(skipped)
                    .bind(region)
                    .execute(self)
                    .await
                    .map_err(|source| WorkerError::RegionalCheckpoint {
                        task: record.task,
                        source,
                    })?;
            }
            Ok(())
        })
    }
}

#[derive(Debug, Clone)]
pub struct Reporter {
    task: Task,
    region: Option<String>,
}

impl Reporter {
    pub fn new(task: Task, region: Option<String>) -> Self {
        Self { task, region }
    }

    pub const fn task(&self) -> Task {
        self.task
    }

    pub async fn checkpoint(
        &self,
        store: &dyn CheckpointStore,
        outcome: Outcome,
        progress: bool,
    ) -> Result<(), WorkerError> {
        store
            .record(CheckpointRecord {
                task: self.task,
                region: self.region.clone(),
                outcome,
                progress,
            })
            .await
    }

    pub async fn checkpoint_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        outcome: Outcome,
        progress: bool,
    ) -> Result<(), WorkerError> {
        let (success, successes, failures, skipped) = outcome.counters();
        sqlx::query(CHECKPOINT_TASK_SQL)
            .bind(self.task.as_str())
            .bind(success)
            .bind(progress)
            .bind(successes)
            .bind(failures)
            .bind(skipped)
            .execute(&mut **tx)
            .await
            .map_err(|source| WorkerError::Checkpoint {
                task: self.task,
                source,
            })?;

        if let Some(region) = self.region.as_deref().filter(|r| !r.is_empty())
            && self.task.is_regional()
        {
            sqlx::query(REGIONAL_CHECKPOINT_TASK_SQL)
                .bind(self.task.as_str())
                .bind(success)
                .bind(progress)
                .bind(successes)
                .bind(failures)
                .bind(skipped)
                .bind(region)
                .execute(&mut **tx)
                .await
                .map_err(|source| WorkerError::RegionalCheckpoint {
                    task: self.task,
                    source,
                })?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tasks_parse_and_report_staleness_and_regionality() {
        assert_eq!(Task::ALL.len(), 16);
        for task in Task::ALL {
            assert_eq!(Task::parse(task.as_str()), Some(task));
        }
        assert_eq!(Task::parse("nonexistent"), None);

        assert_eq!(Task::RequestMetadataConsumer.stale_after_secs(), 20);
        assert_eq!(Task::ExportDelivery.stale_after_secs(), 30);
        assert_eq!(Task::CodeAllowanceRead.stale_after_secs(), 60);
        assert_eq!(Task::Maintenance.stale_after_secs(), 180);

        assert!(Task::RequestMetadataConsumer.is_regional());
        assert!(Task::CostReconciliation.is_regional());
        assert!(Task::HealthProbes.is_regional());
        assert!(!Task::Maintenance.is_regional());

        assert_eq!(Outcome::Success.counters(), (true, 1, 0, 0));
        assert_eq!(Outcome::Failure.counters(), (false, 0, 1, 0));
        assert_eq!(Outcome::Skipped.counters(), (false, 0, 0, 1));
    }
}
