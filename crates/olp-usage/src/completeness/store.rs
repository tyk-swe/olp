use chrono::{DateTime, Utc};
use olp_domain::ids;
use sqlx::{PgPool, Postgres, Row, Transaction};
use uuid::Uuid;

pub use super::health::{
    acknowledge_gateway_epoch, check_budget_accounting, classify_consumer_status,
    classify_epoch_state, detect_stale_epochs, list_gateway_epochs, read_consumer_status,
    record_budget_loss, report_consumer_health,
};
use super::{CompletenessError, EPOCH_LOCK_SEED, Gap, LossReport, Snapshot};

const INSERT_GAP_SQL: &str = "INSERT INTO olp.request_metadata_ingestion_gaps \
    (id, gateway_instance, event_count, reason, first_observed_at, last_observed_at, deduplication_key) \
    VALUES ($1::uuid, $2, $3, $4, $5, $6, $7) \
    ON CONFLICT (deduplication_key) WHERE deduplication_key IS NOT NULL DO NOTHING";

const UNCLEAN_GAP_SQL: &str = "INSERT INTO olp.request_metadata_ingestion_gaps \
    (id, gateway_instance, event_count, reason, certainty, first_observed_at, last_observed_at, reported_at) \
    VALUES ($1::uuid, $2, $3, 'gateway_epoch_unclean_shutdown', 'lower_bound', $4, $5, $5)";

const MARK_UNCLEAN_SQL: &str = "UPDATE olp.request_metadata_gateway_epochs \
    SET stale_detected_at = $1, uncertainty_gap_id = $2::uuid \
    WHERE gateway_instance = $3 AND process_epoch = $4::uuid \
      AND gracefully_closed_at IS NULL AND stale_detected_at IS NULL";

const BASELINE_SQL: &str = "SELECT accepted, persisted, dropped, abandoned, writer_closed, \
    updated_at, gracefully_closed_at, stale_detected_at \
    FROM olp.request_metadata_gateway_epochs \
    WHERE gateway_instance = $1 AND process_epoch = $2::uuid FOR UPDATE";

const SUPERSEDED_SQL: &str = "SELECT process_epoch::text, accepted, persisted, abandoned, updated_at \
    FROM olp.request_metadata_gateway_epochs \
    WHERE gateway_instance = $1 AND process_epoch <> $2::uuid \
      AND gracefully_closed_at IS NULL AND stale_detected_at IS NULL FOR UPDATE";

const BUFFER_LOSS_GAP_SQL: &str = "INSERT INTO olp.request_metadata_ingestion_gaps \
    (id, gateway_instance, event_count, reason, first_observed_at, last_observed_at, reported_at) \
    VALUES ($1::uuid, $2, $3, 'gateway_local_buffer_loss', $4, $5, $6)";

const UPSERT_EPOCH_SQL: &str = "INSERT INTO olp.request_metadata_gateway_epochs \
    (gateway_instance, process_epoch, started_at, accepted, persisted, dropped, abandoned, \
     retrying, writer_closed, updated_at, gracefully_closed_at, region) \
    VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, \
            CASE WHEN $11 THEN $10::timestamptz ELSE NULL END, $12) \
    ON CONFLICT (gateway_instance, process_epoch) DO UPDATE SET \
        accepted = EXCLUDED.accepted, persisted = EXCLUDED.persisted, \
        dropped = EXCLUDED.dropped, abandoned = EXCLUDED.abandoned, \
        retrying = EXCLUDED.retrying, writer_closed = EXCLUDED.writer_closed, \
        updated_at = EXCLUDED.updated_at, stale_candidate_at = NULL, \
        gracefully_closed_at = CASE WHEN $11 \
            THEN COALESCE(request_metadata_gateway_epochs.gracefully_closed_at, $10::timestamptz) \
            ELSE request_metadata_gateway_epochs.gracefully_closed_at END";

