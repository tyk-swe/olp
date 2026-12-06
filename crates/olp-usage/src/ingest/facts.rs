use chrono::{DateTime, Utc};
use olp_domain::attribution;
use rust_decimal::Decimal;
use sqlx::{Postgres, Transaction};

use crate::event::validate::ValidatedAttempt;
use crate::event::{Event, UsageEvidence};
use crate::pricebook::AttemptPricing;
use crate::pricebook::select::{price_attempt, price_baseline};
use crate::rates::eval::trim_decimal_string;

use super::CostDelta;
use super::persist::PersistError;

const CHARGE_NOT_BILLABLE: &str = "not_billable";
const CHARGE_BILLABLE: &str = "billable";
const CHARGE_BILLING_UNCERTAIN: &str = "billing_uncertain";

const INSERT_FACT_SQL: &str = "INSERT INTO olp.attempt_usage_facts \
    (attempt_id, event_id, request_id, request_started_at, attempt_ordinal, \
     api_key_id, budget_group_id, provider_id, route_slug, upstream_model, operation, surface, \
     observed_at, charge_status, usage_observed, usage_complete, input_tokens, \
     output_tokens, cached_input_tokens, cache_write_input_tokens, \
     cache_write_5m_input_tokens, cache_write_1h_input_tokens, \
     media_units, estimated_cost, unpriced, pricing_revision_id, currency, \
     request_counted, provider_request_counted, model_request_counted, target_request_counted, \
     request_unpriced_counted, provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted, \
     request_incomplete_counted, provider_incomplete_counted, model_incomplete_counted, target_incomplete_counted, \
     attribution, estimated_input_tokens, estimate_provenance, model_family, selector, baseline_cost, \
     end_user_digest, budget_exempt, audio_input_tokens, cached_audio_input_tokens, audio_output_tokens, \
     image_input_tokens, cached_image_input_tokens, image_output_tokens, tool_calls, batch, pricing_components, \
     commitment_weight, commitment_amount, commitment_period, discount_id, charge, rate_card_revision_id, \
     list_cost, contracted_cost, caller_credential, cost_lines, charge_lines, commitment_schedule_id, \
     commitment_bucket, training_tokens, storage_byte_seconds, cache_token_seconds, container_sessions, \
     invocation_count, agent_principal_id, delegation_pair_digest, member_principal_id, unpriced_cause, \
     response_cache, cache_avoided_cost, cache_budget_cost, cache_budget_charge) \
    VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, NULLIF($6, '')::uuid, $24::uuid, $7::uuid, $8, $9, $10, $11, $12, \
            $13, $14, $15, $16, $17, $18, $25, $26, $27, $19::numeric, $20::numeric, $21, $22::uuid, $23, \
            $67, $67, $67, $67, $68, $68, $68, $68, $69, $69, $69, $69, $28::jsonb, \
            $29, $30, $31, $32, $33::numeric, $34, $35, $36, $37, $38, $39, $40, $41, $42::jsonb, $43, $44::text[], \
            $45::numeric, $46::numeric, $47, $48::uuid, $49::numeric, $50::uuid, \
            $51::numeric, $52::numeric, $53, $54::jsonb, $55::jsonb, $56::uuid, $57::timestamptz, $58, \
            $59::text::numeric, $60::text::numeric, $61::jsonb, $62, NULLIF($63, '')::uuid, NULLIF($64, ''), \
            NULLIF($65, '')::uuid, NULLIF($66, ''), $70, $71::numeric, $72::numeric, $73::numeric) \
    ON CONFLICT (request_id, attempt_ordinal) DO NOTHING";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum UnpricedCause {
    CostKnown,
    IncompleteUsage,
    NoApplicablePrice,
    MissingPriceComponent,
}

impl UnpricedCause {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::CostKnown => "",
            Self::IncompleteUsage => "incomplete_usage",
            Self::NoApplicablePrice => "no_applicable_price",
            Self::MissingPriceComponent => "missing_price_component",
        }
    }
}

