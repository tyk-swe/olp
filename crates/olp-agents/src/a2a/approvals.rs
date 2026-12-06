use std::collections::HashMap;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_domain::{ids, pricing};
use olp_limits::{Intent, LimitsError, Owner, valid_cost_limit};
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing};
use olp_runtime::allows_resource;
use olp_usage::pricebook::store::installation_currency;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use sqlx::{PgConnection, PgPool};
use thiserror::Error;

pub use crate::a2a::approval_token::{
    open_continuation_token, seal_continuation_token, verify_continuation_bindings,
};
use crate::a2a::runs::{prepare_step_tx, principal_digest, start_workflow_run};

#[derive(Debug, Error)]
pub enum ApprovalError {
    #[error("approval is unavailable, expired, changed or already consumed")]
    Unavailable,
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ApprovalBinding {
    pub run_id: String,
    pub toolset_id: String,
    pub toolset_revision_id: String,
    pub route_revision_id: String,
    pub tool_alias: String,
    pub principal_digest: String,
    pub argument_digest: String,
    pub transcript_digest: String,
    pub currency: String,
    pub max_cost: String,
}

impl ApprovalBinding {
    pub fn digest(&self, key: &AuthKey) -> Result<[u8; 32], ApprovalError> {
        for id in [&self.run_id, &self.toolset_id, &self.toolset_revision_id] {
            if !ids::valid(id) {
                return Err(ApprovalError::Unavailable);
            }
        }
        for raw in [
            &self.principal_digest,
            &self.argument_digest,
            &self.transcript_digest,
        ] {
            let Ok(bytes) = hex::decode(raw) else {
                return Err(ApprovalError::Unavailable);
            };
            if bytes.len() != 32 {
                return Err(ApprovalError::Unavailable);
            }
        }
        if !self.route_revision_id.is_empty() && !ids::valid(&self.route_revision_id) {
            return Err(ApprovalError::Unavailable);
        }
        if !ids::valid_tool_alias(&self.tool_alias)
            || (self.max_cost != "0" && !valid_cost_limit(&self.max_cost))
            || !pricing::valid_currency(&self.currency)
        {
            return Err(ApprovalError::Unavailable);
        }
        let encoded = serde_json::to_string(self).map_err(|_| ApprovalError::Unavailable)?;
        Ok(key.digest(DigestPurpose::Approval, &encoded))
    }
}

pub async fn create_approval_tx(
    conn: &mut PgConnection,
    key: &AuthKey,
    authority: &Authority,
    binding: &ApprovalBinding,
    expires: Option<DateTime<Utc>>,
) -> Result<String, ApprovalError> {
    let now = Utc::now();
    let Some(project_id) = authority.project_id.as_deref() else {
        return Err(ApprovalError::Unavailable);
    };
    if !allows_resource(authority, "tools", &binding.toolset_id, project_id, now) {
        return Err(ApprovalError::Unavailable);
    }
    let max_exp = now + chrono::Duration::minutes(5);
    let exp = expires.unwrap_or(max_exp);
    if exp <= now || exp > max_exp {
        return Err(ApprovalError::Unavailable);
    }
    let digest = binding.digest(key)?;
    let id = ids::new_uuid_v7();
    sqlx::query(
        "INSERT INTO olp.agent_approvals(id,api_key_id,project_id,run_id,binding_digest,expires_at)
         SELECT $1::uuid,$2::uuid,$3::uuid,r.id,$5,$6
         FROM olp.agent_runs r
         JOIN olp.agent_publications p ON p.id=$7::uuid AND p.project_id=r.project_id AND NOT p.retired
         JOIN olp.live_agent_publication_revisions v ON v.id=$8::uuid AND v.publication_id=p.id AND p.latest_revision_id=v.id
         WHERE r.id=$4::uuid AND r.api_key_id=$2::uuid AND r.project_id=$3::uuid AND encode(r.principal_digest,'hex')=$9
           AND EXISTS(SELECT 1 FROM jsonb_array_elements(v.definition->'toolset'->'tools') t WHERE t->>'alias'=$10)
           AND ($11='' OR EXISTS(SELECT 1 FROM olp.route_revisions rr JOIN olp.routes route ON route.id=rr.route_id WHERE rr.id=r.route_revision_id AND rr.id::text=$11 AND route.latest_revision_id=rr.id AND route.state='active'))",
    )
    .bind(&id)
    .bind(&authority.id)
    .bind(project_id)
    .bind(&binding.run_id)
    .bind(digest.as_slice())
    .bind(exp)
    .bind(&binding.toolset_id)
    .bind(&binding.toolset_revision_id)
    .bind(&binding.principal_digest)
    .bind(&binding.tool_alias)
    .bind(&binding.route_revision_id)
    .execute(&mut *conn)
    .await?;
    let exists: bool =
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.agent_approvals WHERE id=$1::uuid)")
            .bind(&id)
            .fetch_one(&mut *conn)
            .await?;
    if !exists {
        return Err(ApprovalError::Unavailable);
    }
    Ok(id)
}

