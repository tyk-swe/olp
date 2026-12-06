use std::collections::BTreeMap;

use chrono::{DateTime, Duration, Utc};
use olp_platform::database::is_unique_violation;
use olp_platform::secrets::{SealPurpose, delete, delete_unretained_continuation};
use olp_usage::encode;
use olp_usage::ingest::CostSnapshot;
use sqlx::{PgPool, Postgres, Row, Transaction};
use uuid::Uuid;

use crate::batches::result_store::{
    RecordOutcome, competing_submission_tx, lock_submission_source_tx, record_gap_tx,
    record_result_tx, scan_settlement,
};
use crate::batches::{
    BatchCursor, BatchError, BatchIntent, BatchSettlement, BatchState, Closing, PAGE_SIZE,
    PageResult, ResultCounts, ResultKind, clamp_error_class, line_operation_str,
};
use crate::retained::{BatchRecovery, Resource, ResourceStore};

const CLAIM_LEASE_SECS: i64 = 120;
const PURGE_LIMIT: i64 = 50_000;

const CLAIM_SQL: &str = "WITH due AS ( \
     SELECT resource_id FROM olp.batch_settlements \
     WHERE state=ANY($3::text[]) AND next_attempt_at<=$1 \
       AND (claim_id IS NULL OR claimed_until<=$1) \
     ORDER BY next_attempt_at, resource_id LIMIT $2 FOR UPDATE SKIP LOCKED \
 ) UPDATE olp.batch_settlements b \
 SET claim_id=gen_random_uuid(), claimed_until=$4, attempts=attempts+1, updated_at=$1 \
 FROM due WHERE b.resource_id=due.resource_id \
 RETURNING b.resource_id, b.kind, b.adapter, b.api_key_id::text, \
     b.route_slug, b.route_revision_id::text, b.provider_id::text, b.provider_revision_id::text, \
     b.target_id, b.slot_id::text, b.credential_id::text, COALESCE(b.upstream_id,''), b.surface, \
     b.submission_digest, b.line_operation, b.template::text, b.state, b.expected_results, \
     b.cursor, b.submission, b.creator_deadline, b.claim_id, b.attempts, b.close_after, b.created_at";

const SUBMISSION_STATES: &[&str] = &["submitting", "submission_unknown"];
const CLAIMABLE_STATES: &[&str] = &[
    "submitting",
    "submission_unknown",
    "active",
    "settling",
    "conflict",
];

#[derive(Clone)]
pub struct BatchStore {
    pool: PgPool,
}

