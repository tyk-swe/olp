use std::collections::HashMap;
use std::sync::{LazyLock, RwLock};

use chrono::{DateTime, Utc};
use olp_domain::vendors;
use serde::Deserialize;

use crate::event::{Attempt, AttemptUsage, EventError};
use crate::rates::{
    Cost, Price, PriceLine, UsagePricing, apply_markup, decode_price_row_json, evaluate_price,
    scale_price_lines,
};

use super::AttemptPricing;
use super::lines::{charge_lines_kept, cost_lines_kept};
pub use super::quote::{PriceSelectError, price_attempt, price_baseline, quote_usage};

const MAX_PINNED_CACHE_ENTRIES: usize = 4096;

#[allow(
    clippy::struct_excessive_bools,
    reason = "RoutingPin records four independent pin flags matching Go pricebook.routingPin"
)]
#[derive(Debug, Default, Clone)]
pub struct RoutingPin {
    pub commitment_pinned: bool,
    pub commitment_id: Option<String>,
    pub pricing_revision_id: Option<String>,
    pub provider_revision_id: Option<String>,
    pub pinned: bool,
    pub vendor_id: Option<String>,
    pub discount_pinned: bool,
    pub discount_id: Option<String>,
    pub rate_card_pinned: bool,
    pub rate_card_revision_id: Option<String>,
}

#[derive(Deserialize)]
struct PolicyCommitment {
    #[serde(default)]
    id: String,
}

#[derive(Deserialize)]
struct AttemptPolicy {
    #[serde(default)]
    commitment_pinned: bool,
    commitment: Option<PolicyCommitment>,
    pricing_pinned: Option<bool>,
    vendor_id: Option<String>,
    discount_pinned: Option<bool>,
    discount_id: Option<String>,
    rate_card_pinned: Option<bool>,
    rate_card_revision_id: Option<String>,
}

pub fn attempt_routing(attempt: &Attempt) -> Result<RoutingPin, EventError> {
    let Some(ref routing) = attempt.routing else {
        return Ok(RoutingPin::default());
    };
    let provider_revision_id =
        (!routing.provider_revision_id.is_empty()).then(|| routing.provider_revision_id.clone());
    let mut pin = RoutingPin {
        pricing_revision_id: routing.pricing_revision_id.clone(),
        provider_revision_id,
        pinned: routing.pricing_revision_id.is_some(),
        ..RoutingPin::default()
    };
    let Some(ref raw_policy) = routing.policy else {
        return Ok(pin);
    };
    let policy: AttemptPolicy = serde_json::from_str(raw_policy.get())
        .map_err(|_| EventError::Invalid("attempt routing policy is malformed".to_owned()))?;
    if policy.pricing_pinned == Some(true) {
        pin.pinned = true;
    }
    pin.commitment_pinned = policy.commitment_pinned;
    if let Some(c) = policy.commitment
        && !c.id.is_empty()
    {
        pin.commitment_id = Some(c.id);
    }
    pin.vendor_id = policy.vendor_id;
    if policy.discount_pinned == Some(true) {
        pin.discount_pinned = true;
        pin.discount_id = policy.discount_id;
    }
    if policy.rate_card_pinned == Some(true) {
        pin.rate_card_pinned = true;
        pin.rate_card_revision_id = policy.rate_card_revision_id;
    }
    Ok(pin)
}

