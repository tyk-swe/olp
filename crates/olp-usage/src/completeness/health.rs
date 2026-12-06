use chrono::{DateTime, Duration as ChronoDuration, Utc};
use olp_platform::worker::{Outcome, Reporter, Task};
use sqlx::{PgPool, Postgres, Row, Transaction};

use crate::event::lifecycle::{Cursor, encode_cursor};

use super::store::{
    BUDGET_ACCOUNTING_SQL, REPORT_CONSUMER_HEALTH_SQL, UncleanEpoch, checkpoint_epoch,
    record_unclean,
};
use super::{
    Acknowledgement, CONSUMER_STALE_AFTER, CompletenessError, ConsumerState, ConsumerStatus,
    Detection, EPOCH_CONFIRM_AFTER, EPOCH_STALE_AFTER, EpochState, GatewayEpoch, LossCounters,
    SnapshotSource,
};

pub async fn detect_stale_epochs(
    pool: &PgPool,
    now: DateTime<Utc>,
) -> Result<Detection, CompletenessError> {
    let stale_cutoff = now
        - ChronoDuration::from_std(EPOCH_STALE_AFTER)
            .unwrap_or_else(|_| ChronoDuration::seconds(60));
    let confirm_cutoff = now
        - ChronoDuration::from_std(EPOCH_CONFIRM_AFTER)
            .unwrap_or_else(|_| ChronoDuration::seconds(10));
    let mut tx = pool.begin().await?;
    let rows = sqlx::query(
        "SELECT gateway_instance, process_epoch::text, accepted, persisted, abandoned, \
         updated_at, stale_candidate_at \
         FROM olp.request_metadata_gateway_epochs \
         WHERE gracefully_closed_at IS NULL AND stale_detected_at IS NULL AND updated_at < $1 \
         ORDER BY updated_at, gateway_instance, process_epoch \
         LIMIT 100 FOR UPDATE SKIP LOCKED",
    )
    .bind(stale_cutoff)
    .fetch_all(&mut *tx)
    .await?;

    let mut report = Detection::default();
    for row in rows {
        let epoch = UncleanEpoch {
            gateway_instance: row.try_get(0)?,
            process_epoch: row.try_get(1)?,
            accepted: row.try_get(2)?,
            persisted: row.try_get(3)?,
            abandoned: row.try_get(4)?,
            last_checkpoint: row.try_get(5)?,
            detected_at: now,
        };
        let candidate_at: Option<DateTime<Utc>> = row.try_get(6)?;
        match candidate_at {
            None => {
                sqlx::query(
                    "UPDATE olp.request_metadata_gateway_epochs SET stale_candidate_at = $1 \
                     WHERE gateway_instance = $2 AND process_epoch = $3::uuid \
                       AND gracefully_closed_at IS NULL AND stale_detected_at IS NULL",
                )
                .bind(now)
                .bind(&epoch.gateway_instance)
                .bind(&epoch.process_epoch)
                .execute(&mut *tx)
                .await?;
                report.candidate_epochs += 1;
            }
            Some(cand) if cand <= confirm_cutoff => {
                let lower_bound = record_unclean(&mut tx, &epoch).await?;
                report.detected_epochs += 1;
                report.uncertain_event_lower_bound += lower_bound;
            }
            Some(_) => {}
        }
    }
    tx.commit().await?;
    Ok(report)
}

pub const fn classify_epoch_state(
    gracefully_closed_at: Option<DateTime<Utc>>,
    stale_detected_at: Option<DateTime<Utc>>,
    acknowledged_at: Option<DateTime<Utc>>,
) -> EpochState {
    if gracefully_closed_at.is_some() {
        EpochState::GracefullyClosed
    } else if stale_detected_at.is_some() && acknowledged_at.is_some() {
        EpochState::Acknowledged
    } else if stale_detected_at.is_some() {
        EpochState::Unresolved
    } else {
        EpochState::Open
    }
}

