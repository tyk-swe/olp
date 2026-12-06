use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_limits::debits::{
    ResultRecord, State as DebitState, Store as DebitStore, Syncer as DebitSyncer,
    abandon_dispatch_tx, mark_dispatched_tx, mark_unknown_tx, settle_tool_tx,
};
use olp_limits::{Intent, LimitsError};
use olp_platform::secrets::AuthKey;
use olp_routing::valid_tool_price;
use olp_usage::pricebook::store::installation_currency;
use sha2::{Digest, Sha256};
use sqlx::{PgConnection, PgPool};

use crate::a2a::runs::{
    consume_approval_tx, ensure_boundary_accounts_tx, prepare_step_tx, start_run_tx,
};
use crate::auth::{BoxFuture, CostBoundaries, cost_boundaries_for};
use crate::mcp::accounting::{
    AccountingError, AttemptEvidence, Reservation, ReserveInput, ReserveResult, ToolLedger,
    pricing_state_for, valid_evidence_digest,
};
use crate::mcp::accounting_sql::{
    build_reservation_and_intent, claim_call_tx, insert_attempt_tx, map_limits_err,
};

pub struct DurableToolLedger {
    pool: PgPool,
    store: Arc<DebitStore>,
    syncer: Arc<DebitSyncer>,
    auth: Arc<AuthKey>,
}

impl DurableToolLedger {
    pub fn new(
        pool: PgPool,
        store: Arc<DebitStore>,
        syncer: Arc<DebitSyncer>,
        auth: Arc<AuthKey>,
    ) -> Self {
        Self {
            pool,
            store,
            syncer,
            auth,
        }
    }

    async fn prepare_step_tx(
        &self,
        conn: &mut PgConnection,
        input: &ReserveInput,
        reservation: &Reservation,
        intent: &Intent,
        boundaries: &CostBoundaries,
    ) -> Result<(), AccountingError> {
        if input.run_id.is_empty() {
            start_run_tx(
                conn,
                &self.auth,
                &input.authority,
                &reservation.run_id,
                "tools",
                &input.toolset_id,
                &input.toolset_revision_id,
            )
            .await?;
        }
        ensure_boundary_accounts_tx(conn, &input.authority, boundaries).await?;
        let state = prepare_step_tx(
            conn,
            &input.authority,
            intent,
            input.ordinal,
            &boundaries.owners(),
        )
        .await?;
        if state != DebitState::Prepared {
            return Err(AccountingError::Conflict);
        }
        Ok(())
    }

