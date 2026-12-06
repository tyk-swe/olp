use std::collections::BTreeMap;

use chrono::{DateTime, SubsecRound, Utc};
use olp_usage::ingest::{PersistOutcome, Persisted, persist_event_tx};
use olp_usage::{AccountingEvent, Event};
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Row, Transaction};
use uuid::Uuid;

use crate::retained::ResourceError;
use crate::retained::observation::{
    RetainedEvidenceLine, normalize_retained_lines, retained_component,
};
use crate::retained::settlement::{EvidenceSubmission, validate_evidence_submission};
use crate::util::{UUID_NAMESPACE_OID, same_json, uuid_v5};

struct LockedSettlement {
    templates: BTreeMap<String, Event>,
    operation: String,
    previous_state: String,
    memory_tier: String,
    terminated: bool,
    terminal_at: Option<DateTime<Utc>>,
    started: DateTime<Utc>,
    stored_claim: Option<Uuid>,
    lease_active: bool,
}

#[derive(Deserialize)]
struct CoverageMeta {
    #[serde(default)]
    created_at: String,
    #[serde(default)]
    create_time: String,
    #[serde(default)]
    finished_at: String,
    #[serde(default)]
    expires_at: String,
    #[serde(default)]
    native_status: String,
    #[serde(default)]
    memory_tier: String,
    #[serde(default)]
    authorized_models: Option<Vec<String>>,
}

pub(crate) async fn apply_evidence_inner_tx(
    tx: &mut Transaction<'_, Postgres>,
    sub: &EvidenceSubmission,
) -> Result<Persisted, ResourceError> {
    validate_evidence_submission(sub)?;
    let row = lock_settlement_row(tx, sub.resource_id).await?;
    if let Some(claim) = sub.claim
        && (row.stored_claim != Some(claim) || !row.lease_active)
    {
        return Err(ResourceError::SubmissionConflict);
    }
    let pending_mutation = if row.operation == "context_cache" {
        let pending: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.retained_mutations \
             WHERE resource_id=$1 AND state IN ('dispatched','submission_unknown'))",
        )
        .bind(sub.resource_id)
        .fetch_one(&mut **tx)
        .await?;
        if pending && sub.provenance == "provider_verified" && !sub.observation.lines.is_empty() {
            return Err(ResourceError::EvidenceConflict);
        }
        pending
    } else {
        false
    };
    let component = retained_component(&row.operation);
    let normalized = normalize_retained_lines(
        &sub.observation.lines,
        component,
        &row.memory_tier,
        &row.templates,
    )?;
    let mut normalized_sub = sub.clone();
    normalized_sub.observation.lines = normalized;
    let persisted =
        persist_retained_evidence_tx(tx, &normalized_sub, &row.previous_state, &row.templates)
            .await?;

    let terminated = row.terminated || normalized_sub.observation.remote_terminated;
    let terminal_at = if normalized_sub.observation.remote_terminated {
        row.terminal_at
            .or_else(|| Some(normalized_sub.observation.observed_at.trunc_subsecs(6)))
    } else {
        row.terminal_at
    };
    let mut closed = false;
    if terminated
        && let Some(term_at) = terminal_at
        && !(pending_mutation && normalized_sub.provenance == "provider_verified")
    {
        let complete: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.retained_usage_evidence \
             WHERE resource_id=$1 AND document @> '{\"coverage_complete\":true}'::jsonb)",
        )
        .bind(sub.resource_id)
        .fetch_one(&mut **tx)
        .await?;
        if complete {
            closed = retained_coverage_complete(
                tx,
                sub.resource_id,
                &row.templates,
                row.started,
                term_at,
            )
            .await?;
        }
    }
    let state = if closed || row.previous_state == "closed" {
        "closed"
    } else {
        "evidence_missing"
    };
    sqlx::query(
        "UPDATE olp.retained_settlements \
         SET remote_terminated=$2, terminal_at=$3, state=$4, updated_at=now(), last_error=NULL \
         WHERE resource_id=$1",
    )
    .bind(sub.resource_id)
    .bind(terminated)
    .bind(terminal_at)
    .bind(state)
    .execute(&mut **tx)
    .await?;
    Ok(persisted)
}

