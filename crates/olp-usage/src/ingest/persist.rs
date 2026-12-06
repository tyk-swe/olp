use std::collections::BTreeMap;

use olp_domain::{attribution, ids};
use sqlx::{PgPool, Postgres, Row, Transaction};

use crate::event::lifecycle::AccountingEvent;
use crate::event::validate::{Validated, ValidatedAttempt};
use crate::event::{Event, EventError, FUTURE_SKEW_MINUTES, REPLAY_HORIZON_DAYS};
use crate::pricebook::select::PriceSelectError;

use super::facts::insert_fact;
pub use super::facts::{FactCharge, UnpricedCause, classify_unpriced, sum_fact_charges};
pub use super::http_completion::{complete_request_http_tx, report_consumer_activity};
use super::{
    AggregateEvent, CostDelta, CostSnapshot, LedgerSink, OwnerKind, PersistOutcome, Persisted,
};

const ADMIT_RECEIPT_SQL: &str = "INSERT INTO olp.request_metadata_event_receipts \
    (event_id, request_id, event_sha256, status, observed_at) \
    SELECT $1::uuid, $2::uuid, $3, 'pending', $4 \
    WHERE $4 >= now() - make_interval(days => $5) \
      AND $4 <= now() + make_interval(mins => $6) \
      AND NOT EXISTS (SELECT 1 FROM olp.attempt_usage_facts WHERE event_id = $1::uuid OR request_id = $2::uuid) \
    ON CONFLICT DO NOTHING RETURNING event_id::text";

const EXISTING_RECEIPT_SQL: &str = "SELECT \
    EXISTS (SELECT 1 FROM olp.request_metadata_event_receipts WHERE event_id = $1::uuid AND request_id = $2::uuid), \
    (SELECT event_sha256 FROM olp.request_metadata_event_receipts WHERE event_id = $1::uuid AND request_id = $2::uuid), \
    EXISTS (SELECT 1 FROM olp.attempt_usage_facts WHERE event_id = $1::uuid AND request_id = $2::uuid), \
    ($3 < now() - make_interval(days => $4) OR $3 > now() + make_interval(mins => $5))";

const REJECT_RECEIPT_SQL: &str = "INSERT INTO olp.request_metadata_event_receipts \
    (event_id, request_id, event_sha256, status, observed_at) \
    SELECT $1::uuid, $2::uuid, $3, 'rejected', $4 \
    WHERE NOT EXISTS (SELECT 1 FROM olp.attempt_usage_facts WHERE event_id = $1::uuid OR request_id = $2::uuid) \
    ON CONFLICT DO NOTHING RETURNING event_id::text";

const REJECTED_GAP_SQL: &str = "INSERT INTO olp.request_metadata_ingestion_gaps \
    (id, gateway_instance, event_count, reason, certainty, first_observed_at, last_observed_at) \
    VALUES ($1::uuid, 'request-metadata-consumer', 0, 'request_metadata_event_outside_replay_window', \
            'lower_bound', LEAST($2::timestamptz, now()), LEAST($2::timestamptz, now()))";

const RACE_RECEIPT_SQL: &str = "SELECT EXISTS ( \
    SELECT 1 FROM olp.request_metadata_event_receipts WHERE event_id = $1::uuid AND request_id = $2::uuid AND event_sha256 = $3 \
    UNION ALL \
    SELECT 1 FROM olp.attempt_usage_facts WHERE event_id = $1::uuid AND request_id = $2::uuid \
      AND NOT EXISTS (SELECT 1 FROM olp.request_metadata_event_receipts WHERE event_id = $1::uuid OR request_id = $2::uuid))";

const MARK_RECEIPT_PERSISTED_SQL: &str = "UPDATE olp.request_metadata_event_receipts \
    SET status = 'fact_persisted' WHERE event_id = $1::uuid AND request_id = $2::uuid AND status = 'pending'";

const INSERT_REQUEST_SQL: &str = "INSERT INTO olp.requests \
    (id, runtime_generation_id, api_key_id, budget_group_id, route_slug, operation, surface, \
     started_at, completed_at, status_code, error_class, total_latency_ms, first_byte_ms, \
     attempt_count, created_at, attribution, origin, parent_request_id, end_user_digest, \
     budget_boundary, payload_captured, guardrail_decisions, evaluator_guardrail_id, \
     cache_result, cache_lookup_reason, trace_id) \
    VALUES ($1::uuid, $2::uuid, NULLIF($3, '')::uuid, $14::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, \
            COALESCE($8, now()), $15::jsonb, $16, $17::uuid, $18, $19, $20, $21::jsonb, $22::uuid, \
            NULLIF($23, ''), NULLIF($24, ''), decode(NULLIF($25, ''), 'hex')) \
    ON CONFLICT (id, started_at) DO NOTHING";

