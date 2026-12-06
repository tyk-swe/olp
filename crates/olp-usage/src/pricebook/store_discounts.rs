use std::collections::BTreeMap;

use chrono::Utc;
use olp_domain::ids;
use olp_domain::problem::Problem;
use sqlx::{PgPool, Postgres, Row, Transaction};

use crate::rates::{Price, decode_container_rates, unmarshal_price_components};

use super::normalize::{Normalizer, normalize_price_amount, valid_provider_kind};
use super::store::PricebookError;
use super::{CardInForce, Discount, DiscountInForce, DiscountInput};

pub async fn normalize_discount(
    tx: &mut Transaction<'_, Postgres>,
    input: &DiscountInput,
    normalizer: Normalizer,
) -> Result<Discount, PricebookError> {
    let provider_kind = input.provider_kind.trim().to_owned();
    if !valid_provider_kind(&provider_kind) {
        return Err(Problem::invalid("provider_kind", "Use a supported provider kind.").into());
    }
    let vendor_id = match input.vendor_id.as_deref() {
        Some(raw) => {
            let trimmed = raw.trim().to_owned();
            if normalizer.vendor_kind(&trimmed) != Some(provider_kind.as_str()) {
                return Err(Problem::invalid(
                    "vendor_id",
                    "The discount vendor must match the connector.",
                )
                .into());
            }
            Some(trimmed)
        }
        None => None,
    };
    let provider_id = if let Some(raw) = input.provider_id.as_deref() {
        let id = ids::parse(raw)
            .map_err(|_| Problem::invalid("provider_id", "Use a valid provider identifier."))?;
        let kind: Option<String> =
            sqlx::query_scalar("SELECT kind FROM olp.providers WHERE id = $1::uuid")
                .bind(&id)
                .fetch_optional(&mut **tx)
                .await?;
        if kind.as_deref() != Some(provider_kind.as_str()) {
            return Err(Problem::invalid(
                "provider_id",
                "A discount must reference a provider of the declared kind.",
            )
            .into());
        }
        Some(id)
    } else {
        if provider_kind == "plugin" {
            return Err(Problem::invalid(
                "provider_id",
                "Scope a plugin provider's discount to that provider.",
            )
            .into());
        }
        None
    };
    let Some(ref raw_mult) = input.multiplier else {
        return Err(Problem::invalid("multiplier", "A discount needs a multiplier.").into());
    };
    let multiplier = normalize_price_amount(raw_mult)
        .map_err(|_| Problem::invalid("multiplier", "Use a non-negative decimal."))?;
    let now = Utc::now();
    let effective_at = match input.effective_at {
        Some(ts) if ts < now => {
            return Err(Problem::invalid(
                "effective_at",
                "Choose an effective time now or in the future.",
            )
            .into());
        }
        Some(ts) => ts,
        None => now,
    };
    Ok(Discount {
        id: String::new(),
        provider_kind,
        vendor_id,
        provider_id,
        provider_name: None,
        multiplier,
        effective_at,
        created_at: now,
        created_by: String::new(),
    })
}

pub async fn create_discount(
    tx: &mut Transaction<'_, Postgres>,
    actor: &str,
    mut discount: Discount,
) -> Result<Discount, PricebookError> {
    discount.id = ids::new_uuid_v7();
    sqlx::query(
        "INSERT INTO olp.pricing_discounts \
         (id, provider_kind, vendor_id, provider_id, multiplier, effective_at, created_by) \
         VALUES ($1::uuid, $2, $3, $4::uuid, $5::text::numeric, $6, $7::uuid)",
    )
    .bind(&discount.id)
    .bind(&discount.provider_kind)
    .bind(&discount.vendor_id)
    .bind(&discount.provider_id)
    .bind(&discount.multiplier)
    .bind(discount.effective_at)
    .bind(actor)
    .execute(&mut **tx)
    .await?;
    let row = sqlx::query(
        "SELECT d.id::text, d.provider_kind, d.vendor_id, d.provider_id::text, \
                p.name, d.multiplier::text, d.effective_at, d.created_at, d.created_by::text \
         FROM olp.pricing_discounts d \
         LEFT JOIN olp.providers p ON p.id = d.provider_id \
         WHERE d.id = $1::uuid",
    )
    .bind(&discount.id)
    .fetch_one(&mut **tx)
    .await?;
    Ok(Discount {
        id: row.try_get(0)?,
        provider_kind: row.try_get(1)?,
        vendor_id: row.try_get(2)?,
        provider_id: row.try_get(3)?,
        provider_name: row.try_get(4)?,
        multiplier: row.try_get(5)?,
        effective_at: row.try_get(6)?,
        created_at: row.try_get(7)?,
        created_by: row.try_get(8)?,
    })
}