pub(crate) const REPORT_CONSUMER_HEALTH_SQL: &str = "INSERT INTO olp.request_metadata_consumer_health \
    (region, pending_events, lag_events, oldest_pending_at, oldest_lagged_at, checked_at) \
    VALUES ($1, $2, $3, $4, $5, $6) \
    ON CONFLICT (region) DO UPDATE SET \
        pending_events = EXCLUDED.pending_events, \
        lag_events = EXCLUDED.lag_events, \
        oldest_pending_at = EXCLUDED.oldest_pending_at, \
        oldest_lagged_at = EXCLUDED.oldest_lagged_at, \
        checked_at = EXCLUDED.checked_at \
    WHERE request_metadata_consumer_health.checked_at <= EXCLUDED.checked_at";

pub(crate) const BUDGET_ACCOUNTING_SQL: &str = "WITH boundary AS MATERIALIZED ( \
        SELECT LEAST(daily_start, weekly_start, monthly_start) AS start_at FROM olp.budget_windows(now()) \
    ), coverage AS MATERIALIZED ( \
        SELECT * FROM olp.request_metadata_consumer_coverage \
    ) \
    SELECT EXISTS ( \
        SELECT 1 FROM olp.request_metadata_ingestion_gaps, boundary WHERE last_observed_at >= start_at \
    ) OR EXISTS ( \
        SELECT 1 FROM olp.request_metadata_gap_hourly, boundary WHERE last_observed_at >= start_at \
    ) OR EXISTS ( \
        SELECT 1 FROM olp.request_metadata_gateway_epochs \
        WHERE gracefully_closed_at IS NULL AND stale_detected_at IS NULL \
          AND (updated_at < now() - make_interval(secs => $1) OR retrying) \
    ) OR NOT EXISTS ( \
        SELECT 1 FROM coverage WHERE checked_at >= now() - make_interval(secs => $1) \
    ) OR EXISTS ( \
        SELECT 1 FROM coverage \
        WHERE ((checked_at IS NULL OR checked_at < now() - make_interval(secs => $1)) \
              AND (needs_checkpoint OR pending_events > 0 OR lag_events > 0)) \
           OR checked_at < last_stop \
           OR oldest_pending_at < now() - make_interval(secs => $1) \
           OR oldest_lagged_at < now() - make_interval(secs => $1) \
    ) OR ($2::timestamptz IS NOT NULL AND $2 >= start_at) FROM boundary";

pub async fn report_gap_once(
    pool: &PgPool,
    gap: &Gap,
    dedupe_key: &str,
) -> Result<bool, CompletenessError> {
    if dedupe_key.trim().is_empty() || dedupe_key.len() > 256 {
        return Err(CompletenessError::InvalidGap(
            "deduplication key".to_owned(),
        ));
    }
    if gap.event_count <= 0
        || gap.gateway_instance.trim().is_empty()
        || gap.reason.trim().is_empty()
        || gap.last_observed_at < gap.first_observed_at
    {
        return Err(CompletenessError::InvalidGap(gap.reason.clone()));
    }
    let result = sqlx::query(INSERT_GAP_SQL)
        .bind(ids::new_uuid_v7())
        .bind(&gap.gateway_instance)
        .bind(gap.event_count)
        .bind(&gap.reason)
        .bind(gap.first_observed_at)
        .bind(gap.last_observed_at)
        .bind(dedupe_key)
        .execute(pool)
        .await?;
    Ok(result.rows_affected() == 1)
}