static SELECT_PRICING_INPUTS_SQL: LazyLock<String> = LazyLock::new(|| {
    let cases: String = vendors::all()
        .iter()
        .filter(|c| c.kind_default && c.id != c.connector)
        .map(|c| format!("WHEN '{}' THEN '{}'", c.connector, c.id))
        .collect::<Vec<_>>()
        .join("\n                                  ");
    format!(
        r"SELECT selected.pricing_revision_id::text,
        selected.effective_at,
        selected.currency,
        selected.price_doc::text,
        discount.id::text,
        discount.multiplier::text,
        commitment.id::text,
        commitment.amount::text,
        commitment.period,
        olp.commitment_bucket(commitment.period, $5::timestamptz),
        cardrev.rate_card_revision_id::text,
        cardrev.markup::text,
        explicit.doc::text
    FROM olp.providers provider
    LEFT JOIN olp.provider_revisions provider_revision
        ON provider_revision.id = COALESCE($7::uuid, provider.active_revision_id)
       AND provider_revision.provider_id = provider.id
    CROSS JOIN LATERAL (
        SELECT COALESCE(provider_revision.configuration->>'kind', provider.kind) AS kind,
               CASE WHEN $8::boolean THEN $9::text
                    ELSE COALESCE(CASE WHEN provider_revision.id IS NOT NULL
                                      THEN provider_revision.configuration->'options'->>'vendor_id'
                                      ELSE provider.configuration->'options'->>'vendor_id' END,
                                  CASE COALESCE(provider_revision.configuration->>'kind', provider.kind)
                                  {cases}
                                  ELSE COALESCE(provider_revision.configuration->>'kind', provider.kind)
                              END) END AS vendor
    ) derived
    LEFT JOIN LATERAL (
        SELECT revision.id AS pricing_revision_id, revision.effective_at, to_jsonb(price) AS price_doc,
               btrim(price.currency::text) AS currency
        FROM olp.pricing_revisions revision
        JOIN olp.prices price ON price.pricing_revision_id = revision.id
        WHERE revision.effective_at <= $4
          AND ($7::uuid IS NULL OR provider_revision.id IS NOT NULL)
          AND (NOT $8::boolean OR revision.id = $6::uuid)
          AND price.provider_kind = derived.kind
          AND (price.vendor_id IS NULL OR price.vendor_id = derived.vendor)
          AND (price.provider_id IS NULL OR price.provider_id = provider.id)
          AND price.model = $2 AND price.operation = $3
        ORDER BY (price.provider_id IS NOT NULL) DESC, (price.vendor_id IS NOT NULL) DESC,
                 revision.effective_at DESC, revision.revision DESC
        LIMIT 1) selected ON true
    LEFT JOIN LATERAL (
        SELECT d.id, d.multiplier
        FROM olp.pricing_discounts d
        WHERE ($10::boolean AND d.id = $11::uuid)
           OR (NOT $10::boolean
               AND d.effective_at <= $4
               AND d.provider_kind = derived.kind
               AND (d.vendor_id IS NULL OR d.vendor_id = derived.vendor)
               AND (d.provider_id IS NULL OR d.provider_id = provider.id))
        ORDER BY (d.provider_id IS NOT NULL) DESC, (d.vendor_id IS NOT NULL) DESC,
                 d.effective_at DESC, d.created_at DESC, d.id DESC
        LIMIT 1) discount ON true
    LEFT JOIN LATERAL (
        SELECT s.id, s.amount, s.period
        FROM olp.commitment_schedules s
        WHERE s.provider_id = provider.id AND
          (($18::boolean AND s.id = $19::uuid) OR (NOT $18::boolean AND s.effective_at <= $5 AND (s.ends_at IS NULL OR s.ends_at > $5)))
        ORDER BY s.effective_at DESC LIMIT 1
    ) commitment ON true
    CROSS JOIN LATERAL (
        SELECT CASE WHEN $16::boolean
                    THEN NULLIF($17::text, '')::uuid
                    ELSE COALESCE(
                        (SELECT k.project_id FROM olp.api_keys k WHERE k.id = NULLIF($14::text, '')::uuid),
                        (SELECT p.project_id FROM olp.providers p WHERE p.id = provider.id),
                        (SELECT r.project_id FROM olp.routes r WHERE r.slug = $15)) END AS project_id
    ) consumer
    LEFT JOIN LATERAL (
        SELECT rev.id AS rate_card_revision_id, rev.markup
        FROM olp.rate_card_revisions rev
        JOIN olp.rate_cards card ON card.id = rev.rate_card_id
        WHERE ($12::boolean AND rev.id = $13::uuid)
           OR (NOT $12::boolean AND rev.effective_at <= $4
               AND (card.project_id = consumer.project_id
                    OR card.organization_id = (SELECT p.organization_id FROM olp.projects p
                                               WHERE p.id = consumer.project_id)
                    OR (card.organization_id IS NULL AND card.project_id IS NULL)))
        ORDER BY (card.project_id IS NOT NULL) DESC,
                 (card.organization_id IS NOT NULL) DESC,
                 rev.effective_at DESC, rev.revision DESC
        LIMIT 1) cardrev ON true
    LEFT JOIN LATERAL (
        SELECT to_jsonb(cp) AS doc FROM olp.rate_card_prices cp
        WHERE cp.rate_card_revision_id = cardrev.rate_card_revision_id
          AND cp.provider_kind = derived.kind
          AND (cp.vendor_id IS NULL OR cp.vendor_id = derived.vendor)
          AND cp.model = $2 AND cp.operation = $3
        ORDER BY (cp.vendor_id IS NOT NULL) DESC
        LIMIT 1) explicit ON true
    WHERE provider.id = $1::uuid"
    )
});

