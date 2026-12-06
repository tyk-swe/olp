use std::collections::HashMap;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Utc};
use sqlx::{PgPool, Row};

use crate::rates::{
    Price, RoutingCardRevision, RoutingDiscount, RoutingPrice, decode_container_rates,
    unmarshal_price_components,
};

use super::{
    Inputs, Performance, RoutingRateCard, SignalLoadError, StaticWatermark, performance_key,
};

const STATIC_REFRESH_CEILING: Duration = Duration::from_mins(15);
const MAX_CATALOG_CAPACITY: usize = 100_000;

const STATIC_WATERMARK_SQL: &str = "SELECT \
 COALESCE((SELECT count(*)::text||':'||COALESCE(max(revision)::text,'')||':'||COALESCE(bit_xor(hashtext(id::text||':'||effective_at::text))::text,'') FROM olp.pricing_revisions),'')||'|'||COALESCE((SELECT count(*)::text FROM olp.prices),''), \
 COALESCE((SELECT count(*)::text||':'||COALESCE(bit_xor(hashtext(id::text||':'||multiplier::text||':'||effective_at::text))::text,'') FROM olp.pricing_discounts),''), \
 COALESCE((SELECT count(*)::text||':'||COALESCE(bit_xor(hashtext(r.id::text||':'||r.effective_at::text||':'||COALESCE(r.markup::text,'')))::text,'') FROM olp.rate_card_revisions r),'')||'|'||COALESCE((SELECT count(*)::text FROM olp.rate_cards),'')||'|'||COALESCE((SELECT count(*)::text FROM olp.rate_card_prices),''), \
 COALESCE((SELECT count(*)::text||':'||COALESCE(bit_xor(hashtext(id::text||':'||organization_id::text))::text,'') FROM olp.projects WHERE organization_id IS NOT NULL),'')";

pub async fn load(pool: &PgPool, now: DateTime<Utc>) -> Result<Inputs, SignalLoadError> {
    load_incremental(pool, now, None).await
}

pub async fn load_incremental(
    pool: &PgPool,
    now: DateTime<Utc>,
    previous: Option<&Inputs>,
) -> Result<Inputs, SignalLoadError> {
    let mut inputs = Inputs {
        refreshed_at: now,
        ..Inputs::default()
    };
    load_performance(pool, now, &mut inputs).await?;
    let ceiling =
        TimeDelta::from_std(STATIC_REFRESH_CEILING).unwrap_or_else(|_| TimeDelta::minutes(15));
    if let Some(prev) = previous
        && prev.static_at.is_some_and(|at| now - at < ceiling)
        && let Ok(mark) = read_static_watermark(pool).await
        && mark == prev.watermark
    {
        inputs.watermark = prev.watermark.clone();
        inputs.static_at = prev.static_at;
        inputs.prices = prev.prices.clone();
        inputs.price_index = prev.price_index.clone();
        inputs.discounts = prev.discounts.clone();
        inputs.discount_index = prev.discount_index.clone();
        inputs.rate_cards = prev.rate_cards.clone();
        inputs.project_organizations = prev.project_organizations.clone();
        return Ok(inputs);
    }
    if let Ok(mark) = read_static_watermark(pool).await {
        inputs.watermark = mark;
    }
    load_routing_prices(pool, now, &mut inputs).await?;
    load_routing_discounts(pool, now, &mut inputs).await?;
    load_routing_rate_cards(pool, now, &mut inputs).await?;
    inputs.build_indexes();
    inputs.static_at = Some(now);
    Ok(inputs)
}

async fn read_static_watermark(pool: &PgPool) -> Result<StaticWatermark, sqlx::Error> {
    let row = sqlx::query(STATIC_WATERMARK_SQL).fetch_one(pool).await?;
    Ok(StaticWatermark {
        pricing: row.try_get(0)?,
        discounts: row.try_get(1)?,
        rate_cards: row.try_get(2)?,
        projects: row.try_get(3)?,
    })
}

