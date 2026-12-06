use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match, unlocked,
};
use olp_domain::attribution::{self, validate_policy};
use serde::Serialize;
use serde_json::Value;
use uuid::Uuid;

use crate::state::IdentityState;

use super::policies::{Policies, read_policies, write_policies};
use super::validation::{RawPolicyBody, StrictAttributionPolicy, decode_policy_patch};

#[derive(Debug, Serialize)]
pub(crate) struct AttributionPolicyReadReply {
    pub policy: Value,
    pub etag: String,
}

#[derive(Debug, Serialize)]
pub(crate) struct AttributionPolicyWriteReply {
    pub policy: Option<attribution::Policy>,
    pub etag: String,
}

pub(crate) async fn get_project_attribution_policy(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
) -> Result<Reply<AttributionPolicyReadReply>, AccessError> {
    let id_str = project_id.to_string();
    principal.require_project(Some(&id_str), ProjectAccess::View)?;
    let (policy, etag): (Value, String) = sqlx::query_as(
        "SELECT COALESCE(attribution_policy, 'null'::jsonb), etag::text \
         FROM olp.projects WHERE id = $1",
    )
    .bind(project_id)
    .fetch_one(state.access().pool())
    .await?;
    Ok(Reply::detail(
        AttributionPolicyReadReply {
            policy,
            etag: etag.clone(),
        },
        etag,
    ))
}

pub(crate) async fn put_project_attribution_policy(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    body: RawPolicyBody,
) -> Result<RawReply, AccessError> {
    let policy: Option<attribution::Policy> =
        decode_policy_patch::<StrictAttributionPolicy, attribution::Policy>(
            body.policy,
            "The attribution policy is invalid.",
        )?;
    validate_policy(policy.as_ref())?;
    let id_str = project_id.to_string();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                principal.require_project(Some(&id_str), ProjectAccess::Change)?;
                let (current, etag) = read_policies(tx, &id_str).await?;
                check_if_match(&headers, &etag)?;
                let next_etag = write_policies(
                    tx,
                    &id_str,
                    &Policies {
                        attribution: policy.clone(),
                        ..current
                    },
                )
                .await?;
                advance_authority(tx).await?;
                Ok((
                    Reply::detail(
                        AttributionPolicyWriteReply {
                            policy,
                            etag: next_etag.clone(),
                        },
                        next_etag,
                    ),
                    AuditEvent::success("project.attribution_policy.update", "project", &id_str),
                ))
            })
        })
        .await
}
