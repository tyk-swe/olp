use std::collections::{BTreeMap, HashSet};

use chrono::{DateTime, Utc};
use olp_platform::worker::{Outcome as WorkerOutcome, Reporter, Task as WorkerTask};
use olp_usage::ingest::Persisted;
use olp_usage::{Event, validate};
use sqlx::{PgPool, Postgres, Row, Transaction};
use uuid::Uuid;

use crate::retained::evidence::apply_evidence_inner_tx;
use crate::retained::observation::{RetainedObservation, retained_observation_digest};
use crate::retained::store::{ResourceStore, resource_cols, scan_resource};
use crate::retained::{Resource, ResourceError};
use crate::util::hex_decode;

#[derive(Debug, Clone)]
pub struct RetainedAccounting {
    pub operation: String,
    pub templates: BTreeMap<String, Event>,
    pub token_consuming: bool,
}

#[derive(Debug, Clone)]
pub struct EvidenceSubmission {
    pub resource_id: Uuid,
    pub key: String,
    pub digest: String,
    pub provenance: String,
    pub actor: String,
    pub observation: RetainedObservation,
    pub claim: Option<Uuid>,
}

#[derive(Debug, Clone)]
pub struct RetainedClaim {
    pub resource_id: Uuid,
    pub claim_id: Uuid,
    pub operation: String,
    pub hint: String,
    pub remote_terminated: bool,
    pub terminal_at: Option<DateTime<Utc>>,
}

#[derive(Clone)]
pub struct SettlementStore {
    pool: PgPool,
}

impl SettlementStore {
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub async fn claim(&self, limit: i64) -> Result<Vec<RetainedClaim>, ResourceError> {
        if !(1..=16).contains(&limit) {
            return Err(ResourceError::ContractUnavailable);
        }
        let rows = sqlx::query(
            "WITH due AS ( \
                 SELECT resource_id FROM olp.retained_settlements \
                 WHERE state<>'closed' AND poll_after<=now() AND (lease_until IS NULL OR lease_until<now()) \
                 ORDER BY poll_after, resource_id LIMIT $1 FOR UPDATE SKIP LOCKED \
             ) UPDATE olp.retained_settlements s \
             SET claim_id=gen_random_uuid(), lease_until=now()+interval '2 minutes' \
             FROM due WHERE s.resource_id=due.resource_id \
             RETURNING s.resource_id, s.claim_id, s.operation, COALESCE(s.reconciliation_hint,''), s.remote_terminated, s.terminal_at",
        )
        .bind(limit)
        .fetch_all(&self.pool)
        .await?;
        rows.into_iter()
            .map(|r| {
                Ok(RetainedClaim {
                    resource_id: r.try_get(0)?,
                    claim_id: r.try_get(1)?,
                    operation: r.try_get(2)?,
                    hint: r.try_get(3)?,
                    remote_terminated: r.try_get(4)?,
                    terminal_at: r.try_get(5)?,
                })
            })
            .collect()
    }

    pub async fn resource(&self, claim: &RetainedClaim) -> Result<Resource, ResourceError> {
        let row = sqlx::query(concat!(
            "SELECT ",
            resource_cols!(),
            " FROM olp.provider_resources WHERE id=$1"
        ))
        .bind(claim.resource_id)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(ResourceError::NotFound)?;
        scan_resource(&row)
    }

