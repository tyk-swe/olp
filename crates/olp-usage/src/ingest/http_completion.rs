use olp_platform::worker::{Outcome, Reporter, Task};
use sqlx::{PgPool, Postgres, Row, Transaction};

use crate::event::EventError;
use crate::event::lifecycle::HttpCompletion;

use super::Activity;
use super::persist::PersistError;

const CONSUMER_COUNTERS_SQL: &str = "UPDATE olp.async_worker_counters SET \
    request_metadata_reclaimed_total = request_metadata_reclaimed_total + $1, \
    request_metadata_recovered_total = request_metadata_recovered_total + $2, \
    request_metadata_duplicates_total = request_metadata_duplicates_total + $3, \
    request_metadata_processed_total = request_metadata_processed_total + $4 \
    WHERE singleton";

pub async fn complete_request_http_tx(
    tx: &mut Transaction<'_, Postgres>,
    c: &HttpCompletion,
) -> Result<(), PersistError> {
    c.validate()?;
    let Some((completed, matches)) = lock_http_request(tx, c).await? else {
        return Ok(());
    };
    if completed && !matches {
        return Err(EventError::Invalid(
            "HTTP history conflicts with its first final outcome".to_owned(),
        )
        .into());
    }
    let client_state = c
        .attempt
        .client_state
        .map_or("", crate::event::ClientState::as_str);
    let att_matches = lock_http_attempt(tx, c, client_state).await?;
    if completed {
        if !att_matches {
            return Err(EventError::Invalid(
                "HTTP attempt conflicts with its first final outcome".to_owned(),
            )
            .into());
        }
        return Ok(());
    }
    apply_http_completion(tx, c, client_state).await
}

async fn lock_http_request(
    tx: &mut Transaction<'_, Postgres>,
    c: &HttpCompletion,
) -> Result<Option<(bool, bool)>, PersistError> {
    let row = sqlx::query(
        "SELECT completed_at IS NOT NULL, \
         completed_at IS NOT DISTINCT FROM $5::timestamptz AND status_code IS NOT DISTINCT FROM $6::integer \
         AND error_class IS NOT DISTINCT FROM $7::text AND total_latency_ms IS NOT DISTINCT FROM $8::integer \
         AND first_byte_ms IS NOT DISTINCT FROM $9::integer AND budget_boundary = $10 AND payload_captured = $11 \
         FROM olp.requests WHERE id = $1::uuid AND started_at = $2 AND api_key_id = $3::uuid \
         AND EXISTS (SELECT 1 FROM olp.request_metadata_event_receipts WHERE event_id = $4::uuid AND request_id = $1::uuid AND status = 'fact_persisted') FOR UPDATE",
    )
    .bind(&c.request_id)
    .bind(c.request_started_at)
    .bind(&c.api_key_id)
    .bind(&c.event_id)
    .bind(c.completed_at)
    .bind(c.status_code)
    .bind(&c.error_class)
    .bind(i32::try_from(c.latency_ms).unwrap_or(i32::MAX))
    .bind(c.first_byte_ms.and_then(|v| i32::try_from(v).ok()))
    .bind(&c.budget_boundary)
    .bind(c.payload_captured)
    .fetch_optional(&mut **tx)
    .await?;
    let Some(req_row) = row else {
        return Ok(None);
    };
    Ok(Some((req_row.try_get(0)?, req_row.try_get(1)?)))
}