pub async fn read_cards_in_force(pool: &PgPool) -> Result<Vec<CardInForce>, sqlx::Error> {
    let rows = sqlx::query(
        "SELECT c.id::text, \
         (SELECT name FROM olp.organizations WHERE id = c.organization_id), \
         (SELECT name FROM olp.projects WHERE id = c.project_id), \
         rev.id::text, rev.markup::text \
         FROM olp.rate_cards c \
         LEFT JOIN LATERAL ( \
           SELECT r.id, r.markup FROM olp.rate_card_revisions r \
           WHERE r.rate_card_id = c.id AND r.effective_at <= now() \
           ORDER BY r.effective_at DESC, r.revision DESC LIMIT 1 \
         ) rev ON true ORDER BY c.id",
    )
    .fetch_all(pool)
    .await?;
    rows.into_iter()
        .map(|row| {
            Ok(CardInForce {
                id: row.try_get(0)?,
                organization: row.try_get(1)?,
                project: row.try_get(2)?,
                revision_id: row.try_get(3)?,
                markup: row.try_get(4)?,
            })
        })
        .collect()
}

pub async fn read_discounts_in_force(pool: &PgPool) -> Result<Vec<DiscountInForce>, sqlx::Error> {
    let rows = sqlx::query(
        "SELECT DISTINCT ON (provider_kind, COALESCE(vendor_id, ''), COALESCE(provider_id::text, '')) \
         provider_kind, vendor_id, provider_id::text, multiplier::text \
         FROM olp.pricing_discounts WHERE effective_at <= now() \
         ORDER BY provider_kind, COALESCE(vendor_id, ''), COALESCE(provider_id::text, ''), \
                  effective_at DESC, created_at DESC, id DESC",
    )
    .fetch_all(pool)
    .await?;
    rows.into_iter()
        .map(|row| {
            Ok(DiscountInForce {
                provider_kind: row.try_get(0)?,
                vendor_id: row.try_get(1)?,
                provider_id: row.try_get(2)?,
                multiplier: row.try_get(3)?,
            })
        })
        .collect()
}

pub async fn load_card_prices_by_revisions(
    pool: &PgPool,
    revision_ids: &[String],
) -> Result<BTreeMap<String, Vec<Price>>, PricebookError> {
    if revision_ids.is_empty() {
        return Ok(BTreeMap::new());
    }
    let rows = sqlx::query(
        "SELECT rate_card_revision_id::text, provider_kind, vendor_id, model, operation, \
         input_per_million::text, cached_input_per_million::text, cache_write_input_per_million::text, \
         cache_write_5m_input_per_million::text, cache_write_1h_input_per_million::text, \
         output_per_million::text, audio_input_per_million::text, cached_audio_input_per_million::text, \
         audio_output_per_million::text, image_input_per_million::text, cached_image_input_per_million::text, \
         image_output_per_million::text, unit_price::text, per_request::text, batch_multiplier::text, \
         tool_calls::text, tiers::text, windows::text, btrim(currency), training_per_million::text, \
         storage_per_gib_day::text, cache_storage_per_million_token_hour::text, container_per_session::text \
         FROM olp.rate_card_prices \
         WHERE rate_card_revision_id = ANY($1::uuid[]) \
         ORDER BY rate_card_revision_id, provider_kind, vendor_id, model, operation",
    )
    .bind(revision_ids)
    .fetch_all(pool)
    .await?;
    let mut by_rev: BTreeMap<String, Vec<Price>> = BTreeMap::new();
    for row in rows {
        let rev_id: String = row.try_get(0)?;
        let mut price = Price {
            provider_kind: row.try_get(1)?,
            vendor_id: row.try_get(2)?,
            model: row.try_get(3)?,
            operation: row.try_get(4)?,
            input_per_million: row.try_get(5)?,
            cached_input_per_million: row.try_get(6)?,
            cache_write_input_per_million: row.try_get(7)?,
            cache_write_5m_input_per_million: row.try_get(8)?,
            cache_write_1h_input_per_million: row.try_get(9)?,
            output_per_million: row.try_get(10)?,
            audio_input_per_million: row.try_get(11)?,
            cached_audio_input_per_million: row.try_get(12)?,
            audio_output_per_million: row.try_get(13)?,
            image_input_per_million: row.try_get(14)?,
            cached_image_input_per_million: row.try_get(15)?,
            image_output_per_million: row.try_get(16)?,
            unit_price: row.try_get(17)?,
            per_request: row.try_get(18)?,
            batch_multiplier: row.try_get(19)?,
            currency: row.try_get(23)?,
            training_per_million: row.try_get(24)?,
            storage_per_gib_day: row.try_get(25)?,
            cache_storage_per_million_token_hour: row.try_get(26)?,
            ..Price::default()
        };
        let tool_calls: Option<String> = row.try_get(20)?;
        let tiers: Option<String> = row.try_get(21)?;
        let windows: Option<String> = row.try_get(22)?;
        let containers: Option<String> = row.try_get(27)?;
        decode_container_rates(&mut price, containers.as_deref())
            .map_err(PricebookError::InvalidData)?;
        unmarshal_price_components(
            &mut price,
            tool_calls.as_deref(),
            tiers.as_deref(),
            windows.as_deref(),
            "rate card",
        )
        .map_err(PricebookError::InvalidData)?;
        by_rev.entry(rev_id).or_default().push(price);
    }
    Ok(by_rev)
}