pub const fn classify_unpriced(
    charge_status: &str,
    evidence: UsageEvidence,
    pricing: &AttemptPricing,
) -> UnpricedCause {
    if matches!(charge_status.as_bytes(), b"not_billable") {
        UnpricedCause::CostKnown
    } else if !evidence.complete() {
        UnpricedCause::IncompleteUsage
    } else if pricing.complete {
        UnpricedCause::CostKnown
    } else if pricing.pricing_revision_id.is_none() {
        UnpricedCause::NoApplicablePrice
    } else {
        UnpricedCause::MissingPriceComponent
    }
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "FactCharge mirrors Go persistence factCharge accounting flags"
)]
#[derive(Debug, Clone)]
pub struct FactCharge {
    pub billable: bool,
    pub cost: Option<String>,
    pub charge: Option<String>,
    pub cache_budget_cost: String,
    pub cache_budget_charge: String,
    pub unpriced: bool,
    pub uncharged: bool,
    pub budget_exempt: bool,
}

pub fn sum_fact_charges(
    observed_at: DateTime<Utc>,
    charges: &[FactCharge],
) -> Result<CostDelta, String> {
    let mut cost_sum = Decimal::ZERO;
    let mut charge_sum = Decimal::ZERO;
    let mut unpriced = 0_i64;
    let mut uncharged = 0_i64;
    for c in charges {
        if c.budget_exempt {
            continue;
        }
        if let Some(ref cost) = c.cost
            && !cost.is_empty()
            && cost != "0"
        {
            cost_sum += cost
                .parse::<Decimal>()
                .map_err(|err| format!("invalid cost {cost}: {err}"))?;
        }
        if !c.cache_budget_cost.is_empty() && c.cache_budget_cost != "0" {
            cost_sum += c
                .cache_budget_cost
                .parse::<Decimal>()
                .map_err(|err| format!("invalid cache budget cost: {err}"))?;
        }
        if let Some(ref chg) = c.charge
            && !chg.is_empty()
            && chg != "0"
        {
            charge_sum += chg
                .parse::<Decimal>()
                .map_err(|err| format!("invalid charge {chg}: {err}"))?;
        }
        if !c.cache_budget_charge.is_empty() && c.cache_budget_charge != "0" {
            charge_sum += c
                .cache_budget_charge
                .parse::<Decimal>()
                .map_err(|err| format!("invalid cache budget charge: {err}"))?;
        }
        if c.billable && c.unpriced {
            unpriced += 1;
        }
        if c.billable && c.uncharged {
            uncharged += 1;
        }
    }
    Ok(CostDelta {
        observed_at,
        cost: trim_decimal_string(cost_sum),
        unpriced,
        charge: trim_decimal_string(charge_sum),
        uncharged,
    })
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "PreparedFact holds SQL column booleans for olp.attempt_usage_facts"
)]
struct PreparedFact {
    status: &'static str,
    pricing: AttemptPricing,
    usage_complete: bool,
    cause: UnpricedCause,
    unpriced: bool,
    billable: bool,
    counted: bool,
    unpriced_counted: bool,
    incomplete_counted: bool,
    baseline_cost: Option<String>,
    tool_calls: String,
    containers: Option<String>,
    response_cache: bool,
    avoided_cost: String,
    cache_budget_cost: String,
    cache_budget_charge: String,
    budget_exempt: bool,
    caller_cred: bool,
    attr_json: String,
}

pub(super) async fn insert_fact(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    attempt: &ValidatedAttempt,
    single_attempt: bool,
) -> Result<FactCharge, PersistError> {
    let prepared = prepare_fact(tx, ev, attempt, single_attempt).await?;
    execute_fact_insert(tx, ev, attempt, &prepared).await?;
    Ok(FactCharge {
        billable: prepared.billable,
        cost: prepared.pricing.estimated_cost,
        charge: prepared.pricing.charge.clone(),
        cache_budget_cost: prepared.cache_budget_cost,
        cache_budget_charge: prepared.cache_budget_charge,
        unpriced: prepared.unpriced,
        uncharged: prepared.pricing.charge.is_none(),
        budget_exempt: prepared.budget_exempt,
    })
}