async fn load_performance(
    pool: &PgPool,
    now: DateTime<Utc>,
    inputs: &mut Inputs,
) -> Result<(), SignalLoadError> {
    let rows = sqlx::query(
        "SELECT a.provider_id::text, a.upstream_model, r.operation, a.routing->>'mode', count(*), \
         avg(CASE WHEN a.routing->>'mode' = 'streaming' THEN (a.routing->>'first_output_ms')::double precision ELSE a.latency_ms END), \
         CASE WHEN count(*) FILTER (WHERE a.routing->>'mode' = 'streaming' AND a.routing->>'streamed_output_tokens' IS NOT NULL AND a.latency_ms > (a.routing->>'first_output_ms')::double precision) >= 20 THEN \
           avg(CASE WHEN a.routing->>'mode' = 'streaming' AND a.latency_ms > (a.routing->>'first_output_ms')::double precision \
             THEN (a.routing->>'streamed_output_tokens')::double precision * 1000 / (a.latency_ms - (a.routing->>'first_output_ms')::double precision) END) END, \
         max(a.completed_at) \
         FROM olp.attempts a JOIN olp.requests r ON r.id = a.request_id AND r.started_at = a.request_started_at \
         WHERE a.completed_at >= $1::timestamptz - interval '5 minutes' AND a.completed_at <= $1 \
           AND a.error_class IS NULL AND a.routing->'cache' IS NULL AND a.status_code BETWEEN 200 AND 299 \
           AND a.latency_ms IS NOT NULL AND a.routing->>'mode' IN ('unary', 'streaming') \
           AND (a.routing->>'mode' <> 'streaming' OR a.routing->>'first_output_ms' IS NOT NULL) \
         GROUP BY a.provider_id, a.upstream_model, r.operation, a.routing->>'mode' HAVING count(*) >= 20 LIMIT 100001",
    )
    .bind(now)
    .fetch_all(pool)
    .await?;
    if rows.len() > MAX_CATALOG_CAPACITY {
        return Err(SignalLoadError::InvalidData(
            "routing performance catalogue exceeds bounded capacity".to_owned(),
        ));
    }
    for row in rows {
        let provider: String = row.try_get(0)?;
        let model: String = row.try_get(1)?;
        let op: String = row.try_get(2)?;
        let mode: String = row.try_get(3)?;
        inputs.performance.insert(
            performance_key(&provider, &model, &op, &mode),
            Performance {
                sample_count: row.try_get(4)?,
                latency_ms: row.try_get(5)?,
                throughput: row.try_get(6)?,
                observed_at: row.try_get(7)?,
            },
        );
    }
    Ok(())
}

async fn load_routing_prices(
    pool: &PgPool,
    now: DateTime<Utc>,
    inputs: &mut Inputs,
) -> Result<(), SignalLoadError> {
    let rows = sqlx::query(
        "WITH ranked AS ( \
           SELECT p.*, r.id AS rid, r.revision, r.effective_at, row_number() OVER \
             (PARTITION BY p.provider_kind, p.provider_id, p.vendor_id, p.model, p.operation, (r.effective_at > $1) \
              ORDER BY r.effective_at DESC, r.revision DESC) AS rank \
           FROM olp.prices p JOIN olp.pricing_revisions r ON r.id = p.pricing_revision_id) \
         SELECT rid::text, revision, effective_at, provider_kind, provider_id::text, vendor_id, model, operation, \
                input_per_million::text, output_per_million::text, cached_input_per_million::text, \
                cache_write_input_per_million::text, cache_write_5m_input_per_million::text, cache_write_1h_input_per_million::text, \
                audio_input_per_million::text, cached_audio_input_per_million::text, audio_output_per_million::text, \
                image_input_per_million::text, cached_image_input_per_million::text, image_output_per_million::text, \
                per_request::text, batch_multiplier::text, tool_calls::text, tiers::text, windows::text, \
                unit_price::text, btrim(currency), training_per_million::text, storage_per_gib_day::text, \
                cache_storage_per_million_token_hour::text, container_per_session::text \
         FROM ranked WHERE rank = 1 OR effective_at > $1 LIMIT 100001",
    )
    .bind(now)
    .fetch_all(pool)
    .await?;
    if rows.len() > MAX_CATALOG_CAPACITY {
        return Err(SignalLoadError::InvalidData(
            "routing price catalogue exceeds bounded capacity".to_owned(),
        ));
    }
    for row in rows {
        let mut price = Price {
            provider_kind: row.try_get(3)?,
            provider_id: row.try_get(4)?,
            vendor_id: row.try_get(5)?,
            model: row.try_get(6)?,
            operation: row.try_get(7)?,
            input_per_million: row.try_get(8)?,
            output_per_million: row.try_get(9)?,
            cached_input_per_million: row.try_get(10)?,
            cache_write_input_per_million: row.try_get(11)?,
            cache_write_5m_input_per_million: row.try_get(12)?,
            cache_write_1h_input_per_million: row.try_get(13)?,
            audio_input_per_million: row.try_get(14)?,
            cached_audio_input_per_million: row.try_get(15)?,
            audio_output_per_million: row.try_get(16)?,
            image_input_per_million: row.try_get(17)?,
            cached_image_input_per_million: row.try_get(18)?,
            image_output_per_million: row.try_get(19)?,
            per_request: row.try_get(20)?,
            batch_multiplier: row.try_get(21)?,
            unit_price: row.try_get(25)?,
            currency: row.try_get(26)?,
            training_per_million: row.try_get(27)?,
            storage_per_gib_day: row.try_get(28)?,
            cache_storage_per_million_token_hour: row.try_get(29)?,
            ..Price::default()
        };
        let tool_calls: Option<String> = row.try_get(22)?;
        let tiers: Option<String> = row.try_get(23)?;
        let windows: Option<String> = row.try_get(24)?;
        let containers: Option<String> = row.try_get(30)?;
        decode_container_rates(&mut price, containers.as_deref())
            .map_err(SignalLoadError::InvalidData)?;
        unmarshal_price_components(
            &mut price,
            tool_calls.as_deref(),
            tiers.as_deref(),
            windows.as_deref(),
            "routing",
        )
        .map_err(SignalLoadError::InvalidData)?;
        inputs.prices.push(RoutingPrice::from_parts(
            price,
            row.try_get(0)?,
            row.try_get(1)?,
            row.try_get(2)?,
        ));
    }
    Ok(())
}