    async fn record_refused_unpriced(
        &self,
        input: &ReserveInput,
        reservation: &Reservation,
        intent: &Intent,
        boundaries: &CostBoundaries,
    ) -> Result<(), AccountingError> {
        let mut tx = self.pool.begin().await?;
        self.prepare_step_tx(&mut tx, input, reservation, intent, boundaries)
            .await?;
        let now = Utc::now();
        let currency = (!reservation.currency.is_empty()).then_some(reservation.currency.as_str());
        sqlx::query(
            "INSERT INTO olp.mcp_tool_calls(id,dispatch_id,api_key_id,project_id,toolset_id,toolset_revision_id,server_id,server_revision_id,tool_alias,input_digest,call_digest,result_digest,status,is_error,started_at,completed_at,unit_price,pricing_state,currency,agent_principal_id,member_principal_id,delegation_pair_digest)
             VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9,$10,$11,NULL,'refused_unpriced',false,$12,$12,NULL,'unpriced',$13,NULLIF($14,'')::uuid,NULLIF($15,'')::uuid,NULLIF($16,''))",
        )
        .bind(&reservation.attempt_id)
        .bind(&reservation.dispatch_id)
        .bind(&reservation.api_key_id)
        .bind(&reservation.project_id)
        .bind(&reservation.toolset_id)
        .bind(&reservation.toolset_revision_id)
        .bind(&input.server_id)
        .bind(&input.server_revision_id)
        .bind(&reservation.tool_alias)
        .bind(&reservation.input_digest)
        .bind(&reservation.call_digest)
        .bind(now)
        .bind(currency)
        .bind(&reservation.agent_principal_id)
        .bind(&reservation.member_principal_id)
        .bind(&reservation.delegation_pair_digest)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        let _ = tokio::time::timeout(
            Duration::from_secs(5),
            self.store
                .release_undispatched(&reservation.dispatch_id, &reservation.claim_id),
        )
        .await;
        Ok(())
    }

    pub async fn recover_orphaned_dispatches(
        &self,
        stale_before: DateTime<Utc>,
        limit: i64,
    ) -> Result<usize, AccountingError> {
        let batch = if limit <= 0 { 256 } else { limit };
        let mut tx = self.pool.begin().await?;
        let ids: Vec<String> = sqlx::query_scalar(
            "SELECT d.id::text FROM olp.execution_debits d JOIN olp.mcp_tool_calls c ON c.dispatch_id=d.id
             WHERE d.kind='tool' AND d.state='dispatched' AND c.status='dispatched' AND d.dispatched_at<=$1
             ORDER BY d.dispatched_at LIMIT $2 FOR UPDATE OF d,c SKIP LOCKED",
        )
        .bind(stale_before)
        .bind(batch)
        .fetch_all(&mut *tx)
        .await?;
        for id in &ids {
            sqlx::query(
                "UPDATE olp.mcp_tool_calls SET status='outcome_unknown',completed_at=clock_timestamp()
                 WHERE dispatch_id=$1::uuid AND status='dispatched'",
            )
            .bind(id)
            .execute(&mut *tx)
            .await?;
            abandon_dispatch_tx(&mut tx, id).await?;
        }
        tx.commit().await?;
        Ok(ids.len())
    }

    pub async fn expire_call_identities(&self, limit: i64) -> Result<u64, AccountingError> {
        let batch = if limit <= 0 { 256 } else { limit };
        let res = sqlx::query(
            "WITH expired AS (
                SELECT ctid FROM olp.mcp_call_identities
                WHERE expires_at<=statement_timestamp() ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED
             ) DELETE FROM olp.mcp_call_identities identity USING expired WHERE identity.ctid=expired.ctid",
        )
        .bind(batch)
        .execute(&self.pool)
        .await?;
        Ok(res.rows_affected())
    }

    pub async fn drain_expired_call_identities(
        &self,
        batch_size: i64,
    ) -> Result<u64, AccountingError> {
        let batch = if batch_size <= 0 { 256 } else { batch_size };
        let mut total = 0_u64;
        loop {
            let deleted = self.expire_call_identities(batch).await?;
            total = total.saturating_add(deleted);
            if i64::try_from(deleted).unwrap_or(i64::MAX) < batch {
                return Ok(total);
            }
        }
    }
}

