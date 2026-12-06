use chrono::Utc;
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_limits::debits::{State as DebitState, prepare_tx};
use olp_limits::ledger::{
    ensure_aggregate_budget, ensure_attribution_budget, ensure_end_user_accounts,
};
use olp_limits::{Intent, LimitsError, Owner};
use olp_platform::secrets::{AuthKey, DigestPurpose};
use olp_runtime::allows_resource;
use serde::Serialize;
use sqlx::{PgConnection, PgPool};

pub use crate::a2a::approvals::{
    ApprovalBinding, ApprovalError, WorkflowApproval, WorkflowApprovalCall,
    WorkflowApprovalRequest, WorkflowContinuation, WorkflowStore, consume_approval_tx,
    create_approval_tx,
};
use crate::auth::{AggregateAccount, CostBoundaries};

pub fn principal_digest(key: &AuthKey, authority: &Authority) -> [u8; 32] {
    #[derive(Serialize)]
    struct Principal<'a> {
        #[serde(rename = "Key")]
        key: &'a str,
        #[serde(rename = "Project")]
        project: &'a str,
        #[serde(rename = "Workload")]
        workload: &'a str,
        #[serde(rename = "DelegationAgent")]
        delegation_agent: &'a str,
        #[serde(rename = "DelegationMember")]
        delegation_member: &'a str,
        #[serde(rename = "DelegationPair")]
        delegation_pair: &'a str,
    }
    let encoded = serde_json::to_string(&Principal {
        key: &authority.id,
        project: authority.project_id.as_deref().unwrap_or_default(),
        workload: &authority.workload_digest,
        delegation_agent: &authority.delegation_agent_id,
        delegation_member: &authority.delegation_member_id,
        delegation_pair: &authority.delegation_pair_digest,
    })
    .unwrap_or_default();
    key.digest(DigestPurpose::AgentPrincipal, &encoded)
}

pub async fn start_run_tx(
    conn: &mut PgConnection,
    key: &AuthKey,
    authority: &Authority,
    id: &str,
    scope: &str,
    resource: &str,
    revision: &str,
) -> Result<(), LimitsError> {
    let Some(project_id) = authority.project_id.as_deref() else {
        return Err(LimitsError::Authority);
    };
    if !ids::valid(id) || !allows_resource(authority, scope, resource, project_id, Utc::now()) {
        return Err(LimitsError::Authority);
    }
    let kind = match scope {
        "tools" => "toolset",
        "agents" => "agent",
        _ => return Err(LimitsError::Authority),
    };
    let digest = principal_digest(key, authority);
    let allowed: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.agent_publications p JOIN olp.agent_publication_revisions v ON v.publication_id=p.id JOIN olp.api_keys k ON k.id=$4::uuid
         WHERE p.id=$1::uuid AND v.id=$2::uuid AND p.project_id=$3::uuid AND p.kind=$5 AND k.project_id=$3::uuid AND NOT p.retired AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp()))",
    )
    .bind(resource)
    .bind(revision)
    .bind(project_id)
    .bind(&authority.id)
    .bind(kind)
    .fetch_one(&mut *conn)
    .await?;
    if !allowed {
        return Err(LimitsError::Authority);
    }
    sqlx::query(
        "INSERT INTO olp.agent_runs(id,api_key_id,project_id,revision_id,principal_digest)
         VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5) ON CONFLICT(id) DO NOTHING",
    )
    .bind(id)
    .bind(&authority.id)
    .bind(project_id)
    .bind(revision)
    .bind(digest.as_slice())
    .execute(&mut *conn)
    .await?;
    let matches: bool = sqlx::query_scalar(
        "SELECT api_key_id=$2::uuid AND project_id=$3::uuid AND revision_id=$4::uuid AND principal_digest=$5
         FROM olp.agent_runs WHERE id=$1::uuid",
    )
    .bind(id)
    .bind(&authority.id)
    .bind(project_id)
    .bind(revision)
    .bind(digest.as_slice())
    .fetch_one(&mut *conn)
    .await?;
    if !matches {
        return Err(LimitsError::Conflict);
    }
    Ok(())
}