impl BatchStore {
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }

    pub async fn begin_submission(&self, intent: &BatchIntent) -> Result<(), BatchError> {
        if intent.resource_id.is_nil() || intent.submission_digest.is_empty() {
            return Err(BatchError::Invalid(
                "invalid batch submission intent".to_owned(),
            ));
        }
        let template_bytes =
            encode(&intent.template).map_err(|e| BatchError::Usage(e.to_string()))?;
        let template_json: serde_json::Value = serde_json::from_slice(&template_bytes)?;
        let submission_json = serde_json::to_value(&intent.submission)?;

        let mut tx = self.pool.begin().await?;
        lock_submission_source_tx(&mut tx, intent).await?;
        let b = &intent.binding;
        let res = sqlx::query(
            "INSERT INTO olp.batch_settlements \
             (resource_id,kind,adapter,api_key_id,route_slug,route_revision_id,provider_id,provider_revision_id, \
              target_id,slot_id,credential_id,surface,submission_digest,line_operation,template,state, \
              expected_results,settled_results,uncertain_results,submission,submission_source,creator_deadline,close_after) \
             VALUES($1,$2,$3,$4::uuid,$5,$6::uuid,$7::uuid,$8::uuid,$9,$10::uuid,$11::uuid,$12,$13,$14,$15,$16,$17,0,0,$18,NULLIF($19,''),$20,$21)",
        )
        .bind(intent.resource_id)
        .bind(&b.kind)
        .bind(intent.adapter.as_str())
        .bind(&b.api_key_id)
        .bind(&b.route_slug)
        .bind(&b.route_revision_id)
        .bind(&b.provider_id)
        .bind(&b.provider_revision_id)
        .bind(&b.target_id)
        .bind(&b.slot_id)
        .bind(b.credential_id.as_deref())
        .bind(intent.surface.as_str())
        .bind(&intent.submission_digest)
        .bind(line_operation_str(intent.line_operation))
        .bind(&template_json)
        .bind(BatchState::Submitting.as_str())
        .bind(intent.expected_results)
        .bind(&submission_json)
        .bind(intent.submission.source())
        .bind(intent.creator_deadline)
        .bind(intent.close_after)
        .execute(&mut *tx)
        .await;
        match res {
            Ok(_) => {
                tx.commit().await?;
                Ok(())
            }
            Err(err) if is_unique_violation(&err, &["batch_settlements_submission_identity"]) => {
                Err(BatchError::SubmissionInFlight)
            }
            Err(err) => Err(BatchError::Database(err)),
        }
    }

    pub async fn delete_submission(&self, resource_id: Uuid) -> Result<(), BatchError> {
        let states: Vec<String> = SUBMISSION_STATES.iter().map(|s| (*s).to_owned()).collect();
        let mut tx = self.pool.begin().await?;
        sqlx::query(
            "DELETE FROM olp.batch_settlements WHERE resource_id=$1 AND state=ANY($2::text[])",
        )
        .bind(resource_id)
        .bind(&states)
        .execute(&mut *tx)
        .await?;
        delete(&mut tx, SealPurpose::ProviderContinuation, &[resource_id]).await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn pending(&self, resource_id: Uuid) -> Result<bool, BatchError> {
        let pending: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.batch_settlements WHERE resource_id=$1 AND closed_at IS NULL)",
        )
        .bind(resource_id)
        .fetch_one(&self.pool)
        .await?;
        Ok(pending)
    }

    pub async fn mark_unknown(
        &self,
        resource_id: Uuid,
        error_class: &str,
        next: DateTime<Utc>,
    ) -> Result<(), BatchError> {
        let res = sqlx::query(
            "UPDATE olp.batch_settlements \
             SET state=$4, last_error_class=$2, next_attempt_at=$3, updated_at=now() \
             WHERE resource_id=$1 AND state=$5",
        )
        .bind(resource_id)
        .bind(clamp_error_class(error_class))
        .bind(next)
        .bind(BatchState::SubmissionUnknown.as_str())
        .bind(BatchState::Submitting.as_str())
        .execute(&self.pool)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        Ok(())
    }

    pub async fn activate_resource(
        &self,
        resources: &ResourceStore,
        resource: &Resource,
        contract: Option<&[u8]>,
        expected: Option<i64>,
    ) -> Result<Resource, BatchError> {
        let mut tx = resources.pool().begin().await?;
        let stored = match contract {
            Some(payload) => {
                resources
                    .put_durable_contract_tx(&mut tx, resource, payload)
                    .await?
            }
            None => resources.put_tx(&mut tx, resource).await?,
        };
        self.activate_tx(&mut tx, resource.uuid, &resource.upstream_id, expected)
            .await?;
        tx.commit().await?;
        Ok(stored)
    }

    pub async fn activate_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        resource_id: Uuid,
        upstream_id: &str,
        expected: Option<i64>,
    ) -> Result<(), BatchError> {
        let states: Vec<String> = SUBMISSION_STATES.iter().map(|s| (*s).to_owned()).collect();
        let res = sqlx::query(
            "UPDATE olp.batch_settlements \
             SET state=$4, upstream_id=$2, expected_results=COALESCE(expected_results,$3), \
                 next_attempt_at=now(), last_error_class=NULL, updated_at=now() \
             WHERE resource_id=$1 AND state=ANY($5::text[])",
        )
        .bind(resource_id)
        .bind(upstream_id)
        .bind(expected)
        .bind(BatchState::Active.as_str())
        .bind(&states)
        .execute(&mut **tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        Ok(())
    }

    pub async fn adopt(
        &self,
        settlement: &BatchSettlement,
        recovery: &BatchRecovery,
        expected: Option<i64>,
    ) -> Result<(), BatchError> {
        let mut tx = self.pool.begin().await?;
        lock_submission_source_tx(&mut tx, &settlement.intent).await?;
        let claimed: Option<bool> = sqlx::query_scalar(
            "SELECT true FROM olp.batch_settlements \
             WHERE resource_id=$1 AND claim_id=$2 AND state=$3 FOR UPDATE",
        )
        .bind(settlement.intent.resource_id)
        .bind(settlement.claim_id)
        .bind(BatchState::SubmissionUnknown.as_str())
        .fetch_optional(&mut *tx)
        .await?;
        if claimed != Some(true) {
            return Err(BatchError::ClaimLost);
        }
        if competing_submission_tx(&mut tx, settlement, recovery.upstream_id()).await? {
            return Err(BatchError::SubmissionAmbiguous);
        }
        recovery.persist(&mut tx).await?;
        self.activate_tx(
            &mut tx,
            settlement.intent.resource_id,
            recovery.upstream_id(),
            expected,
        )
        .await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn claim(
        &self,
        now: DateTime<Utc>,
        limit: i64,
    ) -> Result<Vec<BatchSettlement>, BatchError> {
        if limit <= 0 {
            return Ok(Vec::new());
        }
        let states: Vec<String> = CLAIMABLE_STATES.iter().map(|s| (*s).to_owned()).collect();
        let rows = sqlx::query(CLAIM_SQL)
            .bind(now)
            .bind(limit)
            .bind(&states)
            .bind(now + Duration::seconds(CLAIM_LEASE_SECS))
            .fetch_all(&self.pool)
            .await?;
        rows.iter().map(scan_settlement).collect()
    }

    pub async fn extend_claim(
        &self,
        settlement: &BatchSettlement,
        now: DateTime<Utc>,
    ) -> Result<(), BatchError> {
        let states: Vec<String> = CLAIMABLE_STATES.iter().map(|s| (*s).to_owned()).collect();
        let res = sqlx::query(
            "UPDATE olp.batch_settlements SET claimed_until=$3, updated_at=$4 \
             WHERE resource_id=$1 AND claim_id=$2 AND state=ANY($5::text[])",
        )
        .bind(settlement.intent.resource_id)
        .bind(settlement.claim_id)
        .bind(now + Duration::seconds(CLAIM_LEASE_SECS))
        .bind(now)
        .bind(&states)
        .execute(&self.pool)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        Ok(())
    }

    pub async fn set_expected(
        &self,
        settlement: &BatchSettlement,
        expected: Option<i64>,
    ) -> Result<(), BatchError> {
        let res = sqlx::query(
            "UPDATE olp.batch_settlements \
             SET expected_results=COALESCE(expected_results,$3), updated_at=now() \
             WHERE resource_id=$1 AND claim_id=$2",
        )
        .bind(settlement.intent.resource_id)
        .bind(settlement.claim_id)
        .bind(expected)
        .execute(&self.pool)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        Ok(())
    }

    pub async fn commit_page(
        &self,
        settlement: &BatchSettlement,
        results: &[PageResult],
        cursor: &BatchCursor,
        now: DateTime<Utc>,
    ) -> Result<Vec<CostSnapshot>, BatchError> {
        if results.len() > PAGE_SIZE {
            return Err(BatchError::Invalid(
                "batch settlement page is too large".to_owned(),
            ));
        }
        let encoded_cursor = serde_json::to_value(cursor)?;
        let mut tx = self.pool.begin().await?;
        let mut snapshots = Vec::new();
        let mut settled = 0_i64;
        let mut state = settlement.state;
        for page in results {
            if page.custom_id_digest.is_empty()
                || page.result.evidence.is_empty()
                || page.result.kind == ResultKind::Gap
            {
                return Err(BatchError::Invalid(
                    "batch page result is malformed".to_owned(),
                ));
            }
            let (outcome, persisted) = record_result_tx(
                &mut tx,
                settlement,
                &page.custom_id_digest,
                &page.result,
                now,
            )
            .await?;
            if outcome == RecordOutcome::Conflict {
                state = BatchState::Conflict;
                break;
            }
            snapshots.extend(persisted);
            if outcome == RecordOutcome::New {
                settled += 1;
            }
        }
        let res = sqlx::query(
            "UPDATE olp.batch_settlements \
             SET state=$3, cursor=$4, settled_results=settled_results+$5, \
                 attempts=CASE WHEN $5>0 THEN 0 ELSE attempts END, updated_at=$6 \
             WHERE resource_id=$1 AND claim_id=$2",
        )
        .bind(settlement.intent.resource_id)
        .bind(settlement.claim_id)
        .bind(state.as_str())
        .bind(&encoded_cursor)
        .bind(settled)
        .bind(now)
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        tx.commit().await?;
        if state == BatchState::Conflict {
            return Err(BatchError::ResultConflict);
        }
        Ok(snapshots)
    }

    pub async fn result_counts(&self, resource_id: Uuid) -> Result<ResultCounts, BatchError> {
        let rows = sqlx::query(
            "SELECT result_kind, count(*) FROM olp.batch_settlement_results \
             WHERE resource_id=$1 GROUP BY result_kind",
        )
        .bind(resource_id)
        .fetch_all(&self.pool)
        .await?;
        let mut map = BTreeMap::new();
        for row in rows {
            let kind_str: String = row.try_get(0)?;
            let count: i64 = row.try_get(1)?;
            if let Some(kind) = ResultKind::parse(&kind_str) {
                map.insert(kind, count);
            }
        }
        Ok(ResultCounts(map))
    }

    pub async fn finish(
        &self,
        settlement: &BatchSettlement,
        state: BatchState,
        next: DateTime<Utc>,
        error_class: &str,
    ) -> Result<(), BatchError> {
        if state.is_closed() {
            return Err(BatchError::Invalid(
                "closing states finish through Close".to_owned(),
            ));
        }
        let sub_states: Vec<String> = SUBMISSION_STATES.iter().map(|s| (*s).to_owned()).collect();
        let res = sqlx::query(
            "UPDATE olp.batch_settlements \
             SET state=$3, next_attempt_at=$4, last_error_class=NULLIF($5,''), \
                 claim_id=NULL, claimed_until=NULL, updated_at=now() \
             WHERE resource_id=$1 AND claim_id=$2 \
               AND (NOT $6::text=ANY($7::text[]) OR state=$6)",
        )
        .bind(settlement.intent.resource_id)
        .bind(settlement.claim_id)
        .bind(state.as_str())
        .bind(next)
        .bind(clamp_error_class(error_class))
        .bind(settlement.state.as_str())
        .bind(&sub_states)
        .execute(&self.pool)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        Ok(())
    }

    pub async fn close(
        &self,
        settlement: &BatchSettlement,
        closing: &Closing,
        now: DateTime<Utc>,
    ) -> Result<Vec<CostSnapshot>, BatchError> {
        if !closing.decision.state.is_closed() {
            return Err(BatchError::Invalid(
                "batch settlements close as settled or uncertain".to_owned(),
            ));
        }
        if closing.decision.gap > 0 && closing.gap_digest.is_empty() {
            return Err(BatchError::Invalid("batch gap digest is empty".to_owned()));
        }
        let mut tx = self.pool.begin().await?;
        let (snapshots, uncertain) = record_gap_tx(&mut tx, settlement, closing, now).await?;
        if closing.decision.state == BatchState::Uncertain {
            delete_unretained_continuation(&mut tx, settlement.intent.resource_id).await?;
        }
        let res = sqlx::query(
            "UPDATE olp.batch_settlements \
             SET state=$3, closed_at=$4, next_attempt_at=$4, uncertain_results=uncertain_results+$5, \
                 claim_id=NULL, claimed_until=NULL, last_error_class=NULLIF($6,''), updated_at=$4 \
             WHERE resource_id=$1 AND claim_id=$2",
        )
        .bind(settlement.intent.resource_id)
        .bind(settlement.claim_id)
        .bind(closing.decision.state.as_str())
        .bind(now)
        .bind(uncertain)
        .bind(clamp_error_class(&closing.error_class))
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(BatchError::ClaimLost);
        }
        tx.commit().await?;
        Ok(snapshots)
    }

    pub async fn purge_closed_before(&self, cutoff: DateTime<Utc>) -> Result<u64, BatchError> {
        let mut deleted = 0_u64;
        loop {
            let res = sqlx::query(
                "DELETE FROM olp.batch_settlements \
                 WHERE resource_id IN ( \
                     SELECT resource_id FROM olp.batch_settlements \
                     WHERE closed_at IS NOT NULL AND closed_at<$1 \
                     ORDER BY closed_at, resource_id LIMIT $2 \
                 )",
            )
            .bind(cutoff)
            .bind(PURGE_LIMIT)
            .execute(&self.pool)
            .await?;
            let count = res.rows_affected();
            deleted += count;
            if count < u64::try_from(PURGE_LIMIT).unwrap_or(u64::MAX) {
                return Ok(deleted);
            }
        }
    }
}
