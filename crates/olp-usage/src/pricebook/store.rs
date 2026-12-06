use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_platform::database::is_unique_violation;
use sqlx::{PgPool, Postgres, Row, Transaction};

use crate::rates::Price;

use super::normalize::{Normalizer, normalize_price_amount, validate_prices};
pub use super::store_discounts::{
    create_discount, load_card_prices_by_revisions, normalize_discount, read_cards_in_force,
    read_discounts_in_force,
};
use super::{CardRevision, PRICING_LOCK_ID, Revision};

#[derive(Debug, thiserror::Error)]
pub enum PricebookError {
    #[error("{0}")]
    Problem(#[from] Problem),
    #[error("pricebook database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("pricebook data error: {0}")]
    InvalidData(String),
}

pub async fn create_revision(
    tx: &mut Transaction<'_, Postgres>,
    actor: &str,
    effective_at: DateTime<Utc>,
    prices: &[Price],
    normalizer: Normalizer,
) -> Result<Revision, PricebookError> {
    let (cleaned, currency) = validate_prices(prices, normalizer)?;
    sqlx::query("SELECT pg_advisory_xact_lock($1)")
        .bind(PRICING_LOCK_ID)
        .execute(&mut **tx)
        .await?;
    reserve_currency(tx, &currency).await?;
    let number: i32 =
        sqlx::query_scalar("SELECT COALESCE(MAX(revision), 0) + 1 FROM olp.pricing_revisions")
            .fetch_one(&mut **tx)
            .await?;
    let revision = Revision {
        id: ids::new_uuid_v7(),
        revision: number,
        effective_at,
        created_by: actor.to_owned(),
        created_at: Utc::now(),
        source_snapshot_id: None,
        source_name: None,
        prices: cleaned,
    };
    sqlx::query(
        "INSERT INTO olp.pricing_revisions (id, revision, effective_at, created_by, created_at) \
         VALUES ($1::uuid, $2, $3, $4::uuid, $5)",
    )
    .bind(&revision.id)
    .bind(revision.revision)
    .bind(revision.effective_at)
    .bind(&revision.created_by)
    .bind(revision.created_at)
    .execute(&mut **tx)
    .await?;
    for price in &revision.prices {
        insert_price(tx, &revision.id, price).await?;
    }
    Ok(revision)
}

async fn reserve_currency(
    tx: &mut Transaction<'_, Postgres>,
    currency: &str,
) -> Result<(), PricebookError> {
    let existing: Option<String> =
        sqlx::query_scalar("SELECT btrim(currency) FROM olp.pricing_currency WHERE singleton")
            .fetch_optional(&mut **tx)
            .await?;
    match existing {
        None => {
            sqlx::query("INSERT INTO olp.pricing_currency (singleton, currency) VALUES (true, $1)")
                .bind(currency)
                .execute(&mut **tx)
                .await?;
            Ok(())
        }
        Some(configured) if configured == currency => Ok(()),
        Some(configured) => Err(Problem::invalid(
            "prices",
            format!("Pricing must use the installation currency {configured}."),
        )
        .into()),
    }
}

async fn insert_price(
    tx: &mut Transaction<'_, Postgres>,
    revision_id: &str,
    price: &Price,
) -> Result<(), PricebookError> {
    if let Some(ref pid) = price.provider_id {
        let kind: Option<String> =
            sqlx::query_scalar("SELECT kind FROM olp.providers WHERE id = $1::uuid")
                .bind(pid)
                .fetch_optional(&mut **tx)
                .await?;
        if kind.as_deref() != Some(price.provider_kind.as_str()) {
            return Err(Problem::invalid(
                "prices",
                "A pricing override must reference a provider of the declared kind.",
            )
            .into());
        }
    }
    if let Some(ref windows) = price.windows {
        let ok = sqlx::query("SELECT now() AT TIME ZONE $1")
            .bind(&windows.time_zone)
            .fetch_optional(&mut **tx)
            .await;
        if ok.is_err() {
            return Err(
                Problem::invalid("prices", "The pricing window time zone is unknown.").into(),
            );
        }
    }
    let tool_calls = opt_json_map(&price.tool_calls)?;
    let tiers = opt_json_slice(&price.tiers)?;
    let windows = price
        .windows
        .as_ref()
        .map(serde_json::to_string)
        .transpose()
        .map_err(|err| PricebookError::InvalidData(err.to_string()))?;
    let containers = opt_json_map(&price.container_per_session)?;
    sqlx::query(
        "INSERT INTO olp.prices \
         (pricing_revision_id, provider_kind, provider_id, model, operation, \
          input_per_million, cached_input_per_million, output_per_million, \
          cache_write_input_per_million, cache_write_5m_input_per_million, \
          cache_write_1h_input_per_million, audio_input_per_million, \
          cached_audio_input_per_million, audio_output_per_million, \
          image_input_per_million, cached_image_input_per_million, image_output_per_million, \
          per_request, batch_multiplier, tool_calls, tiers, windows, unit_price, currency, \
          vendor_id, training_per_million, storage_per_gib_day, \
          cache_storage_per_million_token_hour, container_per_session) \
         VALUES ($1::uuid, $2, $3::uuid, $4, $5, $6::text::numeric, $7::text::numeric, \
                 $8::text::numeric, $9::text::numeric, $10::text::numeric, $11::text::numeric, \
                 $12::text::numeric, $13::text::numeric, $14::text::numeric, $15::text::numeric, \
                 $16::text::numeric, $17::text::numeric, $18::text::numeric, $19::text::numeric, \
                 $20::jsonb, $21::jsonb, $22::jsonb, $23::text::numeric, $24, $25, \
                 $26::text::numeric, $27::text::numeric, $28::text::numeric, $29::jsonb)",
    )
    .bind(revision_id)
    .bind(&price.provider_kind)
    .bind(&price.provider_id)
    .bind(&price.model)
    .bind(&price.operation)
    .bind(&price.input_per_million)
    .bind(&price.cached_input_per_million)
    .bind(&price.output_per_million)
    .bind(&price.cache_write_input_per_million)
    .bind(&price.cache_write_5m_input_per_million)
    .bind(&price.cache_write_1h_input_per_million)
    .bind(&price.audio_input_per_million)
    .bind(&price.cached_audio_input_per_million)
    .bind(&price.audio_output_per_million)
    .bind(&price.image_input_per_million)
    .bind(&price.cached_image_input_per_million)
    .bind(&price.image_output_per_million)
    .bind(&price.per_request)
    .bind(&price.batch_multiplier)
    .bind(tool_calls)
    .bind(tiers)
    .bind(windows)
    .bind(&price.unit_price)
    .bind(&price.currency)
    .bind(&price.vendor_id)
    .bind(&price.training_per_million)
    .bind(&price.storage_per_gib_day)
    .bind(&price.cache_storage_per_million_token_hour)
    .bind(containers)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn installation_currency(pool: &PgPool) -> Result<String, sqlx::Error> {
    sqlx::query_scalar(
        "SELECT COALESCE((SELECT btrim(currency) FROM olp.pricing_currency WHERE singleton), 'USD')",
    )
    .fetch_one(pool)
    .await
}

pub async fn create_rate_card(
    tx: &mut Transaction<'_, Postgres>,
    actor: &str,
    organization_id: Option<&str>,
    project_id: Option<&str>,
) -> Result<String, PricebookError> {
    let id = ids::new_uuid_v7();
    let res = sqlx::query(
        "INSERT INTO olp.rate_cards (id, organization_id, project_id, created_by) \
         VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid)",
    )
    .bind(&id)
    .bind(organization_id)
    .bind(project_id)
    .bind(actor)
    .execute(&mut **tx)
    .await;
    match res {
        Ok(_) => Ok(id),
        Err(err) if is_unique_violation(&err, &[]) => Err(Problem::fail(
            409,
            "rate_card_exists",
            "The owner already has a rate card.",
        )
        .into()),
        Err(err) => Err(err.into()),
    }
}

#[allow(
    clippy::too_many_arguments,
    reason = "Rate card revision creation accepts transaction, actor, card id, markup, effective time, explicit prices, currency, and normalizer"
)]
pub async fn create_card_revision(
    tx: &mut Transaction<'_, Postgres>,
    actor: &str,
    card_id: &str,
    markup: &str,
    effective_at: DateTime<Utc>,
    prices: &[Price],
    currency: &str,
    normalizer: Normalizer,
) -> Result<CardRevision, PricebookError> {
    let normalized_markup = normalize_price_amount(markup)
        .map_err(|_| Problem::invalid("markup", "Use a non-negative decimal."))?;
    let mut prepared_prices = prices.to_vec();
    for p in &mut prepared_prices {
        if p.provider_id.is_some() {
            return Err(
                Problem::invalid("prices", "Rate card prices cannot scope a provider.").into(),
            );
        }
        let declared = p.currency.trim();
        if !declared.is_empty() && !declared.eq_ignore_ascii_case(currency) {
            return Err(Problem::invalid(
                "prices",
                "Rate card prices keep the installation currency.",
            )
            .into());
        }
        currency.clone_into(&mut p.currency);
    }
    let cleaned = if prepared_prices.is_empty() {
        Vec::new()
    } else {
        let (norm, _) = validate_prices(&prepared_prices, normalizer)?;
        sqlx::query("SELECT pg_advisory_xact_lock($1)")
            .bind(PRICING_LOCK_ID)
            .execute(&mut **tx)
            .await?;
        reserve_currency(tx, currency).await?;
        norm
    };
    let _: String =
        sqlx::query_scalar("SELECT id::text FROM olp.rate_cards WHERE id = $1::uuid FOR UPDATE")
            .bind(card_id)
            .fetch_one(&mut **tx)
            .await?;
    let rev_id = ids::new_uuid_v7();
    let row = sqlx::query(
        "INSERT INTO olp.rate_card_revisions \
         (id, rate_card_id, revision, markup, effective_at, created_by) \
         VALUES ($1::uuid, $2::uuid, \
                 (SELECT COALESCE(MAX(revision), 0) + 1 FROM olp.rate_card_revisions WHERE rate_card_id = $2::uuid), \
                 $3::text::numeric, $4, $5::uuid) \
         RETURNING id::text, rate_card_id::text, revision, markup::text, effective_at, created_at, created_by::text",
    )
    .bind(&rev_id)
    .bind(card_id)
    .bind(&normalized_markup)
    .bind(effective_at)
    .bind(actor)
    .fetch_one(&mut **tx)
    .await?;
    for price in &cleaned {
        insert_card_price(tx, &rev_id, price).await?;
    }
    Ok(CardRevision {
        id: row.try_get(0)?,
        rate_card_id: row.try_get(1)?,
        revision: row.try_get(2)?,
        markup: row.try_get(3)?,
        effective_at: row.try_get(4)?,
        created_at: row.try_get(5)?,
        created_by: row.try_get(6)?,
        prices: cleaned,
    })
}

