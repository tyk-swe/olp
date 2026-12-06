use chrono::Utc;
use olp_domain::ids;
use sqlx::{PgConnection, Row};

use crate::debits::store::{bump_owners, lock_owners, owners_tx};
use crate::debits::{
    Kind, NonAcceptanceProof, ResultRecord, State, resolution_digest, valid_amount,
};
use crate::ledger::{self, Delta};
use crate::owners::{Owner, OwnerKind};
use crate::types::{Basis, LimitsError, Snapshot, amount_equal, within_bound};

pub async fn result_replay_tx(
    conn: &mut PgConnection,
    r: &ResultRecord,
) -> Result<bool, LimitsError> {
    if !ids::valid(&r.dispatch_id)
        || !ids::valid(&r.event_id)
        || r.result_digest.len() != 32
        || r.evidence_digest.len() != 32
        || !valid_amount(&r.cost)
        || !valid_amount(&r.charge)
    {
        return Err(LimitsError::Conflict);
    }
    let resolution = resolution_digest(&r.resolves_result_digests)?;
    if !r.complete && !r.resolves_result_digests.is_empty() {
        return Err(LimitsError::Conflict);
    }
    let row = sqlx::query(
        "SELECT evidence_digest,resolution_digest,event_id::text,cost::text,charge::text,final,complete FROM olp.execution_debit_results WHERE dispatch_id=$1::uuid AND result_digest=$2",
    )
    .bind(&r.dispatch_id)
    .bind(&r.result_digest)
    .fetch_optional(conn)
    .await?;
    let Some(row) = row else {
        return Ok(false);
    };
    let evidence: Vec<u8> = row.try_get(0)?;
    let resolutions: Vec<u8> = row.try_get(1)?;
    let event: String = row.try_get(2)?;
    let cost: String = row.try_get(3)?;
    let charge: String = row.try_get(4)?;
    let final_flag: bool = row.try_get(5)?;
    let complete: bool = row.try_get(6)?;
    let matches = evidence == r.evidence_digest
        && resolutions == resolution
        && event == r.event_id
        && amount_equal(&cost, &r.cost)
        && amount_equal(&charge, &r.charge)
        && final_flag == r.final_result
        && complete == r.complete;
    if !matches {
        return Err(LimitsError::Conflict);
    }
    Ok(true)
}

struct SettleHead {
    state: State,
    kind: Kind,
    cost_bound: String,
    charge_bound: String,
    observed_cost: String,
    observed_charge: String,
}

async fn begin_settle_tx(
    conn: &mut PgConnection,
    r: &ResultRecord,
) -> Result<(SettleHead, bool), LimitsError> {
    let row = sqlx::query(
        "SELECT state,kind,cost_bound::text,charge_bound::text,observed_cost::text,observed_charge::text FROM olp.execution_debits WHERE id=$1::uuid FOR UPDATE",
    )
    .bind(&r.dispatch_id)
    .fetch_one(&mut *conn)
    .await?;
    let state_raw: String = row.try_get(0)?;
    let kind_raw: String = row.try_get(1)?;
    let head = SettleHead {
        state: State::parse(&state_raw).ok_or(LimitsError::State)?,
        kind: Kind::parse(&kind_raw).ok_or(LimitsError::State)?,
        cost_bound: row.try_get(2)?,
        charge_bound: row.try_get(3)?,
        observed_cost: row.try_get(4)?,
        observed_charge: row.try_get(5)?,
    };
    let duplicate = result_replay_tx(conn, r).await?;
    Ok((head, duplicate))
}

async fn append_result_tx(
    conn: &mut PgConnection,
    r: &ResultRecord,
    owners: &[Owner],
    resolution: &[u8],
) -> Result<(), LimitsError> {
    lock_owners(&mut *conn, owners).await?;
    let res = sqlx::query(
        "INSERT INTO olp.execution_debit_results(dispatch_id,result_digest,evidence_digest,event_id,cost,charge,final,complete,resolution_digest,usage_complete)
         SELECT d.id,$2,$3,$4::uuid,$5::numeric,$6::numeric,$7,$8,$9,COALESCE((SELECT bool_and(f.usage_complete) FROM olp.attempt_usage_facts f WHERE f.event_id=$4::uuid AND (d.kind<>'model' OR f.attempt_id=d.id)),false)
         FROM olp.execution_debits d WHERE d.id=$1::uuid",
    )
    .bind(&r.dispatch_id)
    .bind(&r.result_digest)
    .bind(&r.evidence_digest)
    .bind(&r.event_id)
    .bind(&r.cost)
    .bind(&r.charge)
    .bind(r.final_result)
    .bind(r.complete)
    .bind(resolution)
    .execute(conn)
    .await?;
    if res.rows_affected() != 1 {
        return Err(LimitsError::State);
    }
    Ok(())
}

