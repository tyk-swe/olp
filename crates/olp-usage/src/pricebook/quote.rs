use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use sqlx::{Postgres, Row, Transaction};

use crate::event::validate::ValidatedAttempt;
use crate::event::{AttemptUsage, Event, EventError, Origin};

use super::AttemptPricing;
use super::select::{
    GLOBAL_PINNED_CACHE, PinnedPricingCache, PricingInputs, RoutingPin, attempt_routing,
    evaluate_decoded_pricing_inputs, evaluate_pricing_inputs, select_pricing_inputs_sql,
};

#[derive(Debug, thiserror::Error)]
pub enum PriceSelectError {
    #[error("{0}")]
    InvalidEvent(#[from] EventError),
    #[error("price attempt database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("price attempt evaluation error: {0}")]
    Evaluation(String),
}

pub async fn price_attempt(
    tx: &mut Transaction<'_, Postgres>,
    event: &Event,
    attempt: &ValidatedAttempt,
) -> Result<AttemptPricing, PriceSelectError> {
    if let Some(cache) = attempt
        .attempt
        .routing
        .as_ref()
        .and_then(|r| r.cache.as_ref())
    {
        let currency = (!cache.currency.is_empty()).then(|| cache.currency.clone());
        return Ok(AttemptPricing {
            complete: true,
            estimated_cost: Some("0".to_owned()),
            charge: Some("0".to_owned()),
            list_cost: Some("0".to_owned()),
            contracted_cost: Some("0".to_owned()),
            currency,
            components: vec!["response_cache".to_owned()],
            ..AttemptPricing::default()
        });
    }
    let pin = attempt_routing(&attempt.attempt)?;
    let successful = attempt.attempt.error_class.is_none()
        && attempt.status_code.is_some_and(|code| {
            (200..=299).contains(&code) || (event.operation == "passthrough" && code == 304)
        });
    price_usage_quoted(
        tx,
        event,
        &attempt.usage,
        attempt.attempt.started_at,
        successful,
        &attempt.attempt.provider_id,
        &attempt.attempt.upstream_model,
        &pin,
        None,
    )
    .await
}

pub async fn price_baseline(
    tx: &mut Transaction<'_, Postgres>,
    event: &Event,
    attempt: &ValidatedAttempt,
) -> Result<Option<String>, PriceSelectError> {
    let Some(baseline) = attempt
        .attempt
        .routing
        .as_ref()
        .and_then(|r| r.baseline.as_ref())
    else {
        return Ok(None);
    };
    let successful = attempt.attempt.error_class.is_none()
        && attempt
            .status_code
            .is_some_and(|code| (200..=299).contains(&code));
    let pin = RoutingPin {
        vendor_id: baseline.vendor_id.clone(),
        ..RoutingPin::default()
    };
    match price_usage_quoted(
        tx,
        event,
        &attempt.usage,
        attempt.attempt.started_at,
        successful,
        &baseline.provider_id,
        &baseline.upstream_model,
        &pin,
        None,
    )
    .await
    {
        Ok(pricing) => Ok(pricing.estimated_cost),
        Err(PriceSelectError::Database(sqlx::Error::RowNotFound)) => Ok(None),
        Err(err) => Err(err),
    }
}

#[allow(
    clippy::too_many_arguments,
    reason = "Quote evaluation takes transaction, provider, model, operation, usage, timestamps, and consumer project"
)]
pub async fn quote_usage(
    tx: &mut Transaction<'_, Postgres>,
    provider_id: &str,
    model: &str,
    operation: &str,
    usage: &AttemptUsage,
    observed_at: DateTime<Utc>,
    started_at: DateTime<Utc>,
    successful: bool,
    project_id: Option<&str>,
) -> Result<AttemptPricing, PriceSelectError> {
    let synthetic = Event {
        version: 1,
        event_id: String::new(),
        request_id: String::new(),
        runtime_generation_id: String::new(),
        api_key_id: String::new(),
        route_slug: String::new(),
        operation: operation.to_owned(),
        surface: "openai".to_owned(),
        request_started_at: started_at,
        request_completed_at: started_at,
        observed_at,
        status_code: None,
        error_class: None,
        committed: successful,
        latency_ms: 0,
        first_byte_ms: None,
        input_tokens: None,
        output_tokens: None,
        cached_input_tokens: None,
        cache_write_input_tokens: None,
        cache_write_5m_input_tokens: None,
        cache_write_1h_input_tokens: None,
        audio_input_tokens: None,
        cached_audio_input_tokens: None,
        audio_output_tokens: None,
        image_input_tokens: None,
        cached_image_input_tokens: None,
        image_output_tokens: None,
        media_units: None,
        usage_complete: usage.evidence.complete(),
        unpriced: false,
        payload_captured: false,
        attempts: Vec::new(),
        training_tokens: None,
        storage_byte_seconds: None,
        cache_token_seconds: None,
        container_sessions: BTreeMap::default(),
        trace_id: String::new(),
        cache_lookup_reason: None,
        cache_result: String::new(),
        evaluator_guardrail_id: None,
        budget_boundary: String::new(),
        end_user_digest: String::new(),
        agent_principal_id: String::new(),
        member_principal_id: String::new(),
        delegation_pair_digest: String::new(),
        attribution: BTreeMap::default(),
        origin: Origin::default(),
        parent_request_id: None,
        guardrail_decisions: Vec::new(),
        budget_group_id: None,
        provider_id: None,
        upstream_model: None,
        http_outcome_pending: false,
        tool_calls: BTreeMap::default(),
        batch: false,
    };
    price_usage_quoted(
        tx,
        &synthetic,
        usage,
        started_at,
        successful,
        provider_id,
        model,
        &RoutingPin::default(),
        Some(project_id.unwrap_or("")),
    )
    .await
}