pub fn select_pricing_inputs_sql() -> &'static str {
    &SELECT_PRICING_INPUTS_SQL
}

#[derive(Debug, Default, Clone)]
pub struct PricingInputs {
    pub pricing_revision_id: Option<String>,
    pub currency: Option<String>,
    pub price_doc: Option<Vec<u8>>,
    pub discount_id: Option<String>,
    pub discount_multiplier: Option<String>,
    pub commitment_id: Option<String>,
    pub commitment_amount: Option<String>,
    pub commitment_period: Option<String>,
    pub commitment_bucket: Option<DateTime<Utc>>,
    pub rate_card_revision_id: Option<String>,
    pub rate_card_markup: Option<String>,
    pub explicit_doc: Option<Vec<u8>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub(crate) struct PinnedKey {
    provider_id: String,
    provider_revision_id: String,
    pricing_revision_id: String,
    vendor_id: Option<String>,
    model: String,
    operation: String,
    discount_id: Option<String>,
    rate_card_revision_id: Option<String>,
}

#[derive(Clone)]
pub(crate) struct CachedInputs {
    pub inputs: PricingInputs,
    effective_at: DateTime<Utc>,
    pub price: Option<Price>,
    pub explicit: Option<Price>,
}

#[derive(Default)]
pub struct PinnedPricingCache {
    inner: RwLock<HashMap<PinnedKey, CachedInputs>>,
}

impl PinnedPricingCache {
    pub fn new() -> Self {
        Self::default()
    }

    pub(crate) fn key(
        provider_id: &str,
        model: &str,
        operation: &str,
        pin: &RoutingPin,
    ) -> Option<PinnedKey> {
        if !pin.pinned
            || !pin.discount_pinned
            || !pin.rate_card_pinned
            || !pin.commitment_pinned
            || pin.commitment_id.is_some()
        {
            return None;
        }
        Some(PinnedKey {
            provider_id: provider_id.to_owned(),
            provider_revision_id: pin.provider_revision_id.clone()?,
            pricing_revision_id: pin.pricing_revision_id.clone()?,
            vendor_id: pin.vendor_id.clone(),
            model: model.to_owned(),
            operation: operation.to_owned(),
            discount_id: pin.discount_id.clone(),
            rate_card_revision_id: pin.rate_card_revision_id.clone(),
        })
    }

    pub(crate) fn load(&self, key: &PinnedKey, observed_at: DateTime<Utc>) -> Option<CachedInputs> {
        let guard = self.inner.read().ok()?;
        let entry = guard.get(key)?;
        (observed_at >= entry.effective_at).then(|| entry.clone())
    }

