mod sql;

use std::future::Future;
use std::pin::Pin;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Timelike, Utc};
use sqlx::{PgConnection, PgPool, Postgres, Row, Transaction};

use crate::event::{FUTURE_SKEW_MINUTES, REPLAY_HORIZON_DAYS};

use sql::{
    GAP_ROLLUP_SQL, PURGE_ANCHORS_SQL, PURGE_EPOCHS_SQL, PURGE_RECEIPTS_SQL, PURGE_REQUESTS_SQL,
    ROLLUP_USAGE_SQL,
};

pub const MAINTENANCE_LOCK_ID: i64 = 0x4f4c_505f_4d54;
pub const MAINTENANCE_INTERVAL: Duration = Duration::from_secs(60);
pub const RETENTION_BATCH: i64 = 50_000;
pub const RECEIPT_BATCH: i64 = 250_000;
pub const COMMITMENT_BATCH: i32 = 512;
pub const DEFAULT_REQUEST_DAYS: i64 = 30;
pub const DEFAULT_USAGE_DAYS: i64 = 90;
pub const DEFAULT_AUDIT_DAYS: i64 = 365;
pub const MIN_RETENTION_DAYS: i64 = 1;
pub const MAX_RETENTION_DAYS: i64 = 3650;
pub const ESTIMATE_PAIRED: &str =
    "usage_observed AND input_tokens IS NOT NULL AND estimated_input_tokens IS NOT NULL";