async fn lock_settlement_row(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<LockedSettlement, ResourceError> {
    let row = sqlx::query(
        "SELECT s.templates, s.remote_terminated, s.terminal_at, s.started_at, s.claim_id, \
                s.operation, r.metadata, s.state, COALESCE(s.lease_until>clock_timestamp(), false) \
         FROM olp.retained_settlements s JOIN olp.provider_resources r ON r.id=s.resource_id \
         WHERE s.resource_id=$1 FOR UPDATE OF s",
    )
    .bind(id)
    .fetch_optional(&mut **tx)
    .await?
    .ok_or(ResourceError::NotFound)?;
    let raw_templates: serde_json::Value = row.try_get(0)?;
    let templates: BTreeMap<String, Event> = serde_json::from_value(raw_templates)?;
    let pinned_meta: serde_json::Value = row.try_get(6)?;
    let memory_tier = pinned_meta
        .get("memory_tier")
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .to_owned();
    Ok(LockedSettlement {
        templates,
        terminated: row.try_get(1)?,
        terminal_at: row.try_get(2)?,
        started: row.try_get(3)?,
        stored_claim: row.try_get(4)?,
        operation: row.try_get(5)?,
        memory_tier,
        previous_state: row.try_get(7)?,
        lease_active: row.try_get(8)?,
    })
}

async fn persist_retained_evidence_tx(
    tx: &mut Transaction<'_, Postgres>,
    sub: &EvidenceSubmission,
    previous_state: &str,
    templates: &BTreeMap<String, Event>,
) -> Result<Persisted, ResourceError> {
    #[derive(Serialize)]
    struct StoredDoc<'a> {
        lines: &'a [RetainedEvidenceLine],
        remote_terminated: bool,
        coverage_complete: bool,
    }
    let doc_bytes = serde_json::to_vec(&StoredDoc {
        lines: &sub.observation.lines,
        remote_terminated: false,
        coverage_complete: sub.observation.coverage_complete,
    })?;
    let existing = sqlx::query(
        "SELECT digest, document FROM olp.retained_usage_evidence \
         WHERE resource_id=$1 AND idempotency_key=$2",
    )
    .bind(sub.resource_id)
    .bind(&sub.key)
    .fetch_optional(&mut **tx)
    .await?;
    if let Some(row) = existing {
        let prior_digest: String = row.try_get(0)?;
        let prior_doc: serde_json::Value = row.try_get(1)?;
        let prior_bytes = serde_json::to_vec(&prior_doc)?;
        if prior_digest != sub.digest || !same_json(&prior_bytes, &doc_bytes) {
            return Err(ResourceError::EvidenceConflict);
        }
        return Ok(Persisted {
            outcome: PersistOutcome::Duplicate,
            cost_snapshots: Vec::new(),
        });
    }
    let evidence_id = Uuid::now_v7();
    let doc_value: serde_json::Value = serde_json::from_slice(&doc_bytes)?;
    let verified_term = sub
        .observation
        .remote_terminated
        .then(|| sub.observation.observed_at.trunc_subsecs(6));
    sqlx::query(
        "INSERT INTO olp.retained_usage_evidence \
         (id,resource_id,idempotency_key,digest,provenance,actor,document,remote_termination_verified,verified_terminal_at) \
         VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,$9)",
    )
    .bind(evidence_id)
    .bind(sub.resource_id)
    .bind(&sub.key)
    .bind(&sub.digest)
    .bind(&sub.provenance)
    .bind(&sub.actor)
    .bind(&doc_value)
    .bind(sub.observation.remote_terminated)
    .bind(verified_term)
    .execute(&mut **tx)
    .await?;

    let mut result = Persisted {
        outcome: PersistOutcome::Duplicate,
        cost_snapshots: Vec::new(),
    };
    for line in &sub.observation.lines {
        let template = templates
            .get(&line.model)
            .ok_or(ResourceError::ContractUnavailable)?;
        if let Some(persisted) = persist_evidence_line_tx(
            tx,
            sub.resource_id,
            evidence_id,
            previous_state,
            template,
            line,
        )
        .await?
        {
            result = persisted;
        }
    }
    Ok(result)
}

