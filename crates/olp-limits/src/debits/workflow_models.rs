use std::time::Duration;

use sqlx::PgConnection;

use crate::debits::store::{Store, mark_dispatched_tx};
use crate::types::LimitsError;

pub const WORKFLOW_MODEL_LEASE_DURATION: Duration = Duration::from_secs(12);

impl Store {
    pub async fn mark_workflow_model_dispatched(
        &self,
        id: &str,
        claim: &str,
    ) -> Result<(), LimitsError> {
        let mut tx = self.pool().begin().await?;
        mark_dispatched_tx(&mut tx, id, claim).await?;
        let res = sqlx::query(
            "INSERT INTO olp.workflow_model_leases(dispatch_id,claim_id,expires_at)
             SELECT id,claim_id,clock_timestamp()+make_interval(secs=>$3)
             FROM olp.execution_debits WHERE id=$1::uuid AND claim_id=$2::uuid AND kind='model' AND run_id IS NOT NULL",
        )
        .bind(id)
        .bind(claim)
        .bind(WORKFLOW_MODEL_LEASE_DURATION.as_secs_f64())
        .execute(&mut *tx)
        .await?;
        if res.rows_affected() != 1 {
            return Err(LimitsError::State);
        }
        tx.commit().await?;
        Ok(())
    }

    pub async fn renew_workflow_model_lease(
        &self,
        id: &str,
        claim: &str,
    ) -> Result<(), LimitsError> {
        let mut tx = self.pool().begin().await?;
        let active: bool = sqlx::query_scalar(
            "SELECT l.expires_at>clock_timestamp()
             FROM olp.execution_debits d JOIN olp.workflow_model_leases l ON l.dispatch_id=d.id
             WHERE d.id=$1::uuid AND d.claim_id=$2::uuid AND l.claim_id=$2::uuid FOR UPDATE OF d,l",
        )
        .bind(id)
        .bind(claim)
        .fetch_one(&mut *tx)
        .await?;
        if !active {
            return Err(LimitsError::State);
        }
        sqlx::query(
            "UPDATE olp.workflow_model_leases SET expires_at=clock_timestamp()+make_interval(secs=>$3)
             WHERE dispatch_id=$1::uuid AND claim_id=$2::uuid",
        )
        .bind(id)
        .bind(claim)
        .bind(WORKFLOW_MODEL_LEASE_DURATION.as_secs_f64())
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn recover_orphaned_workflow_models(&self, limit: i64) -> Result<u64, LimitsError> {
        if limit <= 0 {
            return Ok(0);
        }
        let mut tx = self.pool().begin().await?;
        let res = sqlx::query(
            "WITH expired AS (
                SELECT d.id FROM olp.execution_debits d
                JOIN olp.workflow_model_leases l ON l.dispatch_id=d.id AND l.claim_id=d.claim_id
                WHERE d.closed_at IS NULL AND d.kind='model' AND d.state='dispatched' AND l.expires_at<=statement_timestamp()
                ORDER BY l.expires_at,d.id FOR UPDATE OF d,l SKIP LOCKED LIMIT $1
            ) UPDATE olp.execution_debits d SET state='outcome_unknown'
              FROM expired WHERE d.id=expired.id AND d.state='dispatched'",
        )
        .bind(limit)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        Ok(res.rows_affected())
    }
}

pub(crate) async fn prove_not_sent_tx(
    conn: &mut PgConnection,
    id: &str,
    claim: &str,
) -> Result<(), LimitsError> {
    let res = sqlx::query(
        "INSERT INTO olp.workflow_model_nonacceptance_proofs(dispatch_id,claim_id,source)
         SELECT d.id,d.claim_id,'transport_not_sent' FROM olp.execution_debits d
         JOIN olp.workflow_model_leases l ON l.dispatch_id=d.id AND l.claim_id=d.claim_id
         WHERE d.id=$1::uuid AND d.claim_id=$2::uuid AND d.kind='model' AND d.run_id IS NOT NULL
           AND d.observed_cost=0 AND d.observed_charge=0
           AND NOT EXISTS(SELECT 1 FROM olp.execution_debit_results r
             WHERE r.dispatch_id=d.id AND (r.cost<>0 OR r.charge<>0 OR r.complete))",
    )
    .bind(id)
    .bind(claim)
    .execute(conn)
    .await?;
    if res.rows_affected() != 1 {
        return Err(LimitsError::State);
    }
    Ok(())
}
