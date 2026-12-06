use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_access::{
    AccessError, AuthPrincipal, AuthorityGeneration, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use serde::Serialize;
use serde_json::Value;
use uuid::Uuid;

use super::writes::{StoredKey, key_event, lock_key};
use crate::state::IdentityState;

#[derive(Serialize)]
struct PauseReply {
    etag: String,
    runtime_generation: AuthorityGeneration,
    paused: bool,
    paused_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct PauseReplica {
    pub gateway_instance: String,
    pub authority_sequence: Option<i64>,
}

#[derive(Serialize)]
struct PauseRolloutReply {
    paused: bool,
    paused_at: Option<DateTime<Utc>>,
    paused_authority_sequence: Option<i64>,
    enforced: bool,
    replicas: Vec<PauseReplica>,
}

pub fn pause_enforced(pause_seq: Option<i64>, replicas: &[PauseReplica]) -> bool {
    let Some(seq) = pause_seq else {
        return false;
    };
    if replicas.is_empty() {
        return false;
    }
    replicas
        .iter()
        .all(|replica| replica.authority_sequence.is_some_and(|s| s >= seq))
}

fn check_pause_allowed(key: &StoredKey) -> Result<(), Problem> {
    if key.revoked.is_some() {
        return Err(Problem::fail(
            409,
            "api_key_revoked",
            "A revoked key cannot be paused.",
        ));
    }
    if key.paused.is_some() {
        return Err(Problem::fail(
            409,
            "api_key_paused",
            "This key is already paused.",
        ));
    }
    Ok(())
}

fn check_resume_allowed(key: &StoredKey, now: DateTime<Utc>) -> Result<(), Problem> {
    if key.revoked.is_some() {
        return Err(Problem::fail(
            409,
            "api_key_revoked",
            "A revoked key cannot be resumed.",
        ));
    }
    if key.expires.is_some_and(|exp| exp <= now) {
        return Err(Problem::fail(
            409,
            "api_key_expired",
            "An expired key cannot be resumed.",
        ));
    }
    if key.paused.is_none() {
        return Err(Problem::fail(
            409,
            "api_key_not_paused",
            "This key is not paused.",
        ));
    }
    Ok(())
}

pub async fn pause_api_key(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
) -> Result<RawReply, AccessError> {
    change_pause(state, meta, id, true).await
}

pub async fn resume_api_key(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
) -> Result<RawReply, AccessError> {
    change_pause(state, meta, id, false).await
}

async fn change_pause(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
    paused: bool,
) -> Result<RawReply, AccessError> {
    let headers = meta.headers.clone();
    let id_for_apply = id.clone();
    let event_name = if paused {
        "api_key.pause"
    } else {
        "api_key.resume"
    };
    state
        .access()
        .mutate(
            &meta,
            &Value::Null,
            move |tx, principal| Box::pin(async move { lock_key(tx, principal, &id).await }),
            move |tx, _principal, key| {
                Box::pin(async move {
                    check_if_match(&headers, &key.etag)?;
                    if paused {
                        check_pause_allowed(&key)?;
                    } else {
                        check_resume_allowed(&key, Utc::now())?;
                    }
                    let generation = advance_authority(tx).await?;
                    let etag = new_uuid_v7();
                    let etag_uuid = Uuid::parse_str(&etag).map_err(|_| Problem::not_found())?;
                    let key_uuid =
                        Uuid::parse_str(&id_for_apply).map_err(|_| Problem::not_found())?;
                    let paused_at: Option<DateTime<Utc>> = sqlx::query_scalar(
                        "UPDATE olp.api_keys \
                         SET paused_at = CASE WHEN $1 THEN now() END, \
                             paused_authority_sequence = CASE WHEN $1 THEN $2::bigint END, \
                             etag = $3 \
                         WHERE id = $4 RETURNING paused_at",
                    )
                    .bind(paused)
                    .bind(generation.sequence)
                    .bind(etag_uuid)
                    .bind(key_uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    let reply = PauseReply {
                        etag: etag.clone(),
                        runtime_generation: generation,
                        paused,
                        paused_at,
                    };
                    Ok((
                        Reply::detail(reply, etag),
                        key_event(event_name, &id_for_apply),
                    ))
                })
            },
        )
        .await
}

pub async fn pause_rollout(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: String,
) -> Result<Reply<Value>, AccessError> {
    let uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let (paused_at, pause_seq, project_id, etag): (
        Option<DateTime<Utc>>,
        Option<i64>,
        Option<String>,
        String,
    ) = sqlx::query_as(
        "SELECT paused_at, paused_authority_sequence, project_id::text, etag::text \
         FROM olp.api_keys WHERE id = $1",
    )
    .bind(uuid)
    .fetch_one(state.access().pool())
    .await?;
    principal.require_project(project_id.as_deref(), ProjectAccess::View)?;
    let rows: Vec<(String, Option<i64>)> = sqlx::query_as(
        "SELECT gateway_instance, authority_sequence \
         FROM olp.runtime_install_status \
         WHERE checked_at > now() - make_interval(secs => 60) \
         ORDER BY gateway_instance",
    )
    .fetch_all(state.access().pool())
    .await?;
    let replicas: Vec<PauseReplica> = rows
        .into_iter()
        .map(|(gateway_instance, authority_sequence)| PauseReplica {
            gateway_instance,
            authority_sequence,
        })
        .collect();
    let paused = paused_at.is_some();
    let enforced = paused && pause_enforced(pause_seq, &replicas);
    let reply = PauseRolloutReply {
        paused,
        paused_at,
        paused_authority_sequence: pause_seq,
        enforced,
        replicas,
    };
    let body = serde_json::to_value(reply)
        .map_err(|_| AccessError::Unexpected("pause_rollout_encode_failed"))?;
    Ok(Reply::detail(body, etag))
}