async fn load_routing_discounts(
    pool: &PgPool,
    now: DateTime<Utc>,
    inputs: &mut Inputs,
) -> Result<(), SignalLoadError> {
    let rows = sqlx::query(
        "SELECT id::text, provider_kind, vendor_id, provider_id::text, multiplier::text, effective_at, created_at \
         FROM ( \
           (SELECT DISTINCT ON (provider_kind, vendor_id, provider_id) * \
            FROM olp.pricing_discounts WHERE effective_at <= $1 \
            ORDER BY provider_kind, vendor_id, provider_id, effective_at DESC, created_at DESC, id DESC) \
           UNION ALL \
           (SELECT * FROM olp.pricing_discounts WHERE effective_at > $1 AND effective_at <= $1::timestamptz + interval '90 days') \
         ) discounts ORDER BY id LIMIT 100001",
    )
    .bind(now)
    .fetch_all(pool)
    .await?;
    if rows.len() > MAX_CATALOG_CAPACITY {
        return Err(SignalLoadError::InvalidData(
            "routing discount catalogue exceeds bounded capacity".to_owned(),
        ));
    }
    for row in rows {
        let discount = RoutingDiscount::from_parts(
            row.try_get(0)?,
            row.try_get(1)?,
            row.try_get(2)?,
            row.try_get(3)?,
            row.try_get(4)?,
            row.try_get(5)?,
            row.try_get(6)?,
        )
        .map_err(SignalLoadError::InvalidData)?;
        inputs.discounts.push(discount);
    }
    Ok(())
}

async fn load_routing_rate_cards(
    pool: &PgPool,
    now: DateTime<Utc>,
    inputs: &mut Inputs,
) -> Result<(), SignalLoadError> {
    let proj_rows = sqlx::query(
        "SELECT id::text, organization_id::text FROM olp.projects WHERE organization_id IS NOT NULL",
    )
    .fetch_all(pool)
    .await?;
    for row in proj_rows {
        inputs
            .project_organizations
            .insert(row.try_get(0)?, row.try_get(1)?);
    }
    let card_rows =
        sqlx::query("SELECT id::text, organization_id::text, project_id::text FROM olp.rate_cards")
            .fetch_all(pool)
            .await?;
    let mut cards: HashMap<String, RoutingRateCard> = HashMap::with_capacity(card_rows.len());
    let mut order = Vec::with_capacity(card_rows.len());
    for row in card_rows {
        let id: String = row.try_get(0)?;
        order.push(id.clone());
        cards.insert(
            id.clone(),
            RoutingRateCard {
                id,
                organization_id: row.try_get(1)?,
                project_id: row.try_get(2)?,
                revisions: Vec::new(),
            },
        );
    }
    if cards.is_empty() {
        return Ok(());
    }
    let (rev_order, rev_to_card, mut revisions) = load_card_revisions(pool, now).await?;
    if !rev_order.is_empty() {
        load_card_prices(pool, &rev_order, &mut revisions).await?;
    }
    for rev_id in rev_order {
        if let (Some(card_id), Some(rev)) = (rev_to_card.get(&rev_id), revisions.remove(&rev_id))
            && let Some(card) = cards.get_mut(card_id)
        {
            card.revisions.push(rev);
        }
    }
    for id in order {
        if let Some(card) = cards.remove(&id) {
            inputs.rate_cards.push(card);
        }
    }
    Ok(())
}