pub async fn list_gateway_epochs(
    pool: &PgPool,
    state: Option<EpochState>,
    cursor: Option<&Cursor>,
    limit: usize,
) -> Result<(Vec<GatewayEpoch>, Option<String>), CompletenessError> {
    let fetch_limit = i64::try_from(limit.saturating_add(1)).unwrap_or(201);
    let mut qb: sqlx::QueryBuilder<sqlx::Postgres> = sqlx::QueryBuilder::new(
        "SELECT gateway_instance, process_epoch::text, started_at, updated_at, \
         accepted, persisted, dropped, abandoned, retrying, writer_closed, gracefully_closed_at, \
         stale_detected_at, acknowledged_at, acknowledged_by::text, uncertainty_gap_id::text, \
         CASE WHEN stale_detected_at IS NOT NULL \
              THEN GREATEST(accepted - persisted - abandoned, 0) ELSE 0 END \
         FROM olp.request_metadata_gateway_epochs WHERE true",
    );
    if let Some(st) = state {
        qb.push(st.sql_predicate());
    }
    if let Some(cur) = cursor {
        qb.push(" AND (updated_at, process_epoch) < (");
        qb.push_bind(cur.at);
        qb.push(", ");
        qb.push_bind(&cur.id);
        qb.push("::uuid)");
    }
    qb.push(" ORDER BY updated_at DESC, process_epoch DESC LIMIT ");
    qb.push_bind(fetch_limit);
    let rows = qb.build().fetch_all(pool).await?;

    let mut items = Vec::with_capacity(rows.len());
    for row in rows {
        let accepted: i64 = row.try_get(4)?;
        let persisted: i64 = row.try_get(5)?;
        let dropped: i64 = row.try_get(6)?;
        let abandoned: i64 = row.try_get(7)?;
        let uncertain_lower: i64 = row.try_get(15)?;
        if accepted < 0 || persisted < 0 || dropped < 0 || abandoned < 0 || uncertain_lower < 0 {
            return Err(CompletenessError::InvalidData(
                "stored gateway epoch counters are invalid".to_owned(),
            ));
        }
        let gracefully_closed_at: Option<DateTime<Utc>> = row.try_get(10)?;
        let stale_detected_at: Option<DateTime<Utc>> = row.try_get(11)?;
        let acknowledged_at: Option<DateTime<Utc>> = row.try_get(12)?;
        items.push(GatewayEpoch {
            gateway_instance: row.try_get(0)?,
            process_epoch: row.try_get(1)?,
            state: classify_epoch_state(gracefully_closed_at, stale_detected_at, acknowledged_at),
            started_at: row.try_get(2)?,
            updated_at: row.try_get(3)?,
            accepted,
            persisted,
            dropped,
            abandoned,
            uncertain_event_lower_bound: uncertain_lower,
            retrying: row.try_get(8)?,
            writer_closed: row.try_get(9)?,
            gracefully_closed_at,
            stale_detected_at,
            acknowledged_at,
            acknowledged_by: row.try_get(13)?,
            uncertainty_gap_id: row.try_get(14)?,
        });
    }
    let next = if items.len() > limit {
        items.truncate(limit);
        items
            .last()
            .map(|last| encode_cursor(last.updated_at, &last.process_epoch))
    } else {
        None
    };
    Ok((items, next))
}

pub async fn acknowledge_gateway_epoch(
    tx: &mut Transaction<'_, Postgres>,
    process_epoch: &str,
    actor: &str,
) -> Result<Option<Acknowledgement>, CompletenessError> {
    let existing = sqlx::query(
        "SELECT gateway_instance, acknowledged_at, acknowledged_by::text \
         FROM olp.request_metadata_gateway_epochs \
         WHERE process_epoch = $1::uuid AND stale_detected_at IS NOT NULL FOR UPDATE",
    )
    .bind(process_epoch)
    .fetch_optional(&mut **tx)
    .await?;
    let Some(row) = existing else {
        return Ok(None);
    };
    let instance: String = row.try_get(0)?;
    let ack_at: Option<DateTime<Utc>> = row.try_get(1)?;
    let ack_by: Option<String> = row.try_get(2)?;
    if let Some(at) = ack_at {
        return Ok(Some(Acknowledgement {
            process_epoch: process_epoch.to_owned(),
            gateway_instance: instance,
            acknowledged_at: at,
            acknowledged_by: ack_by,
        }));
    }
    let updated = sqlx::query(
        "UPDATE olp.request_metadata_gateway_epochs \
         SET acknowledged_at = GREATEST($1, stale_detected_at), acknowledged_by = $2::uuid \
         WHERE process_epoch = $3::uuid AND acknowledged_at IS NULL \
         RETURNING acknowledged_at, acknowledged_by::text",
    )
    .bind(Utc::now())
    .bind(actor)
    .bind(process_epoch)
    .fetch_one(&mut **tx)
    .await?;
    Ok(Some(Acknowledgement {
        process_epoch: process_epoch.to_owned(),
        gateway_instance: instance,
        acknowledged_at: updated.try_get(0)?,
        acknowledged_by: updated.try_get(1)?,
    }))
}