async fn prepare_fact(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    attempt: &ValidatedAttempt,
    single_attempt: bool,
) -> Result<PreparedFact, PersistError> {
    let u = &attempt.usage;
    let status = if u.evidence.uncertain() {
        CHARGE_BILLING_UNCERTAIN
    } else if u.evidence.observed() {
        CHARGE_BILLABLE
    } else {
        CHARGE_NOT_BILLABLE
    };
    let pricing = if status == CHARGE_NOT_BILLABLE {
        AttemptPricing {
            complete: true,
            ..AttemptPricing::default()
        }
    } else {
        price_attempt(tx, ev, attempt).await?
    };
    let usage_complete = status == CHARGE_NOT_BILLABLE || u.evidence.complete();
    let cause = classify_unpriced(status, u.evidence, &pricing);
    let unpriced = cause != UnpricedCause::CostKnown;
    let billable = status != CHARGE_NOT_BILLABLE;
    let routing = attempt.attempt.routing.as_ref();
    let baseline_cost = if routing.and_then(|r| r.baseline.as_ref()).is_some()
        && pricing.estimated_cost.is_some()
    {
        price_baseline(tx, ev, attempt).await?
    } else {
        None
    };
    let (response_cache, avoided_cost, cache_budget_cost, cache_budget_charge) =
        extract_cache_amounts(routing);
    Ok(PreparedFact {
        status,
        pricing,
        usage_complete,
        cause,
        unpriced,
        billable,
        counted: single_attempt,
        unpriced_counted: single_attempt && billable && unpriced,
        incomplete_counted: single_attempt && billable && !usage_complete,
        baseline_cost,
        tool_calls: serde_json::to_string(&u.quantities.tool_calls)
            .unwrap_or_else(|_| "{}".to_owned()),
        containers: (!u.quantities.container_sessions.is_empty())
            .then(|| serde_json::to_string(&u.quantities.container_sessions).ok())
            .flatten(),
        response_cache,
        avoided_cost,
        cache_budget_cost,
        cache_budget_charge,
        budget_exempt: routing.is_some_and(|r| r.budget_exempt),
        caller_cred: routing.is_some_and(|r| r.credential_source == "caller"),
        attr_json: String::from_utf8(attribution::to_json(&ev.attribution))
            .unwrap_or_else(|_| "{}".to_owned()),
    })
}

async fn execute_fact_insert(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    attempt: &ValidatedAttempt,
    f: &PreparedFact,
) -> Result<(), PersistError> {
    let q = bind_fact_core(sqlx::query(INSERT_FACT_SQL), ev, attempt, f);
    bind_fact_pricing(q, ev, attempt, f)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

fn bind_fact_core<'q>(
    query: sqlx::query::Query<'q, Postgres, sqlx::postgres::PgArguments>,
    ev: &'q Event,
    attempt: &'q ValidatedAttempt,
    f: &'q PreparedFact,
) -> sqlx::query::Query<'q, Postgres, sqlx::postgres::PgArguments> {
    let u = &attempt.usage;
    let selector = attempt
        .attempt
        .routing
        .as_ref()
        .and_then(|r| r.selector.as_deref());
    let est = attempt.attempt.input_estimate.as_ref();
    query
        .bind(&attempt.attempt.id)
        .bind(&ev.event_id)
        .bind(&ev.request_id)
        .bind(ev.request_started_at)
        .bind(attempt.ordinal)
        .bind(&ev.api_key_id)
        .bind(&attempt.attempt.provider_id)
        .bind(&ev.route_slug)
        .bind(&attempt.attempt.upstream_model)
        .bind(&ev.operation)
        .bind(&ev.surface)
        .bind(ev.observed_at)
        .bind(f.status)
        .bind(u.evidence.observed())
        .bind(f.usage_complete)
        .bind(u.quantities.input_tokens)
        .bind(u.quantities.output_tokens)
        .bind(u.quantities.cached_input_tokens)
        .bind(&u.quantities.media_units)
        .bind(&f.pricing.estimated_cost)
        .bind(f.unpriced)
        .bind(&f.pricing.pricing_revision_id)
        .bind(&f.pricing.currency)
        .bind(&ev.budget_group_id)
        .bind(u.quantities.cache_write_input_tokens)
        .bind(u.quantities.cache_write_5m_input_tokens)
        .bind(u.quantities.cache_write_1h_input_tokens)
        .bind(&f.attr_json)
        .bind(est.map(|e| e.tokens))
        .bind(est.map_or("", |e| e.provenance.as_str()))
        .bind(&attempt.attempt.model_family)
        .bind(selector)
        .bind(&f.baseline_cost)
        .bind(&ev.end_user_digest)
        .bind(f.budget_exempt)
        .bind(u.quantities.audio_input_tokens)
        .bind(u.quantities.cached_audio_input_tokens)
        .bind(u.quantities.audio_output_tokens)
        .bind(u.quantities.image_input_tokens)
        .bind(u.quantities.cached_image_input_tokens)
        .bind(u.quantities.image_output_tokens)
}