async fn persist_evidence_line_tx(
    tx: &mut Transaction<'_, Postgres>,
    resource_id: Uuid,
    evidence_id: Uuid,
    previous_state: &str,
    template: &Event,
    line: &RetainedEvidenceLine,
) -> Result<Option<Persisted>, ResourceError> {
    let encoded_bytes = serde_json::to_vec(&line.usage)?;
    let rows = sqlx::query(
        "SELECT starts_at, ends_at, quantities FROM olp.retained_usage_coverage \
         WHERE resource_id=$1 AND component=$2 AND model=$3 AND memory_tier=$4 \
           AND starts_at<$6 AND ends_at>$5",
    )
    .bind(resource_id)
    .bind(&line.component)
    .bind(&line.model)
    .bind(&line.memory_tier)
    .bind(line.start)
    .bind(line.end)
    .fetch_all(&mut **tx)
    .await?;
    let mut duplicate = false;
    for row in rows {
        let start: DateTime<Utc> = row.try_get(0)?;
        let end: DateTime<Utc> = row.try_get(1)?;
        let quantities: serde_json::Value = row.try_get(2)?;
        let q_bytes = serde_json::to_vec(&quantities)?;
        if start != line.start || end != line.end || !same_json(&q_bytes, &encoded_bytes) {
            return Err(ResourceError::EvidenceConflict);
        }
        duplicate = true;
    }
    if duplicate {
        return Ok(None);
    }
    if previous_state == "closed" {
        return Err(ResourceError::EvidenceConflict);
    }
    let event = build_retained_usage_event(resource_id, template, line);
    let accepted = AccountingEvent::new(&event).map_err(|e| ResourceError::Usage(e.to_string()))?;
    let persisted = persist_event_tx(tx, &accepted, None, &[])
        .await
        .map_err(|e| ResourceError::Usage(e.to_string()))?;
    if persisted.outcome == PersistOutcome::RejectedOutsideReplayWindow {
        return Err(ResourceError::ContractUnavailable);
    }
    let quantities_val: serde_json::Value = serde_json::from_slice(&encoded_bytes)?;
    sqlx::query(
        "INSERT INTO olp.retained_usage_coverage \
         (resource_id,evidence_id,component,model,memory_tier,starts_at,ends_at,quantities,event_id) \
         VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::uuid)",
    )
    .bind(resource_id)
    .bind(evidence_id)
    .bind(&line.component)
    .bind(&line.model)
    .bind(&line.memory_tier)
    .bind(line.start)
    .bind(line.end)
    .bind(&quantities_val)
    .bind(&event.event_id)
    .execute(&mut **tx)
    .await?;
    Ok(Some(persisted))
}

fn build_retained_usage_event(
    resource_id: Uuid,
    template: &Event,
    line: &RetainedEvidenceLine,
) -> Event {
    let mut event = template.clone();
    let identity = format!(
        "{resource_id}:{}:{}:{}:{}:{}",
        line.component,
        line.model,
        line.memory_tier,
        line.start.to_rfc3339(),
        line.end.to_rfc3339()
    );
    let id = uuid_v5(UUID_NAMESPACE_OID, identity.as_bytes()).to_string();
    let now = Utc::now();
    event.event_id.clone_from(&id);
    event.request_id = id;
    event.observed_at = now;
    event.request_started_at = now;
    event.request_completed_at = now;
    event.http_outcome_pending = false;
    if let Some(attempt) = event.attempts.first_mut() {
        attempt.id =
            uuid_v5(UUID_NAMESPACE_OID, format!("{identity}:attempt").as_bytes()).to_string();
        attempt.completed_at = attempt.started_at;
        attempt.usage = Some(line.usage.clone());
    }
    event
}