async fn insert_card_price(
    tx: &mut Transaction<'_, Postgres>,
    revision_id: &str,
    price: &Price,
) -> Result<(), PricebookError> {
    let tool_calls = opt_json_map(&price.tool_calls)?;
    let tiers = opt_json_slice(&price.tiers)?;
    let windows = price
        .windows
        .as_ref()
        .map(serde_json::to_string)
        .transpose()
        .map_err(|err| PricebookError::InvalidData(err.to_string()))?;
    let containers = opt_json_map(&price.container_per_session)?;
    sqlx::query(
        "INSERT INTO olp.rate_card_prices \
         (rate_card_revision_id, provider_kind, vendor_id, model, operation, \
          input_per_million, cached_input_per_million, cache_write_input_per_million, \
          cache_write_5m_input_per_million, cache_write_1h_input_per_million, \
          output_per_million, audio_input_per_million, cached_audio_input_per_million, \
          audio_output_per_million, image_input_per_million, cached_image_input_per_million, \
          image_output_per_million, unit_price, per_request, batch_multiplier, \
          tool_calls, tiers, windows, currency, training_per_million, storage_per_gib_day, \
          cache_storage_per_million_token_hour, container_per_session) \
         VALUES ($1::uuid, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric, \
                 $8::text::numeric, $9::text::numeric, $10::text::numeric, $11::text::numeric, \
                 $12::text::numeric, $13::text::numeric, $14::text::numeric, $15::text::numeric, \
                 $16::text::numeric, $17::text::numeric, $18::text::numeric, $19::text::numeric, \
                 $20::text::numeric, $21::jsonb, $22::jsonb, $23::jsonb, $24, \
                 $25::text::numeric, $26::text::numeric, $27::text::numeric, $28::jsonb)",
    )
    .bind(revision_id)
    .bind(&price.provider_kind)
    .bind(&price.vendor_id)
    .bind(&price.model)
    .bind(&price.operation)
    .bind(&price.input_per_million)
    .bind(&price.cached_input_per_million)
    .bind(&price.cache_write_input_per_million)
    .bind(&price.cache_write_5m_input_per_million)
    .bind(&price.cache_write_1h_input_per_million)
    .bind(&price.output_per_million)
    .bind(&price.audio_input_per_million)
    .bind(&price.cached_audio_input_per_million)
    .bind(&price.audio_output_per_million)
    .bind(&price.image_input_per_million)
    .bind(&price.cached_image_input_per_million)
    .bind(&price.image_output_per_million)
    .bind(&price.unit_price)
    .bind(&price.per_request)
    .bind(&price.batch_multiplier)
    .bind(tool_calls)
    .bind(tiers)
    .bind(windows)
    .bind(&price.currency)
    .bind(&price.training_per_million)
    .bind(&price.storage_per_gib_day)
    .bind(&price.cache_storage_per_million_token_hour)
    .bind(containers)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

fn opt_json_map(map: &BTreeMap<String, String>) -> Result<Option<String>, PricebookError> {
    if map.is_empty() {
        return Ok(None);
    }
    serde_json::to_string(map)
        .map(Some)
        .map_err(|err| PricebookError::InvalidData(err.to_string()))
}

fn opt_json_slice<T: serde::Serialize>(slice: &[T]) -> Result<Option<String>, PricebookError> {
    if slice.is_empty() {
        return Ok(None);
    }
    serde_json::to_string(slice)
        .map(Some)
        .map_err(|err| PricebookError::InvalidData(err.to_string()))
}