pub async fn report_consumer_health(
    pool: &PgPool,
    region: &str,
    pending: i64,
    lag: i64,
    oldest_pending_at: Option<DateTime<Utc>>,
    oldest_lagged_at: Option<DateTime<Utc>>,
    mut checked_at: DateTime<Utc>,
) -> Result<(), CompletenessError> {
    if pending < 0 || lag < 0 {
        return Err(CompletenessError::InvalidCheckpoint(
            "negative consumer backlog".to_owned(),
        ));
    }
    if (pending == 0) != oldest_pending_at.is_none() || (lag == 0) != oldest_lagged_at.is_none() {
        return Err(CompletenessError::InvalidCheckpoint(
            "consumer backlog and oldest delivery disagree".to_owned(),
        ));
    }
    let mut tx = pool.begin().await?;
    let db_now: DateTime<Utc> = sqlx::query_scalar("SELECT clock_timestamp()")
        .fetch_one(&mut *tx)
        .await?;
    if checked_at > db_now {
        checked_at = db_now;
    }
    let limit = checked_at + ChronoDuration::minutes(5);
    for oldest in [oldest_pending_at, oldest_lagged_at].into_iter().flatten() {
        if oldest > limit {
            return Err(CompletenessError::InvalidCheckpoint(
                "oldest delivery is after the sample".to_owned(),
            ));
        }
    }
    sqlx::query(REPORT_CONSUMER_HEALTH_SQL)
        .bind(region)
        .bind(pending)
        .bind(lag)
        .bind(oldest_pending_at)
        .bind(oldest_lagged_at)
        .bind(checked_at)
        .execute(&mut *tx)
        .await?;
    Reporter::new(
        Task::RequestMetadataConsumer,
        (!region.is_empty()).then(|| region.to_owned()),
    )
    .checkpoint_tx(&mut tx, Outcome::Success, false)
    .await?;
    tx.commit().await?;
    Ok(())
}

pub fn classify_consumer_status(
    pending: i64,
    lag: i64,
    oldest_pending_at: Option<DateTime<Utc>>,
    checked_at: Option<DateTime<Utc>>,
    now: DateTime<Utc>,
) -> Result<ConsumerStatus, CompletenessError> {
    if pending < 0 || lag < 0 {
        return Err(CompletenessError::InvalidData(
            "stored request metadata consumer health is invalid".to_owned(),
        ));
    }
    let Some(checked) = checked_at else {
        return Ok(ConsumerStatus {
            state: ConsumerState::Unknown,
            pending_events: pending,
            lag_events: lag,
            oldest_pending_at,
            checked_at: None,
            heartbeat_age_seconds: None,
        });
    };
    let age = (now - checked).num_seconds().max(0);
    let stale_cutoff = now
        - ChronoDuration::from_std(CONSUMER_STALE_AFTER)
            .unwrap_or_else(|_| ChronoDuration::seconds(20));
    let state = if checked < stale_cutoff {
        ConsumerState::Stale
    } else if pending > 0 || lag > 0 {
        ConsumerState::Backlogged
    } else {
        ConsumerState::Healthy
    };
    Ok(ConsumerStatus {
        state,
        pending_events: pending,
        lag_events: lag,
        oldest_pending_at,
        checked_at: Some(checked),
        heartbeat_age_seconds: Some(age),
    })
}

pub async fn read_consumer_status(
    pool: &PgPool,
    now: DateTime<Utc>,
) -> Result<ConsumerStatus, CompletenessError> {
    let cutoff = now
        - ChronoDuration::from_std(CONSUMER_STALE_AFTER)
            .unwrap_or_else(|_| ChronoDuration::seconds(20));
    let row = sqlx::query(
        "SELECT COALESCE(sum(pending_events), 0)::bigint, COALESCE(sum(lag_events), 0)::bigint, \
         min(oldest_pending_at), \
         CASE WHEN bool_or(needs_checkpoint AND (checked_at IS NULL OR checked_at < last_stop)) THEN NULL \
              ELSE COALESCE(min(checked_at) FILTER (WHERE needs_checkpoint OR pending_events > 0 OR lag_events > 0 OR checked_at >= $1), max(checked_at)) END \
         FROM olp.request_metadata_consumer_coverage",
    )
    .bind(cutoff)
    .fetch_one(pool)
    .await?;
    classify_consumer_status(
        row.try_get(0)?,
        row.try_get(1)?,
        row.try_get(2)?,
        row.try_get(3)?,
        now,
    )
}

pub async fn check_budget_accounting(
    pool: Option<&PgPool>,
    snapshots: Option<&dyn SnapshotSource>,
) -> Result<(), CompletenessError> {
    let mut last_loss: Option<DateTime<Utc>> = None;
    if let Some(src) = snapshots {
        let snap = src.snapshot();
        if snap.lost() > 0 {
            last_loss = snap.last_loss_at;
            if last_loss.is_none() {
                return Err(CompletenessError::IncompleteBudgetAccounting);
            }
        }
    }
    let Some(pool) = pool else {
        return Err(CompletenessError::IncompleteBudgetAccounting);
    };
    let incomplete: bool = sqlx::query_scalar(BUDGET_ACCOUNTING_SQL)
        .bind(EPOCH_STALE_AFTER.as_secs_f64())
        .bind(last_loss)
        .fetch_one(pool)
        .await?;
    if incomplete {
        return Err(CompletenessError::IncompleteBudgetAccounting);
    }
    Ok(())
}

pub async fn record_budget_loss(
    pool: &PgPool,
    snapshots: &dyn SnapshotSource,
    instance: &str,
    counters: Option<&LossCounters>,
) -> Result<(), CompletenessError> {
    let report = checkpoint_epoch(pool, instance, &snapshots.snapshot(), false).await?;
    if let Some(c) = counters {
        c.record(report);
    }
    Ok(())
}