#[derive(Debug, thiserror::Error)]
pub enum RetentionError {
    #[error("retention setting {key} is invalid: {value:?}")]
    InvalidSetting { key: String, value: String },
    #[error("retention database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("external purge error: {0}")]
    Purge(String),
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct MaintenanceReport {
    pub lock_acquired: bool,
    pub history_cutoff: Option<DateTime<Utc>>,
    pub rollup_rows: i64,
    pub gap_rollup_rows: i64,
    pub request_rows: i64,
    pub usage_rows: i64,
    pub audit_rows: i64,
    pub gap_rows: i64,
    pub epoch_rows: i64,
    pub receipt_rows: i64,
    pub extra_rows: i64,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RetentionCutoffs {
    pub request: DateTime<Utc>,
    pub usage: DateTime<Utc>,
    pub audit: DateTime<Utc>,
}

impl RetentionCutoffs {
    pub fn history_cutoff(&self) -> DateTime<Utc> {
        self.request.min(self.usage)
    }

    pub fn anchor_cutoff(&self) -> DateTime<Utc> {
        truncate_to_hour(self.history_cutoff())
    }
}

pub fn validate_retention_days(key: &str, raw: &str) -> Result<i64, RetentionError> {
    let days: i64 = raw.parse().map_err(|_| RetentionError::InvalidSetting {
        key: key.to_owned(),
        value: raw.to_owned(),
    })?;
    if !(MIN_RETENTION_DAYS..=MAX_RETENTION_DAYS).contains(&days) {
        return Err(RetentionError::InvalidSetting {
            key: key.to_owned(),
            value: raw.to_owned(),
        });
    }
    Ok(days)
}

pub fn compute_cutoffs(
    now: DateTime<Utc>,
    request_days: i64,
    usage_days: i64,
    audit_days: i64,
) -> RetentionCutoffs {
    RetentionCutoffs {
        request: now - TimeDelta::days(request_days),
        usage: now - TimeDelta::days(usage_days),
        audit: now - TimeDelta::days(audit_days),
    }
}

pub fn truncate_to_hour(at: DateTime<Utc>) -> DateTime<Utc> {
    at.with_minute(0)
        .and_then(|t| t.with_second(0))
        .and_then(|t| t.with_nanosecond(0))
        .unwrap_or(at)
}

pub type ExternalPurgeFn = Box<
    dyn for<'a> Fn(
            &'a mut Transaction<'_, Postgres>,
            DateTime<Utc>,
            i64,
        ) -> Pin<Box<dyn Future<Output = Result<i64, String>> + Send + 'a>>
        + Send
        + Sync,
>;

pub async fn retention_days(pool: &PgPool) -> Result<i64, RetentionError> {
    let raw: Option<String> =
        sqlx::query_scalar("SELECT value FROM olp.settings WHERE key = 'retention.usage_days'")
            .fetch_optional(pool)
            .await?;
    match raw {
        None => Ok(DEFAULT_USAGE_DAYS),
        Some(value) => validate_retention_days("retention.usage_days", &value),
    }
}

pub async fn maintain_commitments(
    pool: &PgPool,
    now: DateTime<Utc>,
    retained: DateTime<Utc>,
) -> Result<(), RetentionError> {
    sqlx::query("SELECT olp.materialize_commitments($1, $2, $3)")
        .bind(now)
        .bind(retained)
        .bind(COMMITMENT_BATCH)
        .execute(pool)
        .await?;
    Ok(())
}

pub async fn run_maintenance(
    pool: &PgPool,
    now: DateTime<Utc>,
    extra_purges: &[(&ExternalPurgeFn, DateTime<Utc>)],
) -> Result<MaintenanceReport, RetentionError> {
    let mut conn = pool.acquire().await?;
    let locked: bool = sqlx::query_scalar("SELECT pg_try_advisory_lock($1)")
        .bind(MAINTENANCE_LOCK_ID)
        .fetch_one(&mut *conn)
        .await?;
    if !locked {
        return Ok(MaintenanceReport::default());
    }
    let result = run_maintenance_locked(&mut conn, now, extra_purges).await;
    let _ = sqlx::query("SELECT pg_advisory_unlock($1)")
        .bind(MAINTENANCE_LOCK_ID)
        .execute(&mut *conn)
        .await;
    result
}

async fn run_maintenance_locked(
    conn: &mut PgConnection,
    now: DateTime<Utc>,
    extra_purges: &[(&ExternalPurgeFn, DateTime<Utc>)],
) -> Result<MaintenanceReport, RetentionError> {
    let cutoffs = load_cutoffs(conn, now).await?;
    let mut report = MaintenanceReport {
        lock_acquired: true,
        history_cutoff: Some(cutoffs.history_cutoff()),
        ..MaintenanceReport::default()
    };
    report.request_rows =
        drain_sql_batches(conn, PURGE_REQUESTS_SQL, cutoffs.request, RETENTION_BATCH).await?;
    let (rollups, facts) = roll_up_attempt_usage(conn, cutoffs.usage).await?;
    report.rollup_rows = rollups;
    report.usage_rows = facts;
    let _ = drain_sql_batches(
        conn,
        PURGE_ANCHORS_SQL,
        cutoffs.anchor_cutoff(),
        RETENTION_BATCH,
    )
    .await?;
    let (gap_rollups, gap_rows) = roll_up_gaps(conn, cutoffs.usage).await?;
    report.gap_rollup_rows = gap_rollups;
    report.gap_rows = gap_rows;
    report.epoch_rows =
        drain_sql_batches(conn, PURGE_EPOCHS_SQL, cutoffs.usage, RETENTION_BATCH).await?;
    report.receipt_rows = drain_receipt_batches(conn).await?;
    for &(purge_fn, before) in extra_purges {
        loop {
            let mut tx = sqlx::Connection::begin(&mut *conn).await?;
            let count = purge_fn(&mut tx, before, RETENTION_BATCH)
                .await
                .map_err(RetentionError::Purge)?;
            tx.commit().await?;
            report.extra_rows += count;
            if count < RETENTION_BATCH {
                break;
            }
        }
    }
    Ok(report)
}

async fn load_cutoffs(
    conn: &mut PgConnection,
    now: DateTime<Utc>,
) -> Result<RetentionCutoffs, RetentionError> {
    let rows = sqlx::query(
        "SELECT key, value FROM olp.settings WHERE key IN \
         ('retention.requests_days', 'retention.usage_days', 'retention.audit_days')",
    )
    .fetch_all(conn)
    .await?;
    let mut req_days = DEFAULT_REQUEST_DAYS;
    let mut usage_days = DEFAULT_USAGE_DAYS;
    let mut audit_days = DEFAULT_AUDIT_DAYS;
    for row in rows {
        let key: String = row.try_get(0)?;
        let value: String = row.try_get(1)?;
        let days = validate_retention_days(&key, &value)?;
        match key.as_str() {
            "retention.requests_days" => req_days = days,
            "retention.usage_days" => usage_days = days,
            "retention.audit_days" => audit_days = days,
            _ => {}
        }
    }
    Ok(compute_cutoffs(now, req_days, usage_days, audit_days))
}

async fn drain_sql_batches(
    conn: &mut PgConnection,
    sql: &'static str,
    cutoff: DateTime<Utc>,
    batch_size: i64,
) -> Result<i64, RetentionError> {
    let mut deleted = 0_i64;
    loop {
        let mut tx = sqlx::Connection::begin(&mut *conn).await?;
        let res = sqlx::query(sql)
            .bind(cutoff)
            .bind(batch_size)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        let count = i64::try_from(res.rows_affected()).unwrap_or(0);
        deleted += count;
        if count < batch_size {
            return Ok(deleted);
        }
    }
}

async fn drain_receipt_batches(conn: &mut PgConnection) -> Result<i64, RetentionError> {
    let mut deleted = 0_i64;
    loop {
        let mut tx = sqlx::Connection::begin(&mut *conn).await?;
        let res = sqlx::query(PURGE_RECEIPTS_SQL)
            .bind(i32::try_from(REPLAY_HORIZON_DAYS).unwrap_or(7))
            .bind(i32::try_from(FUTURE_SKEW_MINUTES).unwrap_or(5))
            .bind(RECEIPT_BATCH)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        let count = i64::try_from(res.rows_affected()).unwrap_or(0);
        deleted += count;
        if count < RECEIPT_BATCH {
            return Ok(deleted);
        }
    }
}

async fn roll_up_attempt_usage(
    conn: &mut PgConnection,
    cutoff: DateTime<Utc>,
) -> Result<(i64, i64), RetentionError> {
    let mut rollups = 0_i64;
    let mut facts = 0_i64;
    loop {
        let mut tx = sqlx::Connection::begin(&mut *conn).await?;
        let row = sqlx::query(ROLLUP_USAGE_SQL)
            .bind(cutoff)
            .bind(RETENTION_BATCH)
            .fetch_one(&mut *tx)
            .await?;
        let batch_rollups: i64 = row.try_get(0)?;
        let batch_facts: i64 = row.try_get(1)?;
        tx.commit().await?;
        rollups += batch_rollups;
        facts += batch_facts;
        if batch_facts < RETENTION_BATCH {
            return Ok((rollups, facts));
        }
    }
}

async fn roll_up_gaps(
    conn: &mut PgConnection,
    cutoff: DateTime<Utc>,
) -> Result<(i64, i64), RetentionError> {
    let mut rollups = 0_i64;
    let mut gaps = 0_i64;
    loop {
        let mut tx = sqlx::Connection::begin(&mut *conn).await?;
        let row = sqlx::query(GAP_ROLLUP_SQL)
            .bind(cutoff)
            .bind(i32::try_from(REPLAY_HORIZON_DAYS).unwrap_or(7))
            .bind(i32::try_from(FUTURE_SKEW_MINUTES).unwrap_or(5))
            .bind(RETENTION_BATCH)
            .fetch_one(&mut *tx)
            .await?;
        let batch_rollups: i64 = row.try_get(0)?;
        let batch_gaps: i64 = row.try_get(1)?;
        tx.commit().await?;
        rollups += batch_rollups;
        gaps += batch_gaps;
        if batch_gaps < RETENTION_BATCH {
            return Ok((rollups, gaps));
        }
    }
}
