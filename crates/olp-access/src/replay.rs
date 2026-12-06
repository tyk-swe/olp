use chrono::{DateTime, Duration, Utc};
use http::header;
use olp_domain::problem::Problem;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing, SealPurpose, delete_expired};
use serde::Serialize;
use sqlx::{Postgres, Transaction};
use subtle::ConstantTimeEq;
use uuid::Uuid;

use crate::authz::Principal;
use crate::error::AccessError;
use crate::extract::extract_idempotency_key;
use crate::http_guard::RequestMeta;
use crate::reply::RawReply;

pub const REPLAY_TTL_HOURS: i64 = 24;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ReplayClaim {
    pub key: String,
    pub fingerprint: [u8; 32],
    pub actor: Uuid,
}

pub fn compute_replay_fingerprint<I: Serialize>(
    auth: &AuthKey,
    method: &str,
    path: &str,
    if_match: &str,
    input: &I,
) -> Result<[u8; 32], AccessError> {
    let serialized = serde_json::to_string(&(method, path, if_match, input))
        .map_err(|_| AccessError::Unexpected("replay_fingerprint_marshal"))?;
    Ok(auth.digest(DigestPurpose::Mutation, &serialized))
}

pub async fn check_replay<I: Serialize>(
    auth: &AuthKey,
    keys: &KeyRing,
    installation: &str,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    input: &I,
) -> Result<(ReplayClaim, Option<RawReply>), AccessError> {
    let key = extract_idempotency_key(&meta.headers)?;
    let if_match = meta
        .headers
        .get(header::IF_MATCH)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    let fingerprint =
        compute_replay_fingerprint(auth, meta.method.as_str(), &meta.path, if_match, input)?;
    let actor = Uuid::parse_str(&principal.user.id)
        .map_err(|_| AccessError::Unexpected("invalid_principal_id"))?;
    let claim = ReplayClaim {
        key,
        fingerprint,
        actor,
    };

    delete_expired(tx, 100).await?;

    let stored: Option<(Vec<u8>, Option<Uuid>)> = sqlx::query_as(
        "SELECT fingerprint, secret_id FROM olp.replays \
         WHERE actor = $1 AND key = $2 AND expires_at > now()",
    )
    .bind(claim.actor)
    .bind(&claim.key)
    .fetch_optional(&mut **tx)
    .await?;

    let Some((stored_fingerprint, secret_id)) = stored else {
        return Ok((claim, None));
    };
    if !bool::from(stored_fingerprint.as_slice().ct_eq(&claim.fingerprint)) {
        return Err(Problem::fail(
            409,
            "idempotency_conflict",
            "This Idempotency-Key belongs to a different request.",
        )
        .into());
    }
    let Some(secret_id) = secret_id else {
        return Err(AccessError::Unexpected("missing_replay_secret_id"));
    };
    let (version, ciphertext): (i32, Vec<u8>) = sqlx::query_as(
        "SELECT key_version, ciphertext FROM olp.secrets \
         WHERE id = $1 AND purpose = $2 AND (expires_at IS NULL OR expires_at > now())",
    )
    .bind(secret_id)
    .bind(SealPurpose::MutationReplay.as_str())
    .fetch_one(&mut **tx)
    .await?;

    let plaintext = keys.open(
        installation,
        SealPurpose::MutationReplay,
        &secret_id.to_string(),
        version,
        &ciphertext,
    )?;
    let reply = RawReply::from_replayed_json(&plaintext)
        .map_err(|_| AccessError::Unexpected("replay_decode_failed"))?;
    Ok((claim, Some(reply)))
}

pub async fn complete_replay(
    keys: &KeyRing,
    installation: &str,
    tx: &mut Transaction<'_, Postgres>,
    claim: &ReplayClaim,
    reply: &RawReply,
) -> Result<(), AccessError> {
    let data = reply
        .to_replay_bytes()
        .map_err(|_| AccessError::Unexpected("replay_encode_failed"))?;
    let id = Uuid::now_v7();
    let expires = Utc::now() + Duration::hours(REPLAY_TTL_HOURS);
    keys.store(
        tx,
        installation,
        id,
        SealPurpose::MutationReplay,
        &data,
        Some(expires),
    )
    .await?;
    sqlx::query(
        "INSERT INTO olp.replays(actor, key, fingerprint, secret_id, expires_at) \
         VALUES ($1, $2, $3, $4, $5) \
         ON CONFLICT (actor, key) DO UPDATE SET \
             fingerprint = excluded.fingerprint, \
             secret_id = excluded.secret_id, \
             expires_at = excluded.expires_at",
    )
    .bind(claim.actor)
    .bind(&claim.key)
    .bind(claim.fingerprint.as_slice())
    .bind(id)
    .bind(expires)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

const PURGE_REPLAYS_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.replays WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.replays target USING expired WHERE target.ctid = expired.ctid";

pub async fn purge_expired_replays(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    let result = sqlx::query(PURGE_REPLAYS_SQL)
        .bind(before)
        .bind(limit)
        .execute(&mut **tx)
        .await?;
    Ok(result.rows_affected())
}