pub async fn settle_tx(
    conn: &mut PgConnection,
    r: &ResultRecord,
    accounting: &[Snapshot],
) -> Result<(), LimitsError> {
    let (head, duplicate) = begin_settle_tx(&mut *conn, r).await?;
    if duplicate {
        return Ok(());
    }
    let resolution = resolution_digest(&r.resolves_result_digests)?;
    if head.state != State::Dispatched && head.state != State::Unknown {
        return Err(LimitsError::State);
    }
    let persisted: bool = sqlx::query_scalar(
        "SELECT COALESCE((SELECT count(*)>0 AND sum(COALESCE(f.estimated_cost,0))=$3::numeric AND sum(COALESCE(f.charge,0))=$4::numeric AND bool_and(f.charge_status='not_billable' OR f.currency=d.currency OR (f.estimated_cost=0 AND f.charge=0) OR (NOT $5 AND f.currency IS NULL)) AND bool_and((d.affinity->>'pricing_revision_id' IS NULL OR f.pricing_revision_id::text=d.affinity->>'pricing_revision_id') AND (d.affinity->>'rate_card_revision_id' IS NULL OR f.rate_card_revision_id::text=d.affinity->>'rate_card_revision_id')) AND (NOT $5 OR bool_and(f.charge_status='not_billable' OR (f.usage_complete AND NOT f.unpriced AND f.estimated_cost IS NOT NULL AND f.charge IS NOT NULL))) FROM olp.attempt_usage_facts f JOIN olp.execution_debits d ON d.id=$2::uuid WHERE f.event_id=$1::uuid AND f.api_key_id=d.api_key_id AND (d.kind<>'model' OR f.attempt_id=d.id)),false)",
    )
    .bind(&r.event_id)
    .bind(&r.dispatch_id)
    .bind(&r.cost)
    .bind(&r.charge)
    .bind(r.complete)
    .fetch_one(&mut *conn)
    .await?;
    if !persisted {
        return Err(LimitsError::State);
    }
    let owners = owners_tx(&mut *conn, &r.dispatch_id).await?;
    if !owners_accounted(&owners, accounting) {
        return Err(LimitsError::State);
    }
    append_result_tx(&mut *conn, r, &owners, &resolution).await?;
    for resolved in &r.resolves_result_digests {
        let tag = sqlx::query(
            "INSERT INTO olp.execution_debit_result_resolutions(dispatch_id,resolved_digest,evidence_result_digest) SELECT $1::uuid,$2,$3 WHERE $2::bytea<>$3::bytea AND EXISTS(SELECT 1 FROM olp.execution_debit_results WHERE dispatch_id=$1::uuid AND result_digest=$2 AND NOT complete) AND NOT EXISTS(SELECT 1 FROM olp.execution_debit_result_resolutions WHERE dispatch_id=$1::uuid AND resolved_digest=$2)",
        )
        .bind(&r.dispatch_id)
        .bind(resolved)
        .bind(&r.result_digest)
        .execute(&mut *conn)
        .await?;
        if tag.rows_affected() != 1 {
            return Err(LimitsError::Conflict);
        }
    }
    let unresolved: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.execution_debit_results r WHERE r.dispatch_id=$1::uuid AND NOT r.complete AND NOT EXISTS(SELECT 1 FROM olp.execution_debit_result_resolutions x WHERE x.dispatch_id=r.dispatch_id AND x.resolved_digest=r.result_digest))",
    )
    .bind(&r.dispatch_id)
    .fetch_one(&mut *conn)
    .await?;
    sqlx::query(
        "UPDATE olp.execution_debits SET
         observed_cost=observed_cost+$2::numeric,observed_charge=observed_charge+$3::numeric,
         bound_violation=bound_violation OR observed_cost+$2::numeric>cost_bound OR observed_charge+$3::numeric>charge_bound,
         state=CASE WHEN $4 AND $5 AND NOT $6 THEN 'settled' WHEN NOT $5 OR $6 THEN 'outcome_unknown' ELSE state END,
         closed_at=CASE WHEN $4 AND $5 AND NOT $6 THEN clock_timestamp() ELSE NULL END WHERE id=$1::uuid",
    )
    .bind(&r.dispatch_id)
    .bind(&r.cost)
    .bind(&r.charge)
    .bind(r.final_result)
    .bind(r.complete)
    .bind(unresolved)
    .execute(&mut *conn)
    .await?;
    bump_owners(conn, &owners).await
}

pub async fn settle_tool_tx(conn: &mut PgConnection, r: &ResultRecord) -> Result<(), LimitsError> {
    settle_priced_tx(conn, r, Kind::Tool).await
}

pub async fn settle_agent_tx(conn: &mut PgConnection, r: &ResultRecord) -> Result<(), LimitsError> {
    settle_priced_tx(conn, r, Kind::Agent).await
}