pub fn validate_checkpoint(
    gateway_instance: &str,
    snapshot: &Snapshot,
    graceful: bool,
) -> Result<(String, String), CompletenessError> {
    let label = gateway_instance.trim();
    if label.is_empty() || label.len() > 200 || label.chars().any(char::is_control) {
        return Err(CompletenessError::InvalidCheckpoint(
            "gateway instance label".to_owned(),
        ));
    }
    if snapshot.accepted < 0
        || snapshot.persisted < 0
        || snapshot.dropped < 0
        || snapshot.abandoned < 0
    {
        return Err(CompletenessError::InvalidCheckpoint(
            "negative counters".to_owned(),
        ));
    }
    if snapshot.persisted > snapshot.accepted
        || snapshot.abandoned > snapshot.accepted - snapshot.persisted
    {
        return Err(CompletenessError::InvalidCheckpoint(
            "counters exceed accepted events".to_owned(),
        ));
    }
    if graceful && !snapshot.gracefully_drained() {
        return Err(CompletenessError::InvalidCheckpoint(
            "writer has not drained".to_owned(),
        ));
    }
    let epoch = Uuid::parse_str(&snapshot.process_epoch)
        .map_err(|_| CompletenessError::InvalidCheckpoint("process epoch".to_owned()))?;
    Ok((label.to_owned(), epoch.to_string()))
}

pub fn loss_window_start(
    snapshot: &Snapshot,
    process_epoch_changed: bool,
    previous_checkpoint: DateTime<Utc>,
) -> DateTime<Utc> {
    if process_epoch_changed {
        return snapshot.first_loss_at.unwrap_or(snapshot.started_at);
    }
    match snapshot.first_loss_at {
        Some(first) if first > previous_checkpoint => first,
        _ => previous_checkpoint,
    }
}

pub(crate) struct UncleanEpoch {
    pub gateway_instance: String,
    pub process_epoch: String,
    pub accepted: i64,
    pub persisted: i64,
    pub abandoned: i64,
    pub last_checkpoint: DateTime<Utc>,
    pub detected_at: DateTime<Utc>,
}

pub(crate) async fn record_unclean(
    tx: &mut Transaction<'_, Postgres>,
    epoch: &UncleanEpoch,
) -> Result<i64, CompletenessError> {
    let lower_bound = (epoch.accepted - epoch.persisted - epoch.abandoned).max(0);
    let gap_id = ids::new_uuid_v7();
    let last_observed = epoch.detected_at.max(epoch.last_checkpoint);
    sqlx::query(UNCLEAN_GAP_SQL)
        .bind(&gap_id)
        .bind(&epoch.gateway_instance)
        .bind(lower_bound)
        .bind(epoch.last_checkpoint)
        .bind(last_observed)
        .execute(&mut **tx)
        .await?;
    sqlx::query(MARK_UNCLEAN_SQL)
        .bind(epoch.detected_at)
        .bind(&gap_id)
        .bind(&epoch.gateway_instance)
        .bind(&epoch.process_epoch)
        .execute(&mut **tx)
        .await?;
    Ok(lower_bound)
}

struct Baseline {
    dropped: i64,
    abandoned: i64,
    checkpoint: DateTime<Utc>,
}