type CardRevisionBundle = (
    Vec<String>,
    HashMap<String, String>,
    HashMap<String, RoutingCardRevision>,
);

async fn load_card_revisions(
    pool: &PgPool,
    now: DateTime<Utc>,
) -> Result<CardRevisionBundle, SignalLoadError> {
    let rev_rows = sqlx::query(
        "SELECT id::text, rate_card_id::text, revision, markup::text, effective_at \
         FROM ( \
           (SELECT DISTINCT ON (rate_card_id) * FROM olp.rate_card_revisions WHERE effective_at <= $1 \
            ORDER BY rate_card_id, effective_at DESC, revision DESC) \
           UNION ALL \
           (SELECT * FROM olp.rate_card_revisions WHERE effective_at > $1) \
         ) active ORDER BY rate_card_id, revision DESC LIMIT 100001",
    )
    .bind(now)
    .fetch_all(pool)
    .await?;
    if rev_rows.len() > MAX_CATALOG_CAPACITY {
        return Err(SignalLoadError::InvalidData(
            "routing rate card revision catalogue exceeds bounded capacity".to_owned(),
        ));
    }
    let mut rev_to_card: HashMap<String, String> = HashMap::with_capacity(rev_rows.len());
    let mut revisions: HashMap<String, RoutingCardRevision> =
        HashMap::with_capacity(rev_rows.len());
    let mut rev_order: Vec<String> = Vec::with_capacity(rev_rows.len());
    for row in rev_rows {
        let rev_id: String = row.try_get(0)?;
        let card_id: String = row.try_get(1)?;
        let rev = RoutingCardRevision::from_parts(
            rev_id.clone(),
            row.try_get(2)?,
            row.try_get(3)?,
            row.try_get(4)?,
            Vec::new(),
        )
        .map_err(SignalLoadError::InvalidData)?;
        rev_to_card.insert(rev_id.clone(), card_id);
        rev_order.push(rev_id.clone());
        revisions.insert(rev_id, rev);
    }
    Ok((rev_order, rev_to_card, revisions))
}

async fn load_card_prices(
    pool: &PgPool,
    rev_order: &[String],
    revisions: &mut HashMap<String, RoutingCardRevision>,
) -> Result<(), SignalLoadError> {
    let price_rows = sqlx::query(
        "SELECT rate_card_revision_id::text, provider_kind, vendor_id, model, operation, \
         input_per_million::text, cached_input_per_million::text, cache_write_input_per_million::text, \
         cache_write_5m_input_per_million::text, cache_write_1h_input_per_million::text, \
         output_per_million::text, audio_input_per_million::text, cached_audio_input_per_million::text, \
         audio_output_per_million::text, image_input_per_million::text, cached_image_input_per_million::text, \
         image_output_per_million::text, unit_price::text, per_request::text, batch_multiplier::text, \
         tool_calls::text, tiers::text, windows::text, btrim(currency), training_per_million::text, \
         storage_per_gib_day::text, cache_storage_per_million_token_hour::text, container_per_session::text \
         FROM olp.rate_card_prices WHERE rate_card_revision_id = ANY($1::uuid[]) LIMIT 100001",
    )
    .bind(rev_order)
    .fetch_all(pool)
    .await?;
    if price_rows.len() > MAX_CATALOG_CAPACITY {
        return Err(SignalLoadError::InvalidData(
            "routing rate card price catalogue exceeds bounded capacity".to_owned(),
        ));
    }
    for row in price_rows {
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
            .map_err(SignalLoadError::InvalidData)?;
        unmarshal_price_components(
            &mut price,
            tool_calls.as_deref(),
            tiers.as_deref(),
            windows.as_deref(),
            "routing rate card",
        )
        .map_err(SignalLoadError::InvalidData)?;
        if let Some(rev) = revisions.get_mut(&rev_id) {
            rev.prices.push(RoutingPrice::from_parts(
                price,
                String::new(),
                0,
                rev.effective_at,
            ));
        }
    }
    Ok(())
}