async fn settle_priced_tx(
    conn: &mut PgConnection,
    r: &ResultRecord,
    kind: Kind,
) -> Result<(), LimitsError> {
    if !r.final_result
        || !r.complete
        || !valid_amount(&r.cost)
        || !valid_amount(&r.charge)
        || !r.resolves_result_digests.is_empty()
    {
        return Err(LimitsError::Conflict);
    }
    let (head, duplicate) = begin_settle_tx(&mut *conn, r).await?;
    if duplicate {
        return Ok(());
    }
    if head.kind != kind || (head.state != State::Dispatched && head.state != State::Unknown) {
        return Err(LimitsError::State);
    }
    if !within_bound(&head.cost_bound, &head.observed_cost, &r.cost)
        || !within_bound(&head.charge_bound, &head.observed_charge, &r.charge)
    {
        return Err(LimitsError::Conflict);
    }
    let resolution = resolution_digest(&[])?;
    let owners = owners_tx(&mut *conn, &r.dispatch_id).await?;
    append_result_tx(&mut *conn, r, &owners, &resolution).await?;
    let delta = Delta {
        observed_at: r.observed_at.unwrap_or_else(Utc::now),
        cost: r.cost.clone(),
        charge: r.charge.clone(),
        unpriced: i64::from(r.unpriced),
        uncharged: i64::from(r.unpriced),
    };
    let mut distinct: Vec<&Owner> = owners.iter().collect();
    distinct.dedup_by(|a, b| a.id == b.id);
    for owner in distinct {
        let _ = ledger::add_delta(&mut *conn, owner.kind, &owner.id, &delta).await?;
    }
    sqlx::query(
        "UPDATE olp.execution_debits SET observed_cost=observed_cost+$2::numeric,observed_charge=observed_charge+$3::numeric,state='settled',closed_at=clock_timestamp() WHERE id=$1::uuid",
    )
    .bind(&r.dispatch_id)
    .bind(&r.cost)
    .bind(&r.charge)
    .execute(&mut *conn)
    .await?;
    bump_owners(conn, &owners).await
}

pub async fn resolve_not_accepted_tx(
    conn: &mut PgConnection,
    proof: &NonAcceptanceProof,
) -> Result<(), LimitsError> {
    if !ids::valid(&proof.dispatch_id)
        || !ids::valid(&proof.actor_id)
        || proof.evidence_digest.len() != 32
    {
        return Err(LimitsError::Conflict);
    }
    let state_raw: String =
        sqlx::query_scalar("SELECT state FROM olp.execution_debits WHERE id=$1::uuid FOR UPDATE")
            .bind(&proof.dispatch_id)
            .fetch_one(&mut *conn)
            .await?;
    let state = State::parse(&state_raw).ok_or(LimitsError::State)?;
    let existing = sqlx::query(
        "SELECT actor_id::text,evidence_digest FROM olp.execution_debit_resolutions WHERE dispatch_id=$1::uuid",
    )
    .bind(&proof.dispatch_id)
    .fetch_optional(&mut *conn)
    .await?;
    if let Some(row) = existing {
        let actor: String = row.try_get(0)?;
        let evidence: Vec<u8> = row.try_get(1)?;
        if actor != proof.actor_id || evidence != proof.evidence_digest {
            return Err(LimitsError::Conflict);
        }
        return Ok(());
    }
    if state != State::Dispatched && state != State::Unknown {
        return Err(LimitsError::State);
    }
    let clean: bool = sqlx::query_scalar(
        "SELECT observed_cost=0 AND observed_charge=0 AND NOT EXISTS(SELECT 1 FROM olp.execution_debit_results WHERE dispatch_id=$1::uuid AND (cost<>0 OR charge<>0 OR complete)) FROM olp.execution_debits WHERE id=$1::uuid",
    )
    .bind(&proof.dispatch_id)
    .fetch_one(&mut *conn)
    .await?;
    if !clean {
        return Err(LimitsError::State);
    }
    let owners = owners_tx(&mut *conn, &proof.dispatch_id).await?;
    lock_owners(&mut *conn, &owners).await?;
    sqlx::query(
        "INSERT INTO olp.execution_debit_resolutions(dispatch_id,actor_id,evidence_digest) VALUES($1::uuid,$2::uuid,$3)",
    )
    .bind(&proof.dispatch_id)
    .bind(&proof.actor_id)
    .bind(&proof.evidence_digest)
    .execute(&mut *conn)
    .await?;
    sqlx::query(
        "UPDATE olp.execution_debits SET state='not_accepted',closed_at=clock_timestamp() WHERE id=$1::uuid",
    )
    .bind(&proof.dispatch_id)
    .execute(&mut *conn)
    .await?;
    bump_owners(conn, &owners).await
}

fn owners_accounted(owners: &[Owner], accounting: &[Snapshot]) -> bool {
    owners.iter().all(|owner| {
        let basis = if owner.kind == OwnerKind::Supply {
            Basis::Cost
        } else {
            owner.basis
        };
        accounting
            .iter()
            .any(|snap| snap.owner_id == owner.id && snap.basis.normalized() == basis)
    })
}