    pub async fn heartbeat(&self, claim: &RetainedClaim) -> Result<(), ResourceError> {
        let res = sqlx::query(
            "UPDATE olp.retained_settlements SET lease_until=now()+interval '2 minutes' \
             WHERE resource_id=$1 AND claim_id=$2 AND lease_until>now()",
        )
        .bind(claim.resource_id)
        .bind(claim.claim_id)
        .execute(&self.pool)
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::SubmissionConflict);
        }
        Ok(())
    }

    pub async fn finish_claim(
        &self,
        claim: &RetainedClaim,
        error_class: &str,
    ) -> Result<(), ResourceError> {
        sqlx::query(
            "UPDATE olp.retained_settlements \
             SET claim_id=NULL, lease_until=NULL, \
                 poll_after=now()+CASE WHEN $3='' THEN interval '60 seconds' ELSE LEAST(interval '1 hour', interval '60 seconds'*power(2,LEAST(failures,6))) END, \
                 failures=CASE WHEN $3='' THEN 0 ELSE failures+1 END, \
                 last_error=NULLIF($3,''), \
                 state=CASE WHEN state='closed' THEN state WHEN $3<>'' THEN 'evidence_missing' ELSE state END, \
                 updated_at=now() \
             WHERE resource_id=$1 AND claim_id=$2",
        )
        .bind(claim.resource_id)
        .bind(claim.claim_id)
        .bind(error_class)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn request_reconciliation_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        id: Uuid,
        hint: &str,
    ) -> Result<(), ResourceError> {
        if hint.len() > 512 {
            return Err(ResourceError::ContractUnavailable);
        }
        let state: Option<String> = sqlx::query_scalar(
            "SELECT state FROM olp.retained_settlements WHERE resource_id=$1 FOR UPDATE",
        )
        .bind(id)
        .fetch_optional(&mut **tx)
        .await?;
        let Some(state) = state else {
            return Err(ResourceError::NotFound);
        };
        if state == "closed" {
            return Err(ResourceError::SettlementClosed);
        }
        sqlx::query(
            "UPDATE olp.retained_settlements SET poll_after=now(), reconciliation_hint=NULLIF($2,''), updated_at=now() \
             WHERE resource_id=$1",
        )
        .bind(id)
        .bind(hint)
        .execute(&mut **tx)
        .await?;
        Ok(())
    }

    pub async fn commit_poll(
        &self,
        claim: &RetainedClaim,
        resource: &Resource,
        observation: &RetainedObservation,
        adopt: bool,
    ) -> Result<(), ResourceError> {
        let mut tx = self.pool.begin().await?;
        commit_poll_resource_tx(&mut tx, claim, resource, adopt).await?;
        if observation.lines.is_empty() && !observation.remote_terminated {
            tx.commit().await?;
            return Ok(());
        }
        let digest = retained_observation_digest(observation)?;
        let sub = EvidenceSubmission {
            resource_id: resource.uuid,
            key: format!("provider:{digest}"),
            digest,
            provenance: "provider_verified".to_owned(),
            actor: String::new(),
            observation: observation.clone(),
            claim: Some(claim.claim_id),
        };
        match self.apply_evidence_tx(&mut tx, &sub).await {
            Ok(_) => {
                tx.commit().await?;
                Ok(())
            }
            Err(ResourceError::EvidenceConflict) if observation.remote_terminated => {
                tx.commit().await?;
                Err(ResourceError::EvidenceConflict)
            }
            Err(err) => Err(err),
        }
    }

    pub async fn apply_evidence_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        sub: &EvidenceSubmission,
    ) -> Result<Persisted, ResourceError> {
        if sub.provenance != "provider_verified" || !sub.observation.remote_terminated {
            return apply_evidence_inner_tx(tx, sub).await;
        }
        sqlx::query("SAVEPOINT retained_evidence_fin")
            .execute(&mut **tx)
            .await?;
        match apply_evidence_inner_tx(tx, sub).await {
            Ok(persisted) => {
                sqlx::query("RELEASE SAVEPOINT retained_evidence_fin")
                    .execute(&mut **tx)
                    .await?;
                Ok(persisted)
            }
            Err(ResourceError::EvidenceConflict) => {
                sqlx::query("ROLLBACK TO SAVEPOINT retained_evidence_fin")
                    .execute(&mut **tx)
                    .await?;
                let termination = RetainedObservation {
                    lines: Vec::new(),
                    remote_terminated: true,
                    coverage_complete: false,
                    observed_at: sub.observation.observed_at,
                };
                let term_digest = retained_observation_digest(&termination)?;
                let proof = EvidenceSubmission {
                    resource_id: sub.resource_id,
                    key: format!("termination:{term_digest}"),
                    digest: term_digest,
                    provenance: sub.provenance.clone(),
                    actor: sub.actor.clone(),
                    observation: termination,
                    claim: sub.claim,
                };
                let _ = apply_evidence_inner_tx(tx, &proof).await?;
                Err(ResourceError::EvidenceConflict)
            }
            Err(err) => {
                sqlx::query("ROLLBACK TO SAVEPOINT retained_evidence_fin")
                    .execute(&mut **tx)
                    .await?;
                Err(err)
            }
        }
    }

    pub async fn has_unresolved_mutations(&self, id: Uuid) -> Result<bool, ResourceError> {
        let pending: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.retained_mutations \
             WHERE resource_id=$1 AND state IN ('dispatched','submission_unknown'))",
        )
        .bind(id)
        .fetch_one(&self.pool)
        .await?;
        Ok(pending)
    }

    pub async fn close_undispatched(&self, claim: &RetainedClaim) -> Result<bool, ResourceError> {
        let mut tx = self.pool.begin().await?;
        let active: Option<bool> = sqlx::query_scalar(
            "SELECT true FROM olp.retained_settlements \
             WHERE resource_id=$1 AND claim_id=$2 AND lease_until>clock_timestamp() FOR UPDATE",
        )
        .bind(claim.resource_id)
        .bind(claim.claim_id)
        .fetch_optional(&mut *tx)
        .await?;
        if active != Some(true) {
            return Err(ResourceError::SubmissionConflict);
        }
        let res = sqlx::query(
            "UPDATE olp.retained_submissions SET state='not_accepted', updated_at=now() \
             WHERE resource_id=$1 AND state='prepared' AND created_at<now()-interval '2 minutes'",
        )
        .bind(claim.resource_id)
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() == 0 {
            tx.commit().await?;
            return Ok(false);
        }
        sqlx::query(
            "UPDATE olp.provider_resources SET state='not_accepted', updated_at=clock_timestamp() WHERE id=$1",
        )
        .bind(claim.resource_id)
        .execute(&mut *tx)
        .await?;
        sqlx::query(
            "UPDATE olp.retained_settlements SET state='closed', updated_at=clock_timestamp() WHERE resource_id=$1",
        )
        .bind(claim.resource_id)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        Ok(true)
    }

    pub async fn checkpoint(&self, outcome: WorkerOutcome) -> Result<(), ResourceError> {
        Reporter::new(WorkerTask::RetainedSettlement, None)
            .checkpoint(&self.pool, outcome, false)
            .await
            .map_err(|e| ResourceError::Usage(e.to_string()))
    }
}