pub async fn prepare_step_tx(
    conn: &mut PgConnection,
    authority: &Authority,
    intent: &Intent,
    ordinal: i32,
    owners: &[Owner],
) -> Result<DebitState, LimitsError> {
    let Some(project_id) = authority.project_id.as_deref() else {
        return Err(LimitsError::Authority);
    };
    if intent.api_key_id != authority.id
        || intent.project_id != project_id
        || ordinal < 0
        || intent.run_id.is_empty()
        || intent.step_id.is_empty()
    {
        return Err(LimitsError::Authority);
    }
    let allowed: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.agent_runs r WHERE r.id=$1::uuid AND r.api_key_id=$2::uuid AND r.project_id=$3::uuid
         AND (EXISTS(SELECT 1 FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id=v.publication_id WHERE v.id=r.revision_id AND NOT p.retired)
              OR EXISTS(SELECT 1 FROM olp.route_revisions v JOIN olp.routes route ON route.id=v.route_id WHERE v.id=r.route_revision_id AND route.retired_at IS NULL AND (route.project_id IS NULL OR route.project_id=r.project_id))))",
    )
    .bind(&intent.run_id)
    .bind(&authority.id)
    .bind(project_id)
    .fetch_one(&mut *conn)
    .await?;
    if !allowed {
        return Err(LimitsError::Authority);
    }
    let state = prepare_tx(conn, intent, owners).await?;
    sqlx::query(
        "INSERT INTO olp.agent_steps(id,run_id,dispatch_id,ordinal) VALUES($1::uuid,$2::uuid,$3::uuid,$4) ON CONFLICT DO NOTHING",
    )
    .bind(&intent.step_id)
    .bind(&intent.run_id)
    .bind(&intent.id)
    .bind(ordinal)
    .execute(&mut *conn)
    .await?;
    let linked: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.agent_steps WHERE id=$1::uuid AND run_id=$2::uuid AND dispatch_id=$3::uuid AND ordinal=$4)",
    )
    .bind(&intent.step_id)
    .bind(&intent.run_id)
    .bind(&intent.id)
    .bind(ordinal)
    .fetch_one(&mut *conn)
    .await?;
    if !linked {
        return Err(LimitsError::Conflict);
    }
    Ok(state)
}

pub async fn ensure_boundary_accounts_tx(
    conn: &mut PgConnection,
    authority: &Authority,
    boundaries: &CostBoundaries,
) -> Result<(), LimitsError> {
    if !authority.end_user_digest.is_empty() {
        ensure_end_user_accounts(
            conn,
            &authority.id,
            authority.project_id.as_deref(),
            &authority.end_user_digest,
        )
        .await?;
    }
    for boundary in &boundaries.boundaries {
        if let Some(account) = &boundary.aggregate {
            ensure_aggregate_account_tx(conn, authority, account).await?;
        }
    }
    Ok(())
}

async fn ensure_aggregate_account_tx(
    conn: &mut PgConnection,
    authority: &Authority,
    account: &AggregateAccount,
) -> Result<(), LimitsError> {
    if account.level == "attribution" {
        let project_id = authority
            .project_id
            .as_deref()
            .ok_or(LimitsError::Authority)?;
        return ensure_attribution_budget(conn, project_id, &account.key, &account.value).await;
    }
    ensure_aggregate_budget(conn, &account.level, &account.key).await
}

pub async fn start_workflow_run(
    pool: &PgPool,
    auth: &AuthKey,
    authority: &Authority,
    route_id: &str,
    revision_id: &str,
) -> Result<String, LimitsError> {
    let Some(project_id) = authority.project_id.as_deref() else {
        return Err(LimitsError::Authority);
    };
    if !ids::valid(route_id) || !ids::valid(revision_id) {
        return Err(LimitsError::Authority);
    }
    let id = ids::new_uuid_v7();
    let digest = principal_digest(auth, authority);
    let res = sqlx::query(
        "INSERT INTO olp.agent_runs(id,api_key_id,project_id,route_revision_id,principal_digest)
         SELECT $1::uuid,k.id,$3::uuid,v.id,$5 FROM olp.api_keys k JOIN olp.route_revisions v ON v.id=$4::uuid JOIN olp.routes r ON r.id=v.route_id
         WHERE k.id=$2::uuid AND k.project_id=$3::uuid AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp())
           AND r.id=$6::uuid AND r.retired_at IS NULL AND (r.project_id IS NULL OR r.project_id=$3::uuid)",
    )
    .bind(&id)
    .bind(&authority.id)
    .bind(project_id)
    .bind(revision_id)
    .bind(digest.as_slice())
    .bind(route_id)
    .execute(pool)
    .await?;
    if res.rows_affected() != 1 {
        return Err(LimitsError::Authority);
    }
    Ok(id)
}