const INSERT_ATTEMPT_SQL: &str = "INSERT INTO olp.attempts \
    (id, request_id, request_started_at, ordinal, provider_id, upstream_model, \
     started_at, completed_at, status_code, error_class, committed, latency_ms, \
     first_byte_ms, routing, guardrail_decisions, provider_request_id) \
    VALUES ($1::uuid, $2::uuid, $3, $4, $5::uuid, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, $15::jsonb, NULLIF($16, '')) \
    ON CONFLICT (request_id, ordinal) DO NOTHING";

const INSERT_ANCHOR_SQL: &str = "INSERT INTO olp.usage_request_anchors (request_id, request_started_at) \
    VALUES ($1::uuid, $2) ON CONFLICT DO NOTHING";

const RECOMPUTE_MARKERS_SQL: &str = "WITH marked AS ( \
        SELECT attempt_id, \
               row_number() OVER (PARTITION BY request_id ORDER BY attempt_ordinal) = 1 AS request_marker, \
               row_number() OVER (PARTITION BY request_id, provider_id ORDER BY attempt_ordinal) = 1 AS provider_marker, \
               row_number() OVER (PARTITION BY request_id, upstream_model ORDER BY attempt_ordinal) = 1 AS model_marker, \
               row_number() OVER (PARTITION BY request_id, provider_id, upstream_model ORDER BY attempt_ordinal) = 1 AS target_marker, \
               bool_or(charge_status <> 'not_billable' AND unpriced) OVER (PARTITION BY request_id) AS request_unpriced, \
               bool_or(charge_status <> 'not_billable' AND unpriced) OVER (PARTITION BY request_id, provider_id) AS provider_unpriced, \
               bool_or(charge_status <> 'not_billable' AND unpriced) OVER (PARTITION BY request_id, upstream_model) AS model_unpriced, \
               bool_or(charge_status <> 'not_billable' AND unpriced) OVER (PARTITION BY request_id, provider_id, upstream_model) AS target_unpriced, \
               bool_or(charge_status <> 'not_billable' AND NOT usage_complete) OVER (PARTITION BY request_id) AS request_incomplete, \
               bool_or(charge_status <> 'not_billable' AND NOT usage_complete) OVER (PARTITION BY request_id, provider_id) AS provider_incomplete, \
               bool_or(charge_status <> 'not_billable' AND NOT usage_complete) OVER (PARTITION BY request_id, upstream_model) AS model_incomplete, \
               bool_or(charge_status <> 'not_billable' AND NOT usage_complete) OVER (PARTITION BY request_id, provider_id, upstream_model) AS target_incomplete \
          FROM olp.attempt_usage_facts WHERE request_id = $1::uuid) \
    UPDATE olp.attempt_usage_facts fact SET \
        request_counted = marked.request_marker, provider_request_counted = marked.provider_marker, \
        model_request_counted = marked.model_marker, target_request_counted = marked.target_marker, \
        request_unpriced_counted = marked.request_marker AND marked.request_unpriced, \
        provider_unpriced_counted = marked.provider_marker AND marked.provider_unpriced, \
        model_unpriced_counted = marked.model_marker AND marked.model_unpriced, \
        target_unpriced_counted = marked.target_marker AND marked.target_unpriced, \
        request_incomplete_counted = marked.request_marker AND marked.request_incomplete, \
        provider_incomplete_counted = marked.provider_marker AND marked.provider_incomplete, \
        model_incomplete_counted = marked.model_marker AND marked.model_incomplete, \
        target_incomplete_counted = marked.target_marker AND marked.target_incomplete \
      FROM marked WHERE fact.attempt_id = marked.attempt_id";