async fn load_baseline(
    tx: &mut Transaction<'_, Postgres>,
    instance: &str,
    process_epoch: &str,
    snapshot: &Snapshot,
    graceful: bool,
    now: DateTime<Utc>,
) -> Result<(bool, Option<Baseline>), CompletenessError> {
    let existing = sqlx::query(BASELINE_SQL)
        .bind(instance)
        .bind(process_epoch)
        .fetch_optional(&mut **tx)
        .await?;
    let Some(row) = existing else {
        let rows = sqlx::query(SUPERSEDED_SQL)
            .bind(instance)
            .bind(process_epoch)
            .fetch_all(&mut **tx)
            .await?;
        for sup in rows {
            let epoch = UncleanEpoch {
                gateway_instance: instance.to_owned(),
                process_epoch: sup.try_get(0)?,
                accepted: sup.try_get(1)?,
                persisted: sup.try_get(2)?,
                abandoned: sup.try_get(3)?,
                last_checkpoint: sup.try_get(4)?,
                detected_at: now,
            };
            let _ = record_unclean(tx, &epoch).await?;
        }
        return Ok((
            true,
            Some(Baseline {
                dropped: 0,
                abandoned: 0,
                checkpoint: snapshot.started_at,
            }),
        ));
    };
    let prev_accepted: i64 = row.try_get(0)?;
    let prev_persisted: i64 = row.try_get(1)?;
    let prev_dropped: i64 = row.try_get(2)?;
    let prev_abandoned: i64 = row.try_get(3)?;
    let prev_closed: bool = row.try_get(4)?;
    let prev_updated: DateTime<Utc> = row.try_get(5)?;
    let prev_graceful: Option<DateTime<Utc>> = row.try_get(6)?;
    let prev_stale: Option<DateTime<Utc>> = row.try_get(7)?;
    if prev_stale.is_some() {
        return Err(CompletenessError::InvalidCheckpoint(
            "epoch was detected as stale".to_owned(),
        ));
    }
    if snapshot.accepted < prev_accepted
        || snapshot.persisted < prev_persisted
        || snapshot.dropped < prev_dropped
        || snapshot.abandoned < prev_abandoned
        || (prev_closed && !snapshot.closed)
    {
        return Err(CompletenessError::InvalidCheckpoint(
            "counters regressed".to_owned(),
        ));
    }
    if prev_graceful.is_some() {
        let identical = graceful
            && snapshot.closed
            && snapshot.accepted == prev_accepted
            && snapshot.persisted == prev_persisted
            && snapshot.dropped == prev_dropped
            && snapshot.abandoned == prev_abandoned;
        if identical {
            return Ok((false, None));
        }
        return Err(CompletenessError::InvalidCheckpoint(
            "epoch was already closed".to_owned(),
        ));
    }
    Ok((
        false,
        Some(Baseline {
            dropped: prev_dropped,
            abandoned: prev_abandoned,
            checkpoint: prev_updated,
        }),
    ))
}

pub async fn checkpoint_epoch(
    pool: &PgPool,
    gateway_instance: &str,
    snapshot: &Snapshot,
    graceful: bool,
) -> Result<LossReport, CompletenessError> {
    let (instance, process_epoch) = validate_checkpoint(gateway_instance, snapshot, graceful)?;
    let now = Utc::now();
    let mut tx = pool.begin().await?;
    sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1, $2))")
        .bind(&instance)
        .bind(EPOCH_LOCK_SEED)
        .execute(&mut *tx)
        .await?;
    let (changed, baseline) =
        load_baseline(&mut tx, &instance, &process_epoch, snapshot, graceful, now).await?;
    let Some(previous) = baseline else {
        tx.commit().await?;
        return Ok(LossReport::default());
    };
    let dropped_delta = snapshot.dropped - previous.dropped;
    let abandoned_delta = snapshot.abandoned - previous.abandoned;
    let events = dropped_delta + abandoned_delta;
    if events > 0 {
        let last = snapshot.last_loss_at.unwrap_or(now);
        let first = loss_window_start(snapshot, changed, previous.checkpoint).min(last);
        sqlx::query(BUFFER_LOSS_GAP_SQL)
            .bind(ids::new_uuid_v7())
            .bind(&instance)
            .bind(events)
            .bind(first)
            .bind(last)
            .bind(now)
            .execute(&mut *tx)
            .await?;
    }
    sqlx::query(UPSERT_EPOCH_SQL)
        .bind(&instance)
        .bind(&process_epoch)
        .bind(snapshot.started_at)
        .bind(snapshot.accepted)
        .bind(snapshot.persisted)
        .bind(snapshot.dropped)
        .bind(snapshot.abandoned)
        .bind(snapshot.retrying)
        .bind(snapshot.closed)
        .bind(now)
        .bind(graceful)
        .bind(&snapshot.region)
        .execute(&mut *tx)
        .await?;
    tx.commit().await?;
    Ok(LossReport {
        reported_events: events.max(0),
        reported_dropped: dropped_delta.max(0),
        reported_abandoned: abandoned_delta.max(0),
        process_epoch_changed: changed,
    })
}