pub async fn consume_approval_tx(
    conn: &mut PgConnection,
    key: &AuthKey,
    authority: &Authority,
    id: &str,
    dispatch_id: &str,
    binding: &ApprovalBinding,
) -> Result<(), ApprovalError> {
    let Some(project_id) = authority.project_id.as_deref() else {
        return Err(ApprovalError::Unavailable);
    };
    if !allows_resource(
        authority,
        "tools",
        &binding.toolset_id,
        project_id,
        Utc::now(),
    ) {
        return Err(ApprovalError::Unavailable);
    }
    let digest = binding.digest(key)?;
    let res = sqlx::query(
        "UPDATE olp.agent_approvals x SET consumed_at=clock_timestamp(),dispatch_id=$2::uuid
         FROM olp.api_keys k,olp.agent_publications p,olp.live_agent_publication_revisions v,olp.execution_debits d
         WHERE x.id=$1::uuid AND d.id=$2::uuid AND x.api_key_id=$3::uuid AND x.project_id=$4::uuid
           AND x.binding_digest=$5 AND x.consumed_at IS NULL AND x.expires_at>clock_timestamp()
           AND k.id=x.api_key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp())
           AND p.id=$6::uuid AND v.publication_id=p.id AND v.id=$9::uuid AND p.latest_revision_id=v.id AND NOT p.retired AND p.project_id=x.project_id
           AND d.api_key_id=x.api_key_id AND d.run_id=x.run_id AND d.state='ready' AND d.kind='tool'
           AND d.cost_bound<=$7::text::numeric AND d.currency=$8 AND d.affinity->>'revision_id'=$9::text
           AND COALESCE(d.affinity->>'route_revision_id','')=$10 AND d.affinity->>'tool_alias'=$11
           AND d.affinity->>'input_digest'=$12 AND d.affinity->>'transcript_digest'=$13
           AND ($10='' OR EXISTS(SELECT 1 FROM olp.agent_runs r JOIN olp.route_revisions rr ON rr.id=r.route_revision_id JOIN olp.routes route ON route.id=rr.route_id WHERE r.id=x.run_id AND rr.id::text=$10 AND route.latest_revision_id=rr.id AND route.state='active'))",
    )
    .bind(id)
    .bind(dispatch_id)
    .bind(&authority.id)
    .bind(project_id)
    .bind(digest.as_slice())
    .bind(&binding.toolset_id)
    .bind(&binding.max_cost)
    .bind(&binding.currency)
    .bind(&binding.toolset_revision_id)
    .bind(&binding.route_revision_id)
    .bind(&binding.tool_alias)
    .bind(&binding.argument_digest)
    .bind(&binding.transcript_digest)
    .execute(conn)
    .await?;
    if res.rows_affected() != 1 {
        return Err(ApprovalError::Unavailable);
    }
    Ok(())
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WorkflowApprovalCall {
    pub call_id: String,
    pub toolset_id: String,
    pub toolset_revision_id: String,
    pub tool_alias: String,
    pub arguments: Box<RawValue>,
    pub max_cost: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WorkflowApprovalRequest {
    pub run_id: String,
    pub route_revision_id: String,
    pub start_ordinal: i32,
    pub transcript: Box<RawValue>,
    pub state: Box<RawValue>,
    pub calls: Vec<WorkflowApprovalCall>,
    pub expires_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WorkflowApproval {
    pub call_id: String,
    pub id: String,
    pub binding: ApprovalBinding,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WorkflowContinuation {
    pub run_id: String,
    pub route_revision_id: String,
    pub start_ordinal: i32,
    #[serde(skip)]
    pub next_ordinal: i32,
    pub state: Box<RawValue>,
    pub approvals: Vec<WorkflowApproval>,
    pub expires_at: DateTime<Utc>,
}

pub struct WorkflowStore {
    pool: PgPool,
    auth: Arc<AuthKey>,
    keys: Arc<KeyRing>,
    installation: String,
}

impl WorkflowStore {
    pub fn new(
        pool: PgPool,
        auth: Arc<AuthKey>,
        keys: Arc<KeyRing>,
        installation: impl Into<String>,
    ) -> Self {
        Self {
            pool,
            auth,
            keys,
            installation: installation.into(),
        }
    }

    pub async fn start(
        &self,
        authority: &Authority,
        route_id: &str,
        revision_id: &str,
    ) -> Result<String, LimitsError> {
        start_workflow_run(&self.pool, &self.auth, authority, route_id, revision_id).await
    }

    pub async fn prepare(
        &self,
        authority: &Authority,
        intent: &Intent,
        ordinal: i32,
        owners: &[Owner],
    ) -> Result<olp_limits::DebitState, LimitsError> {
        let mut tx = self.pool.begin().await?;
        let state = prepare_step_tx(&mut tx, authority, intent, ordinal, owners).await?;
        tx.commit().await?;
        Ok(state)
    }

    pub async fn pause(
        &self,
        authority: &Authority,
        request: &WorkflowApprovalRequest,
        max_bytes: usize,
    ) -> Result<String, ApprovalError> {
        if authority.project_id.is_none()
            || request.start_ordinal < 0
            || request.calls.is_empty()
            || request.calls.len() > 32
        {
            return Err(ApprovalError::Unavailable);
        }
        for (i, call) in request.calls.iter().enumerate() {
            if call.call_id.is_empty()
                || request.calls[..i]
                    .iter()
                    .any(|prev| prev.call_id == call.call_id)
            {
                return Err(ApprovalError::Unavailable);
            }
        }
        let now = Utc::now();
        let latest = now + chrono::Duration::minutes(5);
        let expires = request
            .expires_at
            .map_or(latest, |exp| if exp > latest { latest } else { exp });
        if expires <= now {
            return Err(ApprovalError::Unavailable);
        }
        let currency = installation_currency(&self.pool)
            .await
            .map_err(ApprovalError::Database)?;
        let principal = hex::encode(principal_digest(&self.auth, authority));
        let transcript = hex::encode(self.auth.digest(
            DigestPurpose::Approval,
            &format!("workflow-transcript:{}", request.transcript.get()),
        ));
        let mut tx = self.pool.begin().await?;
        let mut approvals = Vec::with_capacity(request.calls.len());
        for call in &request.calls {
            let binding = ApprovalBinding {
                run_id: request.run_id.clone(),
                toolset_id: call.toolset_id.clone(),
                toolset_revision_id: call.toolset_revision_id.clone(),
                route_revision_id: request.route_revision_id.clone(),
                tool_alias: call.tool_alias.clone(),
                principal_digest: principal.clone(),
                argument_digest: hex::encode(
                    self.auth
                        .digest(DigestPurpose::ToolInput, call.arguments.get()),
                ),
                transcript_digest: transcript.clone(),
                currency: currency.clone(),
                max_cost: call.max_cost.clone(),
            };
            let id =
                create_approval_tx(&mut tx, &self.auth, authority, &binding, Some(expires)).await?;
            approvals.push(WorkflowApproval {
                call_id: call.call_id.clone(),
                id,
                binding,
            });
        }
        let token = seal_continuation_token(
            &self.keys,
            &self.installation,
            &WorkflowContinuation {
                run_id: request.run_id.clone(),
                route_revision_id: request.route_revision_id.clone(),
                start_ordinal: request.start_ordinal,
                next_ordinal: 0,
                state: request.state.clone(),
                approvals,
                expires_at: expires,
            },
            max_bytes,
        )?;
        tx.commit().await?;
        Ok(token)
    }

    pub async fn continue_run(
        &self,
        authority: &Authority,
        token: &str,
        transcript: &str,
        arguments: &HashMap<String, String>,
        max_bytes: usize,
    ) -> Result<WorkflowContinuation, ApprovalError> {
        let Some(project_id) = authority.project_id.as_deref() else {
            return Err(ApprovalError::Unavailable);
        };
        let mut continuation =
            open_continuation_token(&self.keys, &self.installation, token, max_bytes)?;
        if continuation.expires_at <= Utc::now()
            || continuation.approvals.is_empty()
            || continuation.approvals.len() != arguments.len()
        {
            return Err(ApprovalError::Unavailable);
        }
        verify_continuation_bindings(
            &self.auth,
            authority,
            project_id,
            transcript,
            arguments,
            &continuation.approvals,
        )?;
        let mut pending = false;
        for approval in &continuation.approvals {
            let unconsumed: bool = sqlx::query_scalar(
                "SELECT x.consumed_at IS NULL FROM olp.agent_approvals x
                 JOIN olp.api_keys k ON k.id=x.api_key_id
                 JOIN olp.agent_publications p ON p.id=$5::uuid
                 JOIN olp.live_agent_publication_revisions v ON v.publication_id=p.id AND v.id=$6::uuid
                 JOIN olp.agent_runs r ON r.id=x.run_id
                 JOIN olp.route_revisions rr ON rr.id=r.route_revision_id
                 JOIN olp.routes route ON route.id=rr.route_id
                 WHERE x.id=$1::uuid AND x.api_key_id=$2::uuid AND x.project_id=$3::uuid AND x.run_id=$4::uuid
                   AND x.expires_at>clock_timestamp() AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp())
                   AND NOT p.retired AND p.project_id=x.project_id AND p.latest_revision_id=v.id
                   AND rr.id::text=$7 AND route.latest_revision_id=rr.id AND route.state='active'",
            )
            .bind(&approval.id)
            .bind(&authority.id)
            .bind(project_id)
            .bind(&continuation.run_id)
            .bind(&approval.binding.toolset_id)
            .bind(&approval.binding.toolset_revision_id)
            .bind(&approval.binding.route_revision_id)
            .fetch_one(&self.pool)
            .await
            .map_err(|_| ApprovalError::Unavailable)?;
            pending = pending || unconsumed;
        }
        if !pending {
            return Err(ApprovalError::Unavailable);
        }
        let next: i32 = sqlx::query_scalar(
            "SELECT GREATEST(COALESCE(max(ordinal)+1,0),$2) FROM olp.agent_steps WHERE run_id=$1::uuid AND ordinal>=$2",
        )
        .bind(&continuation.run_id)
        .bind(continuation.start_ordinal)
        .fetch_one(&self.pool)
        .await
        .map_err(|_| ApprovalError::Unavailable)?;
        continuation.next_ordinal = next;
        Ok(continuation)
    }
}
