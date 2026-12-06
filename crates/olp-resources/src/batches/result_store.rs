use chrono::{DateTime, Utc};
use olp_usage::ingest::{CostSnapshot, persist_event_tx};
use olp_usage::{AccountingEvent, AttemptUsage, UsageEvidence, decode};
use sqlx::{Postgres, Row, Transaction, postgres::PgRow};

use crate::batches::{
    BatchAdapter, BatchBinding, BatchCursor, BatchError, BatchIntent, BatchResult, BatchSettlement,
    BatchState, BatchSubmission, BatchSurface, Closing, ResultKind, build_result_event,
    evidence_digest, parse_line_operation,
};

const COMPETING_STATES: &[&str] = &["submitting", "submission_unknown", "conflict", "uncertain"];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum RecordOutcome {
    New,
    Duplicate,
    Conflict,
}

pub(crate) async fn lock_submission_source_tx(
    tx: &mut Transaction<'_, Postgres>,
    intent: &BatchIntent,
) -> Result<(), BatchError> {
    let source = intent.submission.source();
    if source.is_empty() {
        return Ok(());
    }
    let key = serde_json::to_string(&(
        "batch-source",
        &intent.binding.provider_id,
        &intent.binding.slot_id,
        &intent.binding.credential_id,
        source,
    ))?;
    sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1, 0))")
        .bind(&key)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub(crate) async fn competing_submission_tx(
    tx: &mut Transaction<'_, Postgres>,
    settlement: &BatchSettlement,
    upstream_id: &str,
) -> Result<bool, BatchError> {
    let source = settlement.intent.submission.source();
    if source.is_empty() {
        return Ok(false);
    }
    let competing: Vec<String> = COMPETING_STATES.iter().map(|s| (*s).to_owned()).collect();
    let exists: bool = sqlx::query_scalar(
        "SELECT EXISTS( \
             SELECT 1 FROM olp.batch_settlements \
             WHERE provider_id=$1::uuid AND slot_id=$2::uuid \
               AND credential_id IS NOT DISTINCT FROM $3::uuid AND resource_id<>$4 \
               AND upstream_id IS NULL AND state=ANY($7::text[]) AND submission_source=$5 \
         ) OR EXISTS( \
             SELECT 1 FROM olp.batch_settlements \
             WHERE provider_id=$1::uuid AND slot_id=$2::uuid \
               AND credential_id IS NOT DISTINCT FROM $3::uuid AND resource_id<>$4 \
               AND upstream_id=$6 \
         )",
    )
    .bind(&settlement.intent.binding.provider_id)
    .bind(&settlement.intent.binding.slot_id)
    .bind(settlement.intent.binding.credential_id.as_deref())
    .bind(settlement.intent.resource_id)
    .bind(source)
    .bind(upstream_id)
    .bind(&competing)
    .fetch_one(&mut **tx)
    .await?;
    Ok(exists)
}

pub(crate) async fn record_result_tx(
    tx: &mut Transaction<'_, Postgres>,
    settlement: &BatchSettlement,
    digest: &[u8],
    result: &BatchResult,
    now: DateTime<Utc>,
) -> Result<(RecordOutcome, Vec<CostSnapshot>), BatchError> {
    let evidence = evidence_digest(&result.evidence);
    let existing: Option<Vec<u8>> = sqlx::query_scalar(
        "SELECT evidence_digest FROM olp.batch_settlement_results \
         WHERE resource_id=$1 AND custom_id_digest=$2 AND result_kind=$3 FOR UPDATE",
    )
    .bind(settlement.intent.resource_id)
    .bind(digest)
    .bind(result.kind.as_str())
    .fetch_optional(&mut **tx)
    .await?;
    if let Some(prev) = existing {
        return Ok(if prev.as_slice() == evidence.as_slice() {
            (RecordOutcome::Duplicate, Vec::new())
        } else {
            (RecordOutcome::Conflict, Vec::new())
        });
    }
    if result.kind != ResultKind::Gap {
        let other: Option<String> = sqlx::query_scalar(
            "SELECT result_kind FROM olp.batch_settlement_results \
             WHERE resource_id=$1 AND custom_id_digest=$2 ORDER BY result_kind LIMIT 1 FOR UPDATE",
        )
        .bind(settlement.intent.resource_id)
        .bind(digest)
        .fetch_optional(&mut **tx)
        .await?;
        if other.is_some() {
            return Ok((RecordOutcome::Conflict, Vec::new()));
        }
    }
    let event = build_result_event(
        &settlement.intent.template,
        settlement.intent.resource_id,
        digest,
        result,
        now,
    )?;
    let res = sqlx::query(
        "INSERT INTO olp.batch_settlement_results \
         (resource_id,custom_id_digest,result_kind,event_id,evidence_digest) \
         VALUES($1,$2,$3,$4::uuid,$5) ON CONFLICT DO NOTHING",
    )
    .bind(settlement.intent.resource_id)
    .bind(digest)
    .bind(result.kind.as_str())
    .bind(&event.event_id)
    .bind(evidence.as_slice())
    .execute(&mut **tx)
    .await?;
    if res.rows_affected() == 0 {
        return Ok((RecordOutcome::Duplicate, Vec::new()));
    }
    let accepted = AccountingEvent::new(&event).map_err(|e| BatchError::Usage(e.to_string()))?;
    let persisted = persist_event_tx(tx, &accepted, None, &[])
        .await
        .map_err(|e| BatchError::Usage(e.to_string()))?;
    Ok((RecordOutcome::New, persisted.cost_snapshots))
}