async fn lock_http_attempt(
    tx: &mut Transaction<'_, Postgres>,
    c: &HttpCompletion,
    client_state: &str,
) -> Result<bool, PersistError> {
    let a = &c.attempt;
    let matches: bool = sqlx::query_scalar(
        "SELECT completed_at IS NOT DISTINCT FROM $8::timestamptz \
         AND status_code IS NOT DISTINCT FROM $9::integer AND error_class IS NOT DISTINCT FROM $10::text \
         AND committed = $11 AND latency_ms IS NOT DISTINCT FROM $12::integer AND first_byte_ms IS NOT DISTINCT FROM $13::integer \
         AND ($14 = '' OR routing->'interaction' IS NULL OR routing->'interaction'->>'client_state' = $14) \
         FROM olp.attempts WHERE id = $1::uuid AND request_id = $2::uuid AND request_started_at = $3 \
         AND ordinal = $4 AND provider_id = $5::uuid AND upstream_model = $6 AND started_at = $7 FOR UPDATE",
    )
    .bind(&a.id)
    .bind(&c.request_id)
    .bind(c.request_started_at)
    .bind(i16::try_from(a.ordinal).unwrap_or(1))
    .bind(&a.provider_id)
    .bind(&a.upstream_model)
    .bind(a.started_at)
    .bind(a.completed_at)
    .bind(a.status_code)
    .bind(&a.error_class)
    .bind(a.committed)
    .bind(i32::try_from(a.latency_ms).unwrap_or(i32::MAX))
    .bind(a.first_byte_ms.and_then(|v| i32::try_from(v).ok()))
    .bind(client_state)
    .fetch_one(&mut **tx)
    .await?;
    Ok(matches)
}

async fn apply_http_completion(
    tx: &mut Transaction<'_, Postgres>,
    c: &HttpCompletion,
    client_state: &str,
) -> Result<(), PersistError> {
    let a = &c.attempt;
    sqlx::query(
        "UPDATE olp.requests SET completed_at = $3, status_code = $4, error_class = $5, \
         total_latency_ms = $6, first_byte_ms = $7, budget_boundary = $8, payload_captured = $9 \
         WHERE id = $1::uuid AND started_at = $2",
    )
    .bind(&c.request_id)
    .bind(c.request_started_at)
    .bind(c.completed_at)
    .bind(c.status_code)
    .bind(&c.error_class)
    .bind(i32::try_from(c.latency_ms).unwrap_or(i32::MAX))
    .bind(c.first_byte_ms.and_then(|v| i32::try_from(v).ok()))
    .bind(&c.budget_boundary)
    .bind(c.payload_captured)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "UPDATE olp.attempts SET completed_at = $2, status_code = $3, error_class = $4, \
         committed = $5, latency_ms = $6, first_byte_ms = $7, \
         routing = CASE WHEN $8 <> '' AND routing->'interaction' IS NOT NULL \
                        THEN jsonb_set(routing, '{interaction,client_state}', to_jsonb($8::text)) \
                        ELSE routing END WHERE id = $1::uuid",
    )
    .bind(&a.id)
    .bind(a.completed_at)
    .bind(a.status_code)
    .bind(&a.error_class)
    .bind(a.committed)
    .bind(i32::try_from(a.latency_ms).unwrap_or(i32::MAX))
    .bind(a.first_byte_ms.and_then(|v| i32::try_from(v).ok()))
    .bind(client_state)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "SELECT olp.export_request_streams(r, $3::uuid, true) FROM olp.requests r WHERE id = $1::uuid AND started_at = $2",
    )
    .bind(&c.request_id)
    .bind(c.request_started_at)
    .bind(&c.event_id)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn report_consumer_activity(
    pool: &PgPool,
    region: &str,
    activity: Activity,
) -> Result<(), PersistError> {
    if activity.is_empty() {
        return Ok(());
    }
    let mut tx = pool.begin().await?;
    sqlx::query(CONSUMER_COUNTERS_SQL)
        .bind(activity.reclaimed)
        .bind(activity.recovered)
        .bind(activity.duplicates)
        .bind(activity.processed)
        .execute(&mut *tx)
        .await?;
    let progress = activity.reclaimed > 0 || activity.processed > 0;
    Reporter::new(
        Task::RequestMetadataConsumer,
        (!region.is_empty()).then(|| region.to_owned()),
    )
    .checkpoint_tx(&mut tx, Outcome::Success, progress)
    .await?;
    tx.commit().await?;
    Ok(())
}