#[derive(Debug, thiserror::Error)]
pub enum PersistError {
    #[error("{0}")]
    InvalidEvent(#[from] EventError),
    #[error("persist database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("pricing error: {0}")]
    Pricing(#[from] PriceSelectError),
    #[error("ledger sink error: {0}")]
    Ledger(String),
    #[error("worker checkpoint error: {0}")]
    Worker(#[from] olp_platform::worker::WorkerError),
}

enum ReceiptAdmission {
    Acquired,
    Duplicate,
    Rejected,
}

pub async fn persist_event(
    pool: &PgPool,
    accepted: &AccountingEvent,
    ledger: Option<&dyn LedgerSink>,
) -> Result<Persisted, PersistError> {
    let mut tx = pool.begin().await?;
    let result = persist_event_tx(&mut tx, accepted, ledger, &[]).await?;
    tx.commit().await?;
    Ok(result)
}

pub async fn persist_event_tx(
    tx: &mut Transaction<'_, Postgres>,
    accepted: &AccountingEvent,
    ledger: Option<&dyn LedgerSink>,
    supply_owners: &[String],
) -> Result<Persisted, PersistError> {
    let ev = accepted.event();
    let validated = accepted.validated();
    match admit_receipt(tx, ev, accepted.digest()).await? {
        ReceiptAdmission::Duplicate => {
            return Ok(Persisted {
                outcome: PersistOutcome::Duplicate,
                cost_snapshots: Vec::new(),
            });
        }
        ReceiptAdmission::Rejected => {
            return Ok(Persisted {
                outcome: PersistOutcome::RejectedOutsideReplayWindow,
                cost_snapshots: Vec::new(),
            });
        }
        ReceiptAdmission::Acquired => {}
    }

    insert_request_rows(tx, ev, validated).await?;
    if !validated.has_attempts {
        let zero = CostDelta {
            observed_at: ev.observed_at,
            cost: "0".to_owned(),
            unpriced: 0,
            charge: "0".to_owned(),
            uncharged: 0,
        };
        let snapshots = apply_identity_delta(tx, ev, &zero, ledger).await?;
        mark_receipt_persisted(tx, ev).await?;
        return Ok(Persisted {
            outcome: PersistOutcome::Persisted,
            cost_snapshots: snapshots,
        });
    }

    sqlx::query(INSERT_ANCHOR_SQL)
        .bind(&ev.request_id)
        .bind(ev.request_started_at)
        .execute(&mut **tx)
        .await?;

    let mut supply: BTreeMap<String, CostSnapshot> = BTreeMap::new();
    let mut charges = Vec::with_capacity(validated.attempts.len());
    let single_attempt = validated.attempts.len() == 1;
    for attempt in &validated.attempts {
        let charge = insert_fact(tx, ev, attempt, single_attempt).await?;
        charge_supply(tx, ev, attempt, &charge, &mut supply, supply_owners, ledger).await?;
        charges.push(charge);
    }
    let delta = sum_fact_charges(ev.observed_at, &charges).map_err(PersistError::Ledger)?;
    let mut snapshots = apply_computed_cost_delta(tx, ev, charges.len(), &delta, ledger).await?;
    snapshots.extend(supply.into_values());
    if !single_attempt {
        sqlx::query(RECOMPUTE_MARKERS_SQL)
            .bind(&ev.request_id)
            .execute(&mut **tx)
            .await?;
    }
    mark_receipt_persisted(tx, ev).await?;
    Ok(Persisted {
        outcome: PersistOutcome::Persisted,
        cost_snapshots: snapshots,
    })
}

async fn admit_receipt(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    digest: &[u8; 32],
) -> Result<ReceiptAdmission, PersistError> {
    let claimed: Option<String> = sqlx::query_scalar(ADMIT_RECEIPT_SQL)
        .bind(&ev.event_id)
        .bind(&ev.request_id)
        .bind(digest.as_slice())
        .bind(ev.observed_at)
        .bind(i32::try_from(REPLAY_HORIZON_DAYS).unwrap_or(7))
        .bind(i32::try_from(FUTURE_SKEW_MINUTES).unwrap_or(5))
        .fetch_optional(&mut **tx)
        .await?;
    if claimed.is_some() {
        return Ok(ReceiptAdmission::Acquired);
    }
    let row = sqlx::query(EXISTING_RECEIPT_SQL)
        .bind(&ev.event_id)
        .bind(&ev.request_id)
        .bind(ev.observed_at)
        .bind(i32::try_from(REPLAY_HORIZON_DAYS).unwrap_or(7))
        .bind(i32::try_from(FUTURE_SKEW_MINUTES).unwrap_or(5))
        .fetch_one(&mut **tx)
        .await?;
    let receipt_exists: bool = row.try_get(0)?;
    let stored_digest: Option<Vec<u8>> = row.try_get(1)?;
    let fact_exists: bool = row.try_get(2)?;
    let outside_window: bool = row.try_get(3)?;
    let exact = receipt_exists && stored_digest.as_deref() == Some(digest.as_slice());
    if exact || (!receipt_exists && fact_exists) {
        return Ok(ReceiptAdmission::Duplicate);
    }
    if receipt_exists || !outside_window {
        return Err(
            EventError::Invalid("event conflicts with an accounted request".to_owned()).into(),
        );
    }
    let rejected: Option<String> = sqlx::query_scalar(REJECT_RECEIPT_SQL)
        .bind(&ev.event_id)
        .bind(&ev.request_id)
        .bind(digest.as_slice())
        .bind(ev.observed_at)
        .fetch_optional(&mut **tx)
        .await?;
    if rejected.is_some() {
        sqlx::query(REJECTED_GAP_SQL)
            .bind(ids::new_uuid_v7())
            .bind(ev.observed_at)
            .execute(&mut **tx)
            .await?;
        return Ok(ReceiptAdmission::Rejected);
    }
    let settled: bool = sqlx::query_scalar(RACE_RECEIPT_SQL)
        .bind(&ev.event_id)
        .bind(&ev.request_id)
        .bind(digest.as_slice())
        .fetch_one(&mut **tx)
        .await?;
    if settled {
        Ok(ReceiptAdmission::Duplicate)
    } else {
        Err(
            EventError::Invalid("expired event conflicts with an accounted request".to_owned())
                .into(),
        )
    }
}

async fn mark_receipt_persisted(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
) -> Result<(), sqlx::Error> {
    sqlx::query(MARK_RECEIPT_PERSISTED_SQL)
        .bind(&ev.event_id)
        .bind(&ev.request_id)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

async fn insert_request_rows(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    validated: &Validated,
) -> Result<(), PersistError> {
    let completed_at = (!ev.http_outcome_pending).then_some(ev.request_completed_at);
    let latency = (!ev.http_outcome_pending).then_some(validated.latency_ms);
    let attr_json = String::from_utf8(attribution::to_json(&ev.attribution))
        .unwrap_or_else(|_| "{}".to_owned());
    let guardrails_json =
        serde_json::to_string(&ev.guardrail_decisions).unwrap_or_else(|_| "[]".to_owned());
    let lookup_reason = ev
        .cache_lookup_reason
        .map_or("", crate::event::CacheLookupReason::as_str);
    sqlx::query(INSERT_REQUEST_SQL)
        .bind(&ev.request_id)
        .bind(&ev.runtime_generation_id)
        .bind(&ev.api_key_id)
        .bind(&ev.route_slug)
        .bind(&ev.operation)
        .bind(&ev.surface)
        .bind(ev.request_started_at)
        .bind(completed_at)
        .bind(validated.status_code)
        .bind(&ev.error_class)
        .bind(latency)
        .bind(validated.first_byte_ms)
        .bind(validated.attempt_count)
        .bind(&ev.budget_group_id)
        .bind(attr_json)
        .bind(ev.origin.as_str())
        .bind(&ev.parent_request_id)
        .bind(&ev.end_user_digest)
        .bind(&ev.budget_boundary)
        .bind(ev.payload_captured)
        .bind(guardrails_json)
        .bind(&ev.evaluator_guardrail_id)
        .bind(&ev.cache_result)
        .bind(lookup_reason)
        .bind(&ev.trace_id)
        .execute(&mut **tx)
        .await?;

    for attempt in &validated.attempts {
        let is_pending_final =
            ev.http_outcome_pending && attempt.ordinal == validated.attempt_count;
        let att_completed = (!is_pending_final).then_some(attempt.attempt.completed_at);
        let att_latency = (!is_pending_final).then_some(attempt.latency_ms);
        let routing_json = attempt
            .attempt
            .routing
            .as_ref()
            .and_then(|r| serde_json::to_string(r).ok());
        let att_guardrails = serde_json::to_string(&attempt.attempt.guardrail_decisions)
            .unwrap_or_else(|_| "[]".to_owned());
        sqlx::query(INSERT_ATTEMPT_SQL)
            .bind(&attempt.attempt.id)
            .bind(&ev.request_id)
            .bind(ev.request_started_at)
            .bind(attempt.ordinal)
            .bind(&attempt.attempt.provider_id)
            .bind(&attempt.attempt.upstream_model)
            .bind(attempt.attempt.started_at)
            .bind(att_completed)
            .bind(attempt.status_code)
            .bind(&attempt.attempt.error_class)
            .bind(attempt.attempt.committed)
            .bind(att_latency)
            .bind(attempt.first_byte_ms)
            .bind(routing_json)
            .bind(att_guardrails)
            .bind(&attempt.attempt.provider_request_id)
            .execute(&mut **tx)
            .await?;
    }
    Ok(())
}

async fn charge_supply(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    attempt: &ValidatedAttempt,
    charge: &FactCharge,
    balances: &mut BTreeMap<String, CostSnapshot>,
    recorded_owners: &[String],
    ledger: Option<&dyn LedgerSink>,
) -> Result<(), PersistError> {
    let Some(sink) = ledger else {
        return Ok(());
    };
    if (!charge.billable || attempt.attempt.routing.is_none()) && recorded_owners.is_empty() {
        return Ok(());
    }
    let mut owners = recorded_owners.to_vec();
    if let Some(ref routing) = attempt.attempt.routing {
        owners.extend(routing.budgets.iter().cloned());
    }
    owners.sort();
    owners.dedup();
    let delta = CostDelta {
        observed_at: ev.observed_at,
        cost: charge.cost.clone().unwrap_or_else(|| "0".to_owned()),
        unpriced: i64::from(charge.unpriced),
        charge: "0".to_owned(),
        uncharged: 0,
    };
    for owner in owners {
        let snaps = sink
            .add_delta(tx, OwnerKind::Supply, &owner, &delta)
            .await
            .map_err(PersistError::Ledger)?;
        for mut snap in snaps {
            snap.request_id.clone_from(&ev.request_id);
            balances.insert(owner.clone(), snap);
        }
    }
    Ok(())
}

async fn apply_identity_delta(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    delta: &CostDelta,
    ledger: Option<&dyn LedgerSink>,
) -> Result<Vec<CostSnapshot>, PersistError> {
    let Some(sink) = ledger else {
        return Ok(Vec::new());
    };
    let mut out = Vec::new();
    if !ev.end_user_digest.is_empty() && !ev.api_key_id.is_empty() {
        let snaps = sink
            .add_end_user_delta(tx, &ev.api_key_id, &ev.end_user_digest, delta)
            .await
            .map_err(PersistError::Ledger)?;
        out.extend(snaps.into_iter().map(|mut s| {
            s.request_id.clone_from(&ev.request_id);
            s
        }));
    }
    let agg_event = AggregateEvent {
        event_id: ev.event_id.clone(),
        attempt_id: None,
        key_id: ev.api_key_id.clone(),
        provider_id: ev.provider_id.clone(),
        route: ev.route_slug.clone(),
        labels: ev.attribution.clone(),
        at: ev.observed_at,
    };
    let agg_snaps = sink
        .add_aggregate_deltas(tx, &agg_event)
        .await
        .map_err(PersistError::Ledger)?;
    out.extend(agg_snaps.into_iter().map(|mut s| {
        s.request_id.clone_from(&ev.request_id);
        s
    }));
    Ok(out)
}

async fn apply_computed_cost_delta(
    tx: &mut Transaction<'_, Postgres>,
    ev: &Event,
    fact_count: usize,
    delta: &CostDelta,
    ledger: Option<&dyn LedgerSink>,
) -> Result<Vec<CostSnapshot>, PersistError> {
    let mut out = apply_identity_delta(tx, ev, delta, ledger).await?;
    let Some(sink) = ledger else {
        return Ok(out);
    };
    if fact_count == 0 || ev.api_key_id.is_empty() {
        return Ok(out);
    }
    let key_snaps = sink
        .add_delta(tx, OwnerKind::Key, &ev.api_key_id, delta)
        .await
        .map_err(PersistError::Ledger)?;
    out.extend(key_snaps.into_iter().map(|mut s| {
        s.request_id.clone_from(&ev.request_id);
        s
    }));
    if !ev.agent_principal_id.is_empty() {
        let agent_snaps = sink
            .add_delta(tx, OwnerKind::Key, &ev.agent_principal_id, delta)
            .await
            .map_err(PersistError::Ledger)?;
        out.extend(agent_snaps.into_iter().map(|mut s| {
            s.request_id.clone_from(&ev.request_id);
            s
        }));
    }
    if let Some(ref group_id) = ev.budget_group_id {
        let group_snaps = sink
            .add_delta(tx, OwnerKind::Group, group_id, delta)
            .await
            .map_err(PersistError::Ledger)?;
        out.extend(group_snaps.into_iter().map(|mut s| {
            s.request_id.clone_from(&ev.request_id);
            s
        }));
    }
    Ok(out)
}
