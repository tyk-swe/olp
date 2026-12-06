use std::time::Duration;

use chrono::Utc;
use olp_domain::ids;
use sqlx::{PgConnection, PgPool, Row};

use crate::debits::results::settle_tool_tx;
use crate::debits::workflow_models::prove_not_sent_tx;
use crate::debits::{Intent, ResultRecord, State, intent_digest, normalized_owners};
use crate::ledger;
use crate::owners::{Owner, OwnerKind};
use crate::types::{Basis, LimitsError};

const MARK_UNKNOWN_SQL: &str = "UPDATE olp.execution_debits SET state='outcome_unknown' WHERE id=$1::uuid AND claim_id=$2::uuid AND state IN ('dispatched','outcome_unknown')";
const RELEASE_SQL: &str = "UPDATE olp.execution_debits SET state='released',closed_at=clock_timestamp() WHERE id=ANY($1::uuid[])";
const NOT_ACCEPTED_SQL: &str = "UPDATE olp.execution_debits SET state='not_accepted',closed_at=clock_timestamp() WHERE id=ANY($1::uuid[])";

#[derive(Clone)]
pub struct Store {
    pool: PgPool,
}

impl Store {
    pub const fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }

    pub async fn prepare(&self, intent: &Intent, owners: &[Owner]) -> Result<State, LimitsError> {
        let mut tx = self.pool.begin().await?;
        let state = prepare_tx(&mut tx, intent, owners).await?;
        tx.commit().await?;
        Ok(state)
    }

    pub async fn mark_dispatched(&self, id: &str, claim: &str) -> Result<(), LimitsError> {
        let mut tx = self.pool.begin().await?;
        mark_dispatched_tx(&mut tx, id, claim).await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn currency(&self) -> Result<String, LimitsError> {
        let value: String = sqlx::query_scalar(
            "SELECT COALESCE((SELECT btrim(currency) FROM olp.pricing_currency WHERE singleton),'USD')",
        )
        .fetch_one(&self.pool)
        .await?;
        Ok(value)
    }

    pub async fn settle_tool(&self, result: &ResultRecord) -> Result<(), LimitsError> {
        let mut tx = self.pool.begin().await?;
        settle_tool_tx(&mut tx, result).await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn previous_recovery(
        &self,
        run_id: &str,
        key_id: &str,
        debit_ids: &[String],
    ) -> Result<(bool, bool), LimitsError> {
        let row = sqlx::query(
            "SELECT COALESCE(bool_or(state='settled'),false), COALESCE(bool_or(state IN ('prepared','ready','dispatched','outcome_unknown')),false)
             FROM olp.execution_debits WHERE run_id=$1::uuid AND api_key_id=$2::uuid AND kind='tool' AND id=ANY($3::uuid[])",
        )
        .bind(run_id)
        .bind(key_id)
        .bind(debit_ids)
        .fetch_one(&self.pool)
        .await?;
        Ok((row.try_get(0)?, row.try_get(1)?))
    }

    pub async fn has_unknown_debit(
        &self,
        api_key_id: &str,
        max_dispatch: Duration,
    ) -> Result<bool, LimitsError> {
        if !ids::valid(api_key_id) {
            return Err(LimitsError::Conflict);
        }
        let secs = if max_dispatch.is_zero() {
            3600.0
        } else {
            max_dispatch.as_secs_f64()
        };
        let held: bool = sqlx::query_scalar(
            "SELECT EXISTS(SELECT 1 FROM olp.execution_debits d WHERE d.api_key_id=$1::uuid AND (d.state='outcome_unknown' OR (d.state='dispatched' AND d.dispatched_at<clock_timestamp()-make_interval(secs=>$2))) AND d.closed_at IS NULL AND NOT EXISTS(SELECT 1 FROM olp.execution_debit_results r WHERE r.dispatch_id=d.id AND r.final AND (d.kind<>'model' OR r.complete) AND r.usage_complete))",
        )
        .bind(api_key_id)
        .bind(secs)
        .fetch_one(&self.pool)
        .await?;
        Ok(held)
    }

    pub async fn mark_unknown(&self, id: &str, claim: &str) -> Result<(), LimitsError> {
        let res = sqlx::query(MARK_UNKNOWN_SQL)
            .bind(id)
            .bind(claim)
            .execute(&self.pool)
            .await?;
        if res.rows_affected() != 1 {
            return Err(LimitsError::State);
        }
        Ok(())
    }

    pub async fn release_undispatched(&self, id: &str, claim: &str) -> Result<(), LimitsError> {
        let mut tx = self.pool.begin().await?;
        let state = claimed_state(&mut tx, id, claim).await?;
        match state {
            State::Released => {
                tx.commit().await?;
                return Ok(());
            }
            State::Prepared | State::Ready => {}
            _ => return Err(LimitsError::State),
        }
        close_tx(&mut tx, &[id.to_owned()], RELEASE_SQL).await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn mark_not_sent(&self, id: &str, claim: &str) -> Result<(), LimitsError> {
        let mut tx = self.pool.begin().await?;
        let state = claimed_state(&mut tx, id, claim).await?;
        match state {
            State::NotAccepted => {
                tx.commit().await?;
                return Ok(());
            }
            State::Unknown => prove_not_sent_tx(&mut tx, id, claim).await?,
            State::Dispatched => {}
            _ => return Err(LimitsError::State),
        }
        close_tx(&mut tx, &[id.to_owned()], NOT_ACCEPTED_SQL).await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn recover_prepared(&self, limit: i64) -> Result<usize, LimitsError> {
        if !(1..=256).contains(&limit) {
            return Err(LimitsError::invalid("invalid debit recovery limit"));
        }
        let mut tx = self.pool.begin().await?;
        let ids_vec: Vec<String> = sqlx::query_scalar(
            "SELECT id::text FROM olp.execution_debits WHERE state IN ('prepared','ready') AND prepared_until<clock_timestamp() ORDER BY prepared_until,id LIMIT $1 FOR UPDATE SKIP LOCKED",
        )
        .bind(limit)
        .fetch_all(&mut *tx)
        .await?;
        if ids_vec.is_empty() {
            tx.commit().await?;
            return Ok(0);
        }
        let count = ids_vec.len();
        close_tx(&mut tx, &ids_vec, RELEASE_SQL).await?;
        tx.commit().await?;
        Ok(count)
    }
}

pub(crate) fn distinct_owner_ids(owners: &[Owner]) -> Vec<String> {
    let mut ids_vec: Vec<String> = owners.iter().map(|o| o.id.clone()).collect();
    ids_vec.dedup();
    ids_vec
}

pub(crate) async fn lock_owners(
    conn: &mut PgConnection,
    owners: &[Owner],
) -> Result<(), LimitsError> {
    for id in distinct_owner_ids(owners) {
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended('olp:execution-debit:'||$1,0))")
            .bind(&id)
            .execute(&mut *conn)
            .await?;
    }
    Ok(())
}

pub(crate) async fn bump_owners(
    conn: &mut PgConnection,
    owners: &[Owner],
) -> Result<(), LimitsError> {
    bump_owner_versions_tx(conn, &distinct_owner_ids(owners)).await
}

pub async fn bump_owner_versions_tx(
    conn: &mut PgConnection,
    owner_ids: &[String],
) -> Result<(), LimitsError> {
    for id in owner_ids {
        sqlx::query(
            "INSERT INTO olp.execution_debit_versions(owner_id,version) VALUES($1::uuid,1) ON CONFLICT(owner_id) DO UPDATE SET version=olp.execution_debit_versions.version+1",
        )
        .bind(id)
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub(crate) async fn owners_tx(
    conn: &mut PgConnection,
    dispatch_id: &str,
) -> Result<Vec<Owner>, LimitsError> {
    let rows = sqlx::query(
        "SELECT owner_id::text,owner_kind,basis FROM olp.execution_debit_owners WHERE dispatch_id=$1::uuid ORDER BY owner_id,basis",
    )
    .bind(dispatch_id)
    .fetch_all(conn)
    .await?;
    rows.into_iter()
        .map(|row| {
            let id: String = row.try_get(0)?;
            let kind_raw: String = row.try_get(1)?;
            let basis_raw: String = row.try_get(2)?;
            let kind = OwnerKind::parse(&kind_raw).ok_or(LimitsError::Conflict)?;
            let basis = Basis::parse_opt(&basis_raw).ok_or(LimitsError::Conflict)?;
            Ok(Owner::new(id, kind, basis))
        })
        .collect()
}

pub async fn prepare_tx(
    conn: &mut PgConnection,
    intent: &Intent,
    owners: &[Owner],
) -> Result<State, LimitsError> {
    intent.validate()?;
    let normalized = normalized_owners(owners)?;
    let now = Utc::now();
    let owns_key = normalized
        .iter()
        .any(|o| o.kind == OwnerKind::Key && o.id == intent.api_key_id);
    if !owns_key
        || intent.prepared_until <= now
        || intent.prepared_until > now + chrono::Duration::minutes(2)
    {
        return Err(LimitsError::Conflict);
    }
    let authorized: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.api_keys WHERE id=$1::uuid AND project_id IS NOT DISTINCT FROM NULLIF($2,'')::uuid AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>clock_timestamp()) AND COALESCE((SELECT btrim(currency) FROM olp.pricing_currency WHERE singleton),'USD')=$3)",
    )
    .bind(&intent.api_key_id)
    .bind(&intent.project_id)
    .bind(&intent.currency)
    .fetch_one(&mut *conn)
    .await?;
    if !authorized {
        return Err(LimitsError::Authority);
    }
    let digest = intent_digest(intent, &normalized)?;
    let affinity = serde_json::to_value(&intent.affinity).map_err(|_| LimitsError::Conflict)?;
    let res = sqlx::query(
        "INSERT INTO olp.execution_debits(id,api_key_id,project_id,run_id,step_id,kind,affinity,intent_digest,claim_id,currency,cost_bound,charge_bound,prepared_until)
         VALUES($1::uuid,$2::uuid,NULLIF($3,'')::uuid,NULLIF($4,'')::uuid,NULLIF($5,'')::uuid,$6,$7,$8,$9::uuid,$10,$11::numeric,$12::numeric,$13) ON CONFLICT(id) DO NOTHING",
    )
    .bind(&intent.id)
    .bind(&intent.api_key_id)
    .bind(&intent.project_id)
    .bind(&intent.run_id)
    .bind(&intent.step_id)
    .bind(intent.kind.as_str())
    .bind(affinity)
    .bind(digest.as_slice())
    .bind(&intent.claim_id)
    .bind(&intent.currency)
    .bind(&intent.cost_bound)
    .bind(&intent.charge_bound)
    .bind(intent.prepared_until)
    .execute(&mut *conn)
    .await?;
    if res.rows_affected() == 0 {
        return replayed_state(conn, intent, &digest).await;
    }
    lock_owners(&mut *conn, &normalized).await?;
    let windows = ledger::current_budget_windows(&mut *conn, now).await?;
    for owner in &normalized {
        sqlx::query(
            "INSERT INTO olp.execution_debit_owners(dispatch_id,owner_id,owner_kind,basis,bound,daily_window_id,weekly_window_id,monthly_window_id) VALUES($1::uuid,$2::uuid,$3,$4,$5::numeric,$6,$7,$8)",
        )
        .bind(&intent.id)
        .bind(&owner.id)
        .bind(owner.kind.as_str())
        .bind(owner.basis.as_str())
        .bind(owner.basis.pick(&intent.cost_bound, &intent.charge_bound))
        .bind(windows.daily_id)
        .bind(windows.weekly_id)
        .bind(windows.monthly_id)
        .execute(&mut *conn)
        .await?;
    }
    bump_owners(conn, &normalized).await?;
    Ok(State::Prepared)
}

async fn replayed_state(
    conn: &mut PgConnection,
    intent: &Intent,
    digest: &[u8; 32],
) -> Result<State, LimitsError> {
    let row = sqlx::query(
        "SELECT intent_digest,state FROM olp.execution_debits WHERE id=$1::uuid AND api_key_id=$2::uuid",
    )
    .bind(&intent.id)
    .bind(&intent.api_key_id)
    .fetch_optional(conn)
    .await?
    .ok_or(LimitsError::Conflict)?;
    let existing: Vec<u8> = row.try_get(0)?;
    let state_raw: String = row.try_get(1)?;
    if existing.as_slice() != digest.as_slice() {
        return Err(LimitsError::Conflict);
    }
    State::parse(&state_raw).ok_or(LimitsError::Conflict)
}

pub async fn mark_dispatched_tx(
    conn: &mut PgConnection,
    id: &str,
    claim: &str,
) -> Result<(), LimitsError> {
    let res = sqlx::query(
        "UPDATE olp.execution_debits d SET state='dispatched',dispatched_at=clock_timestamp()
         WHERE d.id=$1::uuid AND d.claim_id=$2::uuid AND d.state='ready' AND d.prepared_until>clock_timestamp()
         AND EXISTS(SELECT 1 FROM olp.api_keys k WHERE k.id=d.api_key_id AND k.project_id IS NOT DISTINCT FROM d.project_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp()))",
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

pub async fn mark_unknown_tx(
    conn: &mut PgConnection,
    id: &str,
    claim: &str,
) -> Result<(), LimitsError> {
    let res = sqlx::query(MARK_UNKNOWN_SQL)
        .bind(id)
        .bind(claim)
        .execute(conn)
        .await?;
    if res.rows_affected() != 1 {
        return Err(LimitsError::State);
    }
    Ok(())
}

pub async fn abandon_dispatch_tx(conn: &mut PgConnection, id: &str) -> Result<(), LimitsError> {
    sqlx::query(
        "UPDATE olp.execution_debits SET state='outcome_unknown' WHERE id=$1::uuid AND state='dispatched'",
    )
    .bind(id)
    .execute(conn)
    .await?;
    Ok(())
}

async fn claimed_state(
    conn: &mut PgConnection,
    id: &str,
    claim: &str,
) -> Result<State, LimitsError> {
    let raw: Option<String> = sqlx::query_scalar(
        "SELECT state FROM olp.execution_debits WHERE id=$1::uuid AND claim_id=$2::uuid FOR UPDATE",
    )
    .bind(id)
    .bind(claim)
    .fetch_optional(conn)
    .await?;
    raw.and_then(|s| State::parse(&s)).ok_or(LimitsError::State)
}

async fn close_tx(
    conn: &mut PgConnection,
    debit_ids: &[String],
    closing_sql: &'static str,
) -> Result<(), LimitsError> {
    let mut owners = Vec::new();
    for id in debit_ids {
        owners.extend(owners_tx(&mut *conn, id).await?);
    }
    owners.sort_by(|a, b| a.id.cmp(&b.id));
    lock_owners(&mut *conn, &owners).await?;
    sqlx::query(closing_sql)
        .bind(debit_ids)
        .execute(&mut *conn)
        .await?;
    bump_owners(conn, &owners).await
}