pub(crate) async fn record_gap_tx(
    tx: &mut Transaction<'_, Postgres>,
    settlement: &BatchSettlement,
    closing: &Closing,
    now: DateTime<Utc>,
) -> Result<(Vec<CostSnapshot>, i64), BatchError> {
    if closing.decision.gap <= 0 {
        return Ok((Vec::new(), 0));
    }
    let gap = BatchResult {
        custom_id: "*".to_owned(),
        kind: ResultKind::Gap,
        status_code: None,
        usage: AttemptUsage {
            evidence: UsageEvidence::UnobservedUncertain,
            ..AttemptUsage::default()
        },
        error_class: "billing_uncertain".to_owned(),
        evidence: format!("batch-gap:{}", closing.decision.gap).into_bytes(),
    };
    let (outcome, snaps) = record_result_tx(tx, settlement, &closing.gap_digest, &gap, now).await?;
    match outcome {
        RecordOutcome::Conflict => Err(BatchError::ResultConflict),
        RecordOutcome::Duplicate => Ok((Vec::new(), 0)),
        RecordOutcome::New => Ok((snaps, closing.decision.gap)),
    }
}

pub(crate) fn scan_settlement(row: &PgRow) -> Result<BatchSettlement, BatchError> {
    let adapter_str: String = row.try_get(2)?;
    let surface_str: String = row.try_get(12)?;
    let line_op_str: String = row.try_get(14)?;
    let template_raw: String = row.try_get(15)?;
    let state_str: String = row.try_get(16)?;
    let cursor_val: serde_json::Value = row.try_get(18)?;
    let submission_val: Option<serde_json::Value> = row.try_get(19)?;

    let adapter = BatchAdapter::parse(&adapter_str)
        .ok_or_else(|| BatchError::Invalid(format!("unknown batch adapter {adapter_str}")))?;
    let surface = BatchSurface::parse(&surface_str)
        .ok_or_else(|| BatchError::Invalid(format!("unknown batch surface {surface_str}")))?;
    let line_operation = parse_line_operation(&line_op_str)
        .ok_or_else(|| BatchError::Invalid(format!("unknown line operation {line_op_str}")))?;
    let state = BatchState::parse(&state_str)
        .ok_or_else(|| BatchError::Invalid(format!("unknown batch state {state_str}")))?;
    let template = decode(template_raw.as_bytes()).map_err(|e| BatchError::Usage(e.to_string()))?;
    let cursor: BatchCursor = serde_json::from_value(cursor_val)?;
    let submission = match submission_val {
        Some(v) if !v.is_null() => serde_json::from_value(v)?,
        _ => BatchSubmission::Anthropic {},
    };

    Ok(BatchSettlement {
        intent: BatchIntent {
            resource_id: row.try_get(0)?,
            adapter,
            binding: BatchBinding {
                kind: row.try_get(1)?,
                api_key_id: row.try_get(3)?,
                route_slug: row.try_get(4)?,
                route_revision_id: row.try_get(5)?,
                provider_id: row.try_get(6)?,
                provider_revision_id: row.try_get(7)?,
                target_id: row.try_get(8)?,
                slot_id: row.try_get(9)?,
                credential_id: row.try_get(10)?,
            },
            surface,
            submission_digest: row.try_get(13)?,
            line_operation,
            template,
            expected_results: row.try_get(17)?,
            submission,
            creator_deadline: row.try_get(20)?,
            close_after: row.try_get(23)?,
        },
        upstream_id: row.try_get(11)?,
        state,
        cursor,
        claim_id: row.try_get(21)?,
        attempts: row.try_get(22)?,
        created_at: row.try_get(24)?,
    })
}