impl ToolLedger for DurableToolLedger {
    fn reserve(
        &self,
        input: ReserveInput,
    ) -> BoxFuture<'_, Result<ReserveResult, AccountingError>> {
        Box::pin(async move {
            let Some(project_id) = input.authority.project_id.clone() else {
                return Err(AccountingError::Authority);
            };
            if !valid_evidence_digest(&input.call_digest) {
                return Err(AccountingError::Authority);
            }
            if input
                .unit_price
                .as_deref()
                .is_some_and(|p| !valid_tool_price(p))
            {
                return Err(AccountingError::Conflict);
            }
            let boundaries = cost_boundaries_for(&input.authority, "");
            if !boundaries.resolved {
                return Err(AccountingError::Authority);
            }
            let currency = installation_currency(&self.pool)
                .await
                .map_err(|_| AccountingError::Authority)?;
            if currency.is_empty() {
                return Err(AccountingError::Authority);
            }
            let (reservation, intent) = build_reservation_and_intent(&input, project_id, currency)?;
            if input.unit_price.is_none() && boundaries.cost_budgeted() {
                self.record_refused_unpriced(&input, &reservation, &intent, &boundaries)
                    .await?;
                return Err(AccountingError::UnpricedToolCall);
            }
            let mut tx = self.pool.begin().await?;
            self.prepare_step_tx(&mut tx, &input, &reservation, &intent, &boundaries)
                .await?;
            if let Some(repeat) = claim_call_tx(&mut tx, &input, &reservation).await? {
                tx.rollback().await?;
                return Ok(ReserveResult::Repeat(repeat));
            }
            tx.commit().await?;
            if let Err(err) = self
                .syncer
                .admit(
                    &reservation.dispatch_id,
                    &reservation.claim_id,
                    &boundaries.admissions(),
                )
                .await
            {
                let _ = tokio::time::timeout(
                    Duration::from_secs(5),
                    self.store
                        .release_undispatched(&reservation.dispatch_id, &reservation.claim_id),
                )
                .await;
                return Err(map_limits_err(err));
            }
            Ok(ReserveResult::Reserved(Box::new(reservation)))
        })
    }

    fn mark_dispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        Box::pin(async move {
            let mut tx = self.pool.begin().await?;
            if let Some(approval) = &reservation.approval {
                consume_approval_tx(
                    &mut tx,
                    &self.auth,
                    &reservation.authority,
                    &approval.id,
                    &reservation.dispatch_id,
                    &approval.binding,
                )
                .await
                .map_err(|_| AccountingError::Approval)?;
            }
            mark_dispatched_tx(&mut tx, &reservation.dispatch_id, &reservation.claim_id).await?;
            let currency =
                (!reservation.currency.is_empty()).then_some(reservation.currency.as_str());
            sqlx::query(
                "INSERT INTO olp.mcp_tool_calls(id,dispatch_id,api_key_id,project_id,toolset_id,toolset_revision_id,server_id,server_revision_id,tool_alias,input_digest,call_digest,result_digest,status,is_error,started_at,completed_at,unit_price,pricing_state,currency,agent_principal_id,member_principal_id,delegation_pair_digest)
                 VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9,$10,$11,NULL,'dispatched',false,$12,NULL,$13::text::numeric,$14,$15,NULLIF($16,'')::uuid,NULLIF($17,'')::uuid,NULLIF($18,''))
                 ON CONFLICT(dispatch_id) DO NOTHING",
            )
            .bind(&reservation.attempt_id)
            .bind(&reservation.dispatch_id)
            .bind(&reservation.api_key_id)
            .bind(&reservation.project_id)
            .bind(&reservation.toolset_id)
            .bind(&reservation.toolset_revision_id)
            .bind(&evidence.server_id)
            .bind(&evidence.server_revision_id)
            .bind(&reservation.tool_alias)
            .bind(&reservation.input_digest)
            .bind(&reservation.call_digest)
            .bind(evidence.started_at)
            .bind(reservation.unit_price.as_deref())
            .bind(pricing_state_for(reservation.unit_price.as_deref()).as_str())
            .bind(currency)
            .bind(&reservation.agent_principal_id)
            .bind(&reservation.member_principal_id)
            .bind(&reservation.delegation_pair_digest)
            .execute(&mut *tx)
            .await?;
            tx.commit().await?;
            Ok(())
        })
    }

    fn release_undispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        Box::pin(async move {
            self.store
                .release_undispatched(&reservation.dispatch_id, &reservation.claim_id)
                .await?;
            Ok(())
        })
    }

    fn refuse_undispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        Box::pin(async move {
            let mut tx = self.pool.begin().await?;
            let guardrails_json = serde_json::to_value(&evidence.guardrail_decisions)
                .unwrap_or_else(|_| serde_json::Value::Array(Vec::new()));
            let identity_json = serde_json::to_value(&evidence.identity_decisions)
                .unwrap_or_else(|_| serde_json::Value::Array(Vec::new()));
            let currency =
                (!reservation.currency.is_empty()).then_some(reservation.currency.as_str());
            sqlx::query(
                "INSERT INTO olp.mcp_tool_calls(id,dispatch_id,api_key_id,project_id,toolset_id,toolset_revision_id,server_id,server_revision_id,tool_alias,input_digest,call_digest,result_digest,status,is_error,started_at,completed_at,unit_price,pricing_state,currency,guardrail_decisions,identity_decisions,agent_principal_id,member_principal_id,delegation_pair_digest)
                 VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7::uuid,$8::uuid,$9,$10,$11,NULL,'guardrail_blocked',false,$12,$13,$14::text::numeric,$15,$16,$17,$18,NULLIF($19,'')::uuid,NULLIF($20,'')::uuid,NULLIF($21,''))",
            )
            .bind(&reservation.attempt_id)
            .bind(&reservation.dispatch_id)
            .bind(&reservation.api_key_id)
            .bind(&reservation.project_id)
            .bind(&reservation.toolset_id)
            .bind(&reservation.toolset_revision_id)
            .bind(&evidence.server_id)
            .bind(&evidence.server_revision_id)
            .bind(&reservation.tool_alias)
            .bind(&reservation.input_digest)
            .bind(&reservation.call_digest)
            .bind(evidence.started_at)
            .bind(evidence.completed_at)
            .bind(reservation.unit_price.as_deref())
            .bind(pricing_state_for(reservation.unit_price.as_deref()).as_str())
            .bind(currency)
            .bind(guardrails_json)
            .bind(identity_json)
            .bind(&reservation.agent_principal_id)
            .bind(&reservation.member_principal_id)
            .bind(&reservation.delegation_pair_digest)
            .execute(&mut *tx)
            .await?;
            tx.commit().await?;
            let _ = tokio::time::timeout(
                Duration::from_secs(5),
                self.store
                    .release_undispatched(&reservation.dispatch_id, &reservation.claim_id),
            )
            .await;
            Ok(())
        })
    }

    fn mark_unknown<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        Box::pin(async move {
            let mut tx = self.pool.begin().await?;
            insert_attempt_tx(&mut tx, reservation, evidence).await?;
            match mark_unknown_tx(&mut tx, &reservation.dispatch_id, &reservation.claim_id).await {
                Ok(()) => {}
                Err(LimitsError::State) => {
                    let state: Option<String> = sqlx::query_scalar(
                        "SELECT state FROM olp.execution_debits WHERE id=$1::uuid",
                    )
                    .bind(&reservation.dispatch_id)
                    .fetch_optional(&mut *tx)
                    .await?;
                    if state.as_deref() != Some("settled") {
                        return Err(AccountingError::Conflict);
                    }
                }
                Err(err) => return Err(AccountingError::Limits(err)),
            }
            tx.commit().await?;
            Ok(())
        })
    }

    fn settle<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        Box::pin(async move {
            let result_digest = Sha256::digest(
                format!(
                    "olp:mcp-tool-result:{}:{}",
                    reservation.dispatch_id, reservation.attempt_id
                )
                .as_bytes(),
            )
            .to_vec();
            let evidence_digest = Sha256::digest(
                format!(
                    "{}:{}:{}",
                    reservation.attempt_id,
                    evidence.status.as_str(),
                    evidence.result_digest
                )
                .as_bytes(),
            )
            .to_vec();
            let record = ResultRecord {
                dispatch_id: reservation.dispatch_id.clone(),
                result_digest,
                evidence_digest,
                event_id: reservation.attempt_id.clone(),
                cost: reservation.amount().to_owned(),
                charge: reservation.amount().to_owned(),
                final_result: true,
                complete: true,
                unpriced: reservation.unit_price.is_none(),
                observed_at: Some(evidence.completed_at),
                resolves_result_digests: Vec::new(),
            };
            let mut tx = self.pool.begin().await?;
            insert_attempt_tx(&mut tx, reservation, evidence).await?;
            match settle_tool_tx(&mut tx, &record).await {
                Ok(()) => {}
                Err(LimitsError::State) => {
                    let settled: Option<bool> = sqlx::query_scalar(
                        "SELECT state='settled' FROM olp.execution_debits WHERE id=$1::uuid",
                    )
                    .bind(&reservation.dispatch_id)
                    .fetch_optional(&mut *tx)
                    .await?;
                    if settled != Some(true) {
                        return Err(AccountingError::Conflict);
                    }
                }
                Err(err) => return Err(AccountingError::Limits(err)),
            }
            tx.commit().await?;
            Ok(())
        })
    }
}