async fn retained_coverage_complete(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    templates: &BTreeMap<String, Event>,
    start: DateTime<Utc>,
    end: DateTime<Utc>,
) -> Result<bool, ResourceError> {
    let row = sqlx::query(
        "SELECT s.operation, r.metadata FROM olp.retained_settlements s \
         JOIN olp.provider_resources r ON r.id=s.resource_id WHERE s.resource_id=$1",
    )
    .bind(id)
    .fetch_one(&mut **tx)
    .await?;
    let operation: String = row.try_get(0)?;
    let meta_val: serde_json::Value = row.try_get(1)?;
    let meta: CoverageMeta =
        serde_json::from_value(meta_val).map_err(|_| ResourceError::ContractUnavailable)?;
    if templates.is_empty() {
        return Ok(
            operation == "eval" && meta.authorized_models.as_ref().is_some_and(Vec::is_empty)
        );
    }
    let mut win_start = start;
    for raw in [&meta.created_at, &meta.create_time] {
        if !raw.is_empty() {
            win_start = DateTime::parse_from_rfc3339(raw)
                .map_err(|_| ResourceError::ContractUnavailable)?
                .with_timezone(&Utc)
                .trunc_subsecs(6);
        }
    }
    let win_end = resolve_coverage_end(tx, id, &operation, &meta, win_start, end).await?;
    let component = retained_component(&operation);
    if component.is_empty() {
        return Ok(false);
    }
    for model in templates.keys() {
        let rows = sqlx::query(
            "SELECT starts_at, ends_at FROM olp.retained_usage_coverage \
             WHERE resource_id=$1 AND component=$2 AND model=$3 AND memory_tier=$4 \
             ORDER BY starts_at, ends_at",
        )
        .bind(id)
        .bind(component)
        .bind(model)
        .bind(&meta.memory_tier)
        .fetch_all(&mut **tx)
        .await?;
        let mut cursor = win_start;
        for row in rows {
            let a: DateTime<Utc> = row.try_get(0)?;
            let b: DateTime<Utc> = row.try_get(1)?;
            if a > cursor {
                return Ok(false);
            }
            if b > cursor {
                cursor = b;
            }
        }
        if cursor < win_end {
            return Ok(false);
        }
    }
    Ok(true)
}

async fn resolve_coverage_end(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    operation: &str,
    meta: &CoverageMeta,
    start: DateTime<Utc>,
    fallback: DateTime<Utc>,
) -> Result<DateTime<Utc>, ResourceError> {
    match operation {
        "vector_store" if meta.native_status == "expired" && !meta.expires_at.is_empty() => {
            let exp = DateTime::parse_from_rfc3339(&meta.expires_at)
                .map_err(|_| ResourceError::ContractUnavailable)?
                .with_timezone(&Utc)
                .trunc_subsecs(6);
            if exp <= start {
                return Err(ResourceError::ContractUnavailable);
            }
            Ok(exp)
        }
        "fine_tuning" | "eval" => {
            if !meta.finished_at.is_empty() {
                let fin = DateTime::parse_from_rfc3339(&meta.finished_at)
                    .map_err(|_| ResourceError::ContractUnavailable)?
                    .with_timezone(&Utc)
                    .trunc_subsecs(6);
                return Ok(if fin > start { fin } else { fallback });
            }
            let max_end: Option<DateTime<Utc>> = sqlx::query_scalar(
                "SELECT max((line->>'end')::timestamptz) FROM olp.retained_usage_evidence e \
                 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(e.document->'lines')='array' THEN e.document->'lines' ELSE '[]'::jsonb END) line \
                 WHERE e.resource_id=$1 AND e.document @> '{\"coverage_complete\":true}'::jsonb",
            )
            .bind(id)
            .fetch_one(&mut **tx)
            .await?;
            Ok(max_end
                .filter(|&e| e > start && e <= fallback)
                .unwrap_or(fallback))
        }
        _ => Ok(fallback),
    }
}