impl ResourceStore {
    pub(crate) async fn prepare_retained_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource: &Resource,
    ) -> Result<(), ResourceError> {
        let Some(ref accounting) = resource.retained_accounting else {
            return Ok(());
        };
        validate_retained_accounting(resource, accounting)?;
        let data = serde_json::to_value(&accounting.templates)?;
        let owner = match resource.parent_id {
            Some(parent)
                if matches!(accounting.operation.as_str(), "vector_store" | "container") =>
            {
                parent
            }
            _ => resource.uuid,
        };
        sqlx::query(
            "INSERT INTO olp.retained_settlements(resource_id,operation,templates,token_consuming) \
             VALUES($1,$2,$3,$4) ON CONFLICT(resource_id) DO NOTHING",
        )
        .bind(owner)
        .bind(&accounting.operation)
        .bind(&data)
        .bind(accounting.token_consuming)
        .execute(&mut **tx)
        .await?;
        Ok(())
    }

    pub async fn check_pending_token_owners(&self, owners: &[String]) -> Result<(), ResourceError> {
        let mut seen = HashSet::new();
        let unique: Vec<&str> = owners
            .iter()
            .map(String::as_str)
            .filter(|s| seen.insert(*s))
            .collect();
        if unique.is_empty() {
            return Ok(());
        }
        let pending: bool = if unique.len() == 1 {
            sqlx::query_scalar("SELECT olp.has_pending_retained_tokens($1::uuid)")
                .bind(unique[0])
                .fetch_one(self.pool())
                .await?
        } else {
            let owned: Vec<String> = unique.into_iter().map(str::to_owned).collect();
            sqlx::query_scalar(
                "SELECT EXISTS(SELECT 1 FROM unnest($1::uuid[]) AS u(owner) WHERE olp.has_pending_retained_tokens(u.owner))",
            )
            .bind(&owned)
            .fetch_one(self.pool())
            .await?
        };
        if pending {
            return Err(ResourceError::PendingUsage);
        }
        Ok(())
    }
}