fn bind_fact_pricing<'q>(
    query: sqlx::query::Query<'q, Postgres, sqlx::postgres::PgArguments>,
    ev: &'q Event,
    attempt: &'q ValidatedAttempt,
    f: &'q PreparedFact,
) -> sqlx::query::Query<'q, Postgres, sqlx::postgres::PgArguments> {
    let u = &attempt.usage;
    let cost_lines = f
        .pricing
        .cost_lines
        .as_deref()
        .and_then(|b| std::str::from_utf8(b).ok());
    let charge_lines = f
        .pricing
        .charge_lines
        .as_deref()
        .and_then(|b| std::str::from_utf8(b).ok());
    query
        .bind(&f.tool_calls)
        .bind(u.quantities.batch)
        .bind(&f.pricing.components)
        .bind(&f.pricing.commitment_weight)
        .bind(&f.pricing.commitment_amount)
        .bind(&f.pricing.commitment_period)
        .bind(&f.pricing.discount_id)
        .bind(&f.pricing.charge)
        .bind(&f.pricing.rate_card_revision_id)
        .bind(&f.pricing.list_cost)
        .bind(&f.pricing.contracted_cost)
        .bind(f.caller_cred)
        .bind(cost_lines)
        .bind(charge_lines)
        .bind(&f.pricing.commitment_schedule_id)
        .bind(f.pricing.commitment_bucket)
        .bind(u.quantities.training_tokens)
        .bind(&u.quantities.storage_byte_seconds)
        .bind(&u.quantities.cache_token_seconds)
        .bind(&f.containers)
        .bind(u.quantities.invocation_count)
        .bind(&ev.agent_principal_id)
        .bind(&ev.delegation_pair_digest)
        .bind(&ev.member_principal_id)
        .bind(f.cause.as_str())
        .bind(f.counted)
        .bind(f.unpriced_counted)
        .bind(f.incomplete_counted)
        .bind(f.response_cache)
        .bind(&f.avoided_cost)
        .bind(&f.cache_budget_cost)
        .bind(&f.cache_budget_charge)
}

fn extract_cache_amounts(
    routing: Option<&crate::event::Routing>,
) -> (bool, String, String, String) {
    let Some(cache) = routing.and_then(|r| r.cache.as_ref()) else {
        return (false, "0".to_owned(), "0".to_owned(), "0".to_owned());
    };
    let avoided = if cache.avoided_cost.is_empty() {
        "0".to_owned()
    } else {
        cache.avoided_cost.clone()
    };
    let budget_cost = if cache.budget_cost.is_empty() {
        "0".to_owned()
    } else {
        cache.budget_cost.clone()
    };
    let budget_charge = if cache.budget_charge.is_empty() {
        "0".to_owned()
    } else {
        cache.budget_charge.clone()
    };
    (true, avoided, budget_cost, budget_charge)
}
