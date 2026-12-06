use std::sync::Arc;

use axum::body::Bytes;
use chrono::{DateTime, Utc};
use http::{HeaderMap, header};
use olp_access::{
    AccessError, AuditEvent, DEFAULT_JSON_MAX_BYTES, RawReply, Reply, RequestMeta,
    advance_authority,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::httpwire::{JsonLimits, decode_unique_json, require_json_content_type};
use olp_platform::secrets::DigestPurpose;
use serde_json::{Map, Value, json};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use super::policy::{
    KeyInput, StoredKeyPolicy, generate_api_key_secret, validate_and_normalize_key,
};
use super::writes::{StoredKey, key_event, lock_key};
use crate::state::IdentityState;

const KEY_ROTATION_FIELDS: [&str; 6] = [
    "cost_basis",
    "daily_cost_limit",
    "monthly_cost_limit",
    "weekly_cost_limit",
    "budget_group_id",
    "overlap_seconds",
];

pub fn decode_rotation_body(
    headers: &HeaderMap,
    body: &[u8],
) -> Result<(Option<Map<String, Value>>, i32), Problem> {
    if body.is_empty() {
        return Ok((None, 0));
    }
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    require_json_content_type(content_type)?;
    let parsed: Option<Map<String, Value>> =
        decode_unique_json(body, JsonLimits::with_max_bytes(DEFAULT_JSON_MAX_BYTES))?;
    let Some(map) = parsed else {
        return Ok((None, 0));
    };
    for field in map.keys() {
        if !KEY_ROTATION_FIELDS.contains(&field.as_str()) {
            return Err(Problem::invalid(
                field.clone(),
                "Only cost budgets and overlap_seconds may accompany rotation.",
            ));
        }
    }
    let overlap = match map.get("overlap_seconds") {
        None => 0,
        Some(val) => {
            let secs = val
                .as_i64()
                .and_then(|n| i32::try_from(n).ok())
                .filter(|n| (0..=86_400).contains(n));
            secs.ok_or_else(|| {
                Problem::invalid("overlap_seconds", "Use 0\u{2013}86400 seconds of overlap.")
            })?
        }
    };
    Ok((Some(map), overlap))
}

pub async fn rotate_api_key(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
    body: Bytes,
) -> Result<RawReply, AccessError> {
    let (input, overlap) = decode_rotation_body(&meta.headers, &body)?;
    let headers = meta.headers.clone();
    let replay_input = input
        .as_ref()
        .map_or(Value::Null, |map| Value::Object(map.clone()));
    let state_for_apply = Arc::clone(&state);
    state
        .access()
        .mutate(
            &meta,
            &replay_input,
            move |tx, principal| {
                Box::pin(async move {
                    let key = lock_key(tx, principal, &id).await?;
                    if key.managed {
                        return Err(Problem::fail(
                            409,
                            "workload_managed",
                            "Workload principals do not have API secrets to rotate.",
                        )
                        .into());
                    }
                    Ok(key)
                })
            },
            move |tx, _principal, key| {
                Box::pin(async move {
                    key.ensure_live(&headers, "This key is already revoked.")?;
                    rotate_key_tx(&state_for_apply, tx, &key, input.as_ref(), overlap).await
                })
            },
        )
        .await
}

async fn rotate_key_tx(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    key: &StoredKey,
    input: Option<&Map<String, Value>>,
    overlap: i32,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let empty = Map::new();
    let patch = input.unwrap_or(&empty);
    let group = key.regrouped(tx, patch).await?;
    let overlap_until = overlap_previous_secret(tx, &key.id, overlap).await?;
    let policy = rebudget_policy(key, patch)?;
    let etag = new_uuid_v7();
    let (lookup, secret) = generate_api_key_secret();
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::ApiKey, &secret);
    let etag_uuid = Uuid::parse_str(&etag).map_err(|_| Problem::not_found())?;
    let key_uuid = Uuid::parse_str(&key.id).map_err(|_| Problem::not_found())?;
    let group_uuid = group
        .as_deref()
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.api_keys \
         SET limit_lookup_id = COALESCE(limit_lookup_id, lookup_id), \
             lookup_id = $1, digest = $2, etag = $3, rotated_at = now(), \
             policy = $4, budget_group_id = $5 \
         WHERE id = $6",
    )
    .bind(&lookup)
    .bind(digest.as_slice())
    .bind(etag_uuid)
    .bind(policy)
    .bind(group_uuid)
    .bind(key_uuid)
    .execute(&mut **tx)
    .await?;
    let generation = advance_authority(tx).await?;
    let body = json!({
        "id": key.id,
        "etag": etag,
        "lookup_id": lookup,
        "secret": secret,
        "runtime_generation": generation,
        "overlap_expires_at": overlap_until,
    });
    Ok((
        Reply::detail(body, etag),
        key_event("api_key.rotate", &key.id),
    ))
}

fn rebudget_policy(key: &StoredKey, patch: &Map<String, Value>) -> Result<Value, Problem> {
    let mut policy = key
        .policy
        .as_object()
        .cloned()
        .ok_or_else(|| Problem::invalid("policy", "Invalid cost budget."))?;
    for (field, value) in patch {
        if field != "budget_group_id" && field != "overlap_seconds" {
            policy.insert(field.clone(), value.clone());
        }
    }
    let parsed: StoredKeyPolicy = serde_json::from_value(Value::Object(policy))
        .map_err(|_| Problem::invalid("policy", "Invalid cost budget."))?;
    let validated = validate_and_normalize_key(
        KeyInput {
            name: key.name.clone(),
            policy: parsed,
            ..KeyInput::default()
        },
        false,
    )?;
    serde_json::to_value(&validated.policy)
        .map_err(|_| Problem::invalid("policy", "Invalid cost budget."))
}

async fn overlap_previous_secret(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    seconds: i32,
) -> Result<Option<DateTime<Utc>>, AccessError> {
    let key_uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "DELETE FROM olp.api_key_overlaps \
         WHERE api_key_id = $1 AND (expires_at <= now() OR $2 = 0)",
    )
    .bind(key_uuid)
    .bind(seconds)
    .execute(&mut **tx)
    .await?;
    if seconds == 0 {
        return Ok(None);
    }
    let count: i64 =
        sqlx::query_scalar("SELECT count(*) FROM olp.api_key_overlaps WHERE api_key_id = $1")
            .bind(key_uuid)
            .fetch_one(&mut **tx)
            .await?;
    if count >= 8 {
        return Err(Problem::fail(
            409,
            "key_overlap_limit",
            "Eight previous secrets are still active. Wait for an overlap to end, or rotate with zero overlap.",
        )
        .into());
    }
    let until: Option<DateTime<Utc>> = sqlx::query_scalar(
        "INSERT INTO olp.api_key_overlaps(lookup_id, api_key_id, digest, expires_at) \
         SELECT lookup_id, id, digest, LEAST(now() + make_interval(secs => $2), expires_at) \
         FROM olp.api_keys WHERE id = $1 RETURNING expires_at",
    )
    .bind(key_uuid)
    .bind(f64::from(seconds))
    .fetch_one(&mut **tx)
    .await?;
    Ok(until)
}