pub fn validate_retained_accounting(
    resource: &Resource,
    accounting: &RetainedAccounting,
) -> Result<(), ResourceError> {
    if accounting.operation.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    if accounting.templates.is_empty() {
        let models = resource
            .metadata
            .get("authorized_models")
            .and_then(serde_json::Value::as_array);
        if accounting.operation != "eval"
            || accounting.token_consuming
            || models.is_none_or(|arr| !arr.is_empty())
        {
            return Err(ResourceError::ContractUnavailable);
        }
        return Ok(());
    }
    for (model, event) in &accounting.templates {
        if event.attempts.len() != 1
            || event.api_key_id != resource.api_key_id
            || event.attempts[0].provider_id != resource.provider_id
            || event.attempts[0].upstream_model != *model
            || event.route_slug != resource.route_slug
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let Some(ref routing) = event.attempts[0].routing else {
            return Err(ResourceError::ContractUnavailable);
        };
        if routing.provider_revision_id != resource.provider_revision_id
            || routing.credential_slot_id.as_deref() != Some(resource.slot_id.as_str())
            || routing.credential_version_id != resource.credential_id
        {
            return Err(ResourceError::ContractUnavailable);
        }
        validate(event).map_err(|e| ResourceError::Usage(e.to_string()))?;
    }
    Ok(())
}

pub fn validate_evidence_submission(sub: &EvidenceSubmission) -> Result<(), ResourceError> {
    if sub.key.is_empty()
        || sub.key.len() > 128
        || sub.digest.len() != 64
        || sub.digest != sub.digest.to_ascii_lowercase()
    {
        return Err(ResourceError::ContractUnavailable);
    }
    if sub.provenance != "provider_verified" && sub.provenance != "operator_verified" {
        return Err(ResourceError::ContractUnavailable);
    }
    let decoded = hex_decode(&sub.digest).ok_or(ResourceError::ContractUnavailable)?;
    if decoded.len() != 32 {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(())
}

async fn commit_poll_resource_tx(
    tx: &mut Transaction<'_, Postgres>,
    claim: &RetainedClaim,
    resource: &Resource,
    adopt: bool,
) -> Result<(), ResourceError> {
    let active: Option<bool> = sqlx::query_scalar(
        "SELECT true FROM olp.retained_settlements \
         WHERE resource_id=$1 AND claim_id=$2 AND lease_until>now() FOR UPDATE",
    )
    .bind(claim.resource_id)
    .bind(claim.claim_id)
    .fetch_optional(&mut **tx)
    .await?;
    if active != Some(true) {
        return Err(ResourceError::SubmissionConflict);
    }
    if adopt {
        let res = sqlx::query(
            "UPDATE olp.retained_submissions SET state='accepted', updated_at=now() \
             WHERE resource_id=$1 AND state IN ('dispatched','submission_unknown')",
        )
        .bind(resource.uuid)
        .execute(&mut **tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::SubmissionConflict);
        }
    }
    let res = sqlx::query(
        "UPDATE olp.provider_resources \
         SET upstream_id=CASE WHEN $5 THEN $6 ELSE upstream_id END, \
             state=CASE WHEN state='deleted' THEN state ELSE $2 END, \
             metadata=metadata||$3::jsonb, expires_at=$4, updated_at=clock_timestamp() \
         WHERE id=$1 AND updated_at=$7 AND mutation_version=$8",
    )
    .bind(resource.uuid)
    .bind(&resource.state)
    .bind(&resource.metadata)
    .bind(resource.expires_at)
    .bind(adopt)
    .bind(&resource.upstream_id)
    .bind(resource.updated_at)
    .bind(resource.mutation_version)
    .execute(&mut **tx)
    .await?;
    if res.rows_affected() != 1 {
        return Err(ResourceError::SubmissionConflict);
    }
    Ok(())
}
