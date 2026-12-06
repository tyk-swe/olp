use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match, unlocked,
};
use olp_domain::authority::EndUserPolicy;
use serde::Serialize;
use serde_json::Value;
use uuid::Uuid;

use crate::state::IdentityState;

use super::limit_templates::check_limit_templates;
use super::policies::{Policies, read_policies, write_policies};
use super::validation::{RawPolicyBody, StrictEndUserPolicy, decode_policy_patch};

#[derive(Debug, Serialize)]
pub(crate) struct EndUserPolicyReadReply {
    pub policy: Value,
    pub etag: String,
}

#[derive(Debug, Serialize)]
pub(crate) struct EndUserPolicyWriteReply {
    pub policy: Option<EndUserPolicy>,
    pub etag: String,
}

pub(crate) async fn get_project_end_user_policy(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
) -> Result<Reply<EndUserPolicyReadReply>, AccessError> {
    let id_str = project_id.to_string();
    principal.require_project(Some(&id_str), ProjectAccess::View)?;
    let (policy, etag): (Value, String) = sqlx::query_as(
        "SELECT COALESCE(end_user_policy, 'null'::jsonb), etag::text \
         FROM olp.projects WHERE id = $1",
    )
    .bind(project_id)
    .fetch_one(state.access().pool())
    .await?;
    Ok(Reply::detail(
        EndUserPolicyReadReply {
            policy,
            etag: etag.clone(),
        },
        etag,
    ))
}

pub(crate) async fn put_project_end_user_policy(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    body: RawPolicyBody,
) -> Result<RawReply, AccessError> {
    let parsed: Option<EndUserPolicy> = decode_policy_patch::<StrictEndUserPolicy, EndUserPolicy>(
        body.policy,
        "The end-user policy is invalid.",
    )?;
    let normalized = parsed.as_ref().map(EndUserPolicy::normalized).transpose()?;
    let id_str = project_id.to_string();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                principal.require_project(Some(&id_str), ProjectAccess::Change)?;
                let (current, etag) = read_policies(tx, &id_str).await?;
                check_if_match(&headers, &etag)?;
                let template = normalized
                    .as_ref()
                    .and_then(|p| p.limit_template.as_deref());
                check_limit_templates(&mut **tx, Some(&id_str), &[template]).await?;
                let next_etag = write_policies(
                    tx,
                    &id_str,
                    &Policies {
                        end_user: normalized.clone(),
                        ..current
                    },
                )
                .await?;
                advance_authority(tx).await?;
                Ok((
                    Reply::detail(
                        EndUserPolicyWriteReply {
                            policy: normalized,
                            etag: next_etag.clone(),
                        },
                        next_etag,
                    ),
                    AuditEvent::success("project.end_user_policy.update", "project", &id_str),
                ))
            })
        })
        .await
}