    pub(crate) fn store(
        &self,
        key: PinnedKey,
        inputs: PricingInputs,
        effective_at: DateTime<Utc>,
    ) -> Result<CachedInputs, String> {
        let price = inputs
            .price_doc
            .as_deref()
            .filter(|b| !b.is_empty())
            .map(decode_price_row_json)
            .transpose()?;
        let explicit = inputs
            .explicit_doc
            .as_deref()
            .filter(|b| !b.is_empty())
            .map(decode_price_row_json)
            .transpose()?;
        let entry = CachedInputs {
            inputs,
            effective_at,
            price,
            explicit,
        };
        if let Ok(mut guard) = self.inner.write() {
            if guard.len() >= MAX_PINNED_CACHE_ENTRIES {
                guard.clear();
            }
            guard.insert(key, entry.clone());
        }
        Ok(entry)
    }
}

pub(crate) static GLOBAL_PINNED_CACHE: LazyLock<PinnedPricingCache> =
    LazyLock::new(PinnedPricingCache::new);

pub fn evaluate_pricing_inputs(
    inputs: &PricingInputs,
    usage: &AttemptUsage,
    started_at: DateTime<Utc>,
    successful: bool,
    for_storage: bool,
) -> Result<AttemptPricing, String> {
    let price = inputs
        .price_doc
        .as_deref()
        .filter(|b| !b.is_empty())
        .map(decode_price_row_json)
        .transpose()?;
    let explicit = inputs
        .explicit_doc
        .as_deref()
        .filter(|b| !b.is_empty())
        .map(decode_price_row_json)
        .transpose()?;
    evaluate_decoded_pricing_inputs(
        inputs,
        price.as_ref(),
        explicit.as_ref(),
        usage,
        started_at,
        successful,
        for_storage,
    )
}

pub fn evaluate_decoded_pricing_inputs(
    inputs: &PricingInputs,
    price: Option<&Price>,
    explicit: Option<&Price>,
    usage: &AttemptUsage,
    started_at: DateTime<Utc>,
    successful: bool,
    for_storage: bool,
) -> Result<AttemptPricing, String> {
    let mut pricing = AttemptPricing {
        pricing_revision_id: inputs.pricing_revision_id.clone(),
        currency: inputs.currency.as_deref().map(|s| s.trim().to_owned()),
        commitment_schedule_id: inputs.commitment_id.clone(),
        commitment_bucket: inputs.commitment_bucket,
        rate_card_revision_id: inputs.rate_card_revision_id.clone(),
        ..AttemptPricing::default()
    };
    let committed = inputs.commitment_id.is_some();
    let priced = price
        .map(|p| {
            evaluate_price(
                Some(p),
                usage,
                started_at,
                successful,
                inputs.discount_multiplier.as_deref(),
            )
        })
        .unwrap_or_default();
    pricing.complete = priced.complete;

    if priced.complete && usage.evidence.complete() {
        let list_str = pricing_amount(&priced.list_cost, for_storage);
        let contracted_str = pricing_amount(&priced.cost, for_storage);
        let mut estimated_str = contracted_str.clone();
        let mut components = priced.components.clone();
        if committed {
            "0".clone_into(&mut estimated_str);
            components.push("commitment".to_owned());
            pricing.commitment_weight = Some(list_str.clone());
            pricing
                .commitment_amount
                .clone_from(&inputs.commitment_amount);
            pricing
                .commitment_period
                .clone_from(&inputs.commitment_period);
        }
        pricing.discount_id.clone_from(&inputs.discount_id);
        pricing.list_cost = Some(list_str);
        pricing.contracted_cost = Some(contracted_str);
        pricing.estimated_cost = Some(estimated_str);
        pricing.components = components;
        let cost_lines = marshal_price_lines(&priced.lines)?;
        pricing.cost_lines = cost_lines_kept(
            Some(cost_lines.as_slice()),
            pricing.list_cost.as_deref(),
            pricing.contracted_cost.as_deref(),
        );
    }

    let (mut charge, mut charge_lines) = evaluate_charge_leg(
        inputs, explicit, usage, started_at, successful, committed, &priced,
    )?;
    if !usage.evidence.complete() {
        charge = None;
        charge_lines = None;
    }
    if let Some(ref c) = charge {
        pricing.charge = Some(pricing_amount(c, for_storage));
    }
    pricing.charge_lines = charge_lines_kept(charge_lines.as_deref(), pricing.charge.as_deref());
    Ok(pricing)
}

fn pricing_amount(cost: &Cost, for_storage: bool) -> String {
    if for_storage {
        cost.for_storage().to_string()
    } else {
        cost.to_string()
    }
}

fn evaluate_charge_leg(
    inputs: &PricingInputs,
    explicit_price: Option<&Price>,
    usage: &AttemptUsage,
    started_at: DateTime<Utc>,
    successful: bool,
    committed: bool,
    priced: &UsagePricing,
) -> Result<(Option<Cost>, Option<Vec<u8>>), String> {
    if let Some(explicit_p) = explicit_price {
        let explicit = evaluate_price(Some(explicit_p), usage, started_at, successful, None);
        if !explicit.complete {
            return Ok((None, None));
        }
        let lines = marshal_price_lines(&explicit.lines)?;
        return Ok((Some(explicit.cost), Some(lines)));
    }
    if !priced.complete {
        return Ok((None, None));
    }
    if committed {
        let scaled = scale_price_lines(&priced.lines, "0")?;
        return Ok((Some(Cost::zero()), Some(marshal_price_lines(&scaled)?)));
    }
    if inputs.rate_card_revision_id.is_none() {
        let scaled = scale_price_lines(&priced.lines, "1")?;
        return Ok((
            Some(priced.cost.clone()),
            Some(marshal_price_lines(&scaled)?),
        ));
    }
    let Some(ref markup) = inputs.rate_card_markup else {
        return Ok((None, None));
    };
    let Some(marked_up) = apply_markup(&priced.cost, markup) else {
        return Ok((None, None));
    };
    let scaled = scale_price_lines(&priced.lines, markup)?;
    Ok((Some(marked_up), Some(marshal_price_lines(&scaled)?)))
}

fn marshal_price_lines(lines: &[PriceLine]) -> Result<Vec<u8>, String> {
    serde_json::to_vec(lines).map_err(|err| format!("marshal price lines: {err}"))
}
