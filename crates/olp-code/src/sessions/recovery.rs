use chrono::Utc;
use olp_domain::authority::Authority;
use olp_domain::code::Refusal;
use sqlx::{AssertSqlSafe, Postgres, Transaction};

use crate::aliases::RouteExt;
use crate::contract::Operation;
use crate::cooldowns::earliest_recovery;
use crate::sessions::authority::{AuthorityOperation, code_authority_document};
use crate::sessions::binding::code_pins;
use crate::sessions::select::{CodeSelection, code_account};
use crate::sessions::{Admission, Recovery, SessionError, sql_adapter};

#[derive(Debug, Clone)]
pub struct CodeRecoveryOwner {
    pub root: String,
    pub account: String,
    pub principal: String,
}

pub async fn code_recovery_source(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
) -> Result<CodeRecoveryOwner, SessionError> {
    let Some(recovery) = &input.recovery else {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    };
    if !input.initial_recovery
        || input.route.initial_recovery_attempts < 1
        || !input.operation.identity.parent.is_empty()
        || !input.previous_response.is_empty()
    {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    let maybe_row: Option<(String, String, String, bool)> = sqlx::query_as(
        "SELECT b.id::text,a.account_id::text,b.principal,\
        olp.code_initial_recovery_safe(b.id) AND a.initial_recovery AND a.nonexecution \
        AND a.state='settled' AND a.reported_tokens=0 AND a.account_id=b.account_id \
        AND a.model=(SELECT target_model FROM olp.code_pins WHERE root_id=b.id AND model=$5) \
        AND a.operation=$6 AND a.route_revision_id=$7::uuid \
        AND NOT EXISTS(SELECT 1 FROM olp.code_attempts WHERE recovery_from=a.id) \
        AND (SELECT count(*) FROM olp.code_recovery_chain(a.id))=$8 AND $8 BETWEEN 1 AND $9 \
        FROM olp.code_attempts a JOIN olp.code_bindings b ON b.id=a.binding_id \
        WHERE a.id=$1::uuid AND b.route_id=$2::uuid AND b.api_key_id=$3::uuid AND b.conversation=$4",
    )
    .bind(&recovery.from)
    .bind(&input.route.id)
    .bind(&input.api_key_id)
    .bind(&input.operation.identity.conversation)
    .bind(input.operation.public_model())
    .bind(&input.operation.name)
    .bind(&input.route.revision_id)
    .bind(i64::from(recovery.number))
    .bind(i64::from(input.route.initial_recovery_attempts))
    .fetch_optional(&mut **tx)
    .await?;
    let Some((root, account, principal, safe)) = maybe_row else {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    };
    if !safe {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    Ok(CodeRecoveryOwner {
        root,
        account,
        principal,
    })
}

pub async fn recover_code_binding(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
) -> Result<Option<CodeSelection>, SessionError> {
    let source = code_recovery_source(tx, input).await?;
    let Some(recovery) = &input.recovery else {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    };
    if !recovery.account_id.is_empty() {
        if recovery.account_id != source.account || recovery.grant_generation < 1 {
            return Err(Refusal::new(409, "code_recovery_unsafe").into());
        }
        recover_code_grant(tx, recovery, &source.account, &source.principal).await?;
        return Ok(None);
    }
    let pins = code_pins(tx, &source.root).await?;
    let operations = input.route.recovery_models(&input.operation, &pins)?;
    let (operation, selection) = code_recovery_destination(tx, input, &operations).await?;
    if selection.account.id == source.account {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    }
    sqlx::query("UPDATE olp.code_bindings SET account_id=$2::uuid,principal=$3 WHERE id=$1::uuid")
        .bind(&source.root)
        .bind(&selection.account.id)
        .bind(&selection.account.principal)
        .execute(&mut **tx)
        .await?;
    let pin_sql = format!(
        "UPDATE olp.code_pins SET account_id=$2::uuid,principal=$3,target_model=$6,adapter={} \
        FROM olp.code_route_revisions v WHERE root_id=$1::uuid AND v.id=$5::uuid",
        sql_adapter("v.connections->($4::text)")
    );
    sqlx::query(AssertSqlSafe(pin_sql))
        .bind(&source.root)
        .bind(&selection.account.id)
        .bind(&selection.account.principal)
        .bind(&selection.account.provider_id)
        .bind(&input.route.revision_id)
        .bind(&operation.model)
        .execute(&mut **tx)
        .await?;
    Ok(Some(selection))
}

async fn recover_code_grant(
    tx: &mut Transaction<'_, Postgres>,
    recovery: &Recovery,
    account: &str,
    principal: &str,
) -> Result<(), SessionError> {
    let maybe_draining: Option<bool> = sqlx::query_scalar(
        "SELECT a.draining FROM olp.code_accounts a JOIN olp.provider_grants g ON g.credential_id=a.credential_id \
        WHERE a.id=$1::uuid AND a.principal=$2 AND a.credential_id=$3::uuid AND g.generation>$4 AND g.lapsed_at IS NULL",
    )
    .bind(account)
    .bind(principal)
    .bind(&recovery.credential_id)
    .bind(recovery.grant_generation)
    .fetch_optional(&mut **tx)
    .await?;
    let Some(draining) = maybe_draining else {
        return Err(Refusal::new(409, "code_recovery_unsafe").into());
    };
    if draining {
        return Err(Refusal::new(503, "code_account_unavailable").into());
    }
    let updated = sqlx::query(
        "UPDATE olp.code_accounts SET health='healthy',unavailable_until=NULL WHERE id=$1::uuid AND health='unavailable' AND unavailable_until<=$2",
    )
    .bind(account)
    .bind(recovery.rejected_until)
    .execute(&mut **tx)
    .await?;
    if updated.rows_affected() != 1 {
        return Err(Refusal::new(503, "code_account_unavailable").into());
    }
    Ok(())
}

pub async fn code_recovery_destination(
    tx: &mut Transaction<'_, Postgres>,
    input: &Admission,
    operations: &[Operation],
) -> Result<(Operation, CodeSelection), SessionError> {
    let mut retry_ats = Vec::new();
    for operation in operations {
        let selected = input.with_operation(operation.clone());
        let mut authority = Authority::default();
        code_authority_document(tx, &selected, &mut authority, AuthorityOperation::Inference)
            .await?;
        match code_account(tx, &selected, "", "", &[]).await {
            Ok(selection) => return Ok((operation.clone(), selection)),
            Err(SessionError::Refusal(refusal)) if refusal.code == "code_account_unavailable" => {
                retry_ats.push(refusal.retry_at);
            }
            Err(err) => return Err(err),
        }
    }
    Err(Refusal {
        status: 503,
        code: "code_account_unavailable",
        retry_at: earliest_recovery(Utc::now(), &retry_ats),
    }
    .into())
}