#[allow(
    clippy::too_many_arguments,
    reason = "Internal query helper forwards all relational pricing lookup dimensions"
)]
async fn price_usage_quoted(
    tx: &mut Transaction<'_, Postgres>,
    event: &Event,
    usage: &AttemptUsage,
    started_at: DateTime<Utc>,
    successful: bool,
    provider_id: &str,
    model: &str,
    pin: &RoutingPin,
    consumer_project: Option<&str>,
) -> Result<AttemptPricing, PriceSelectError> {
    let cache_key = if consumer_project.is_none() {
        PinnedPricingCache::key(provider_id, model, &event.operation, pin)
    } else {
        None
    };
    if let Some(ref key) = cache_key
        && let Some(cached) = GLOBAL_PINNED_CACHE.load(key, event.observed_at)
    {
        return evaluate_decoded_pricing_inputs(
            &cached.inputs,
            cached.price.as_ref(),
            cached.explicit.as_ref(),
            usage,
            started_at,
            successful,
            true,
        )
        .map_err(PriceSelectError::Evaluation);
    }
    let row = sqlx::query(select_pricing_inputs_sql())
        .bind(provider_id)
        .bind(model)
        .bind(&event.operation)
        .bind(event.observed_at)
        .bind(started_at)
        .bind(&pin.pricing_revision_id)
        .bind(&pin.provider_revision_id)
        .bind(pin.pinned)
        .bind(&pin.vendor_id)
        .bind(pin.discount_pinned)
        .bind(&pin.discount_id)
        .bind(pin.rate_card_pinned)
        .bind(&pin.rate_card_revision_id)
        .bind(&event.api_key_id)
        .bind(&event.route_slug)
        .bind(consumer_project.is_some())
        .bind(consumer_project.unwrap_or(""))
        .bind(pin.commitment_pinned)
        .bind(&pin.commitment_id)
        .fetch_one(&mut **tx)
        .await?;

    let effective_at: Option<DateTime<Utc>> = row.try_get(1)?;
    let price_doc: Option<String> = row.try_get(3)?;
    let explicit_doc: Option<String> = row.try_get(12)?;
    let inputs = PricingInputs {
        pricing_revision_id: row.try_get(0)?,
        currency: row.try_get(2)?,
        price_doc: price_doc.map(String::into_bytes),
        discount_id: row.try_get(4)?,
        discount_multiplier: row.try_get(5)?,
        commitment_id: row.try_get(6)?,
        commitment_amount: row.try_get(7)?,
        commitment_period: row.try_get(8)?,
        commitment_bucket: row.try_get(9)?,
        rate_card_revision_id: row.try_get(10)?,
        rate_card_markup: row.try_get(11)?,
        explicit_doc: explicit_doc.map(String::into_bytes),
    };
    if let Some(key) = cache_key
        && inputs.pricing_revision_id.is_some()
        && let Some(eff) = effective_at
    {
        let cached = GLOBAL_PINNED_CACHE
            .store(key, inputs, eff)
            .map_err(PriceSelectError::Evaluation)?;
        return evaluate_decoded_pricing_inputs(
            &cached.inputs,
            cached.price.as_ref(),
            cached.explicit.as_ref(),
            usage,
            started_at,
            successful,
            true,
        )
        .map_err(PriceSelectError::Evaluation);
    }
    evaluate_pricing_inputs(
        &inputs,
        usage,
        started_at,
        successful,
        consumer_project.is_none(),
    )
    .map_err(PriceSelectError::Evaluation)
}
