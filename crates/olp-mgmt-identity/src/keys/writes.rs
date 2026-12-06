use std::sync::Arc;

use chrono::{DateTime, Utc};
use http::HeaderMap;
use olp_access::{
    AccessError, AuditEvent, Principal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match,
};
use olp_domain::ids::{self, new_uuid_v7};
use olp_domain::problem::Problem;
use olp_platform::secrets::DigestPurpose;
use serde_json::{Map, Value, json};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use super::policy::{
    KeyInput, StoredKeyPolicy, generate_api_key_secret, validate_and_normalize_key,
};
use super::refs::{
    added_key_agent_resources, check_budget_group, check_key_references,
    ensure_route_budget_accounts,
};
use crate::state::IdentityState;

const KEY_PATCH_FIELDS: [&str; 31] = [
    "run_limits",
    "allowed_toolsets",
    "allowed_agents",
    "regional_limits",
    "route_limits",
    "limit_template",
    "name",
    "scopes",
    "rotation_interval_days",
    "allowed_routes",
    "allowed_route_groups",
    "allowed_cidrs",
    "allowed_attribution_keys",
    "required_attribution_keys",
    "attribution_defaults",
    "requests_per_minute",
    "tokens_per_minute",
    "max_concurrency",
    "daily_cost_limit",
    "monthly_cost_limit",
    "weekly_cost_limit",
    "cost_basis",
    "expires_at",
    "budget_group_id",
    "allow_provider_state",
    "response_metadata",
    "forbid_response_cache",
    "end_user_source",
    "end_user_policy",
    "priority",
    "max_priority",
];

pub struct StoredKey {
    pub id: String,
    pub etag: String,
    pub name: String,
    pub policy: Value,
    pub document: Value,
    pub revoked: Option<DateTime<Utc>>,
    pub paused: Option<DateTime<Utc>>,
    pub expires: Option<DateTime<Utc>>,
    pub project: Option<String>,
    pub group: Option<String>,
    pub managed: bool,
}

type StoredKeyRow = (
    String,
    String,
    Value,
    Value,
    Option<DateTime<Utc>>,
    Option<String>,
    Option<String>,
    bool,
    Option<DateTime<Utc>>,
    Option<DateTime<Utc>>,
);

pub async fn lock_key(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    id: &str,
) -> Result<StoredKey, AccessError> {
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let row: StoredKeyRow = sqlx::query_as(
        "SELECT etag::text, name, policy, \
                policy || jsonb_build_object('name', name, 'expires_at', expires_at), \
                revoked_at, project_id::text, budget_group_id::text, \
                workload_issuer_id IS NOT NULL, paused_at, expires_at \
         FROM olp.api_keys WHERE id = $1 FOR UPDATE",
    )
    .bind(uuid)
    .fetch_one(&mut **tx)
    .await?;
    let key = StoredKey {
        id: id.to_owned(),
        etag: row.0,
        name: row.1,
        policy: row.2,
        document: row.3,
        revoked: row.4,
        project: row.5,
        group: row.6,
        managed: row.7,
        paused: row.8,
        expires: row.9,
    };
    principal.require_project(key.project.as_deref(), ProjectAccess::Change)?;
    Ok(key)
}

impl StoredKey {
    pub fn ensure_live(
        &self,
        headers: &HeaderMap,
        revoked_msg: &'static str,
    ) -> Result<(), Problem> {
        check_if_match(headers, &self.etag)?;
        if self.revoked.is_some() {
            return Err(Problem::fail(409, "api_key_revoked", revoked_msg));
        }
        Ok(())
    }

    pub async fn regrouped(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        patch: &Map<String, Value>,
    ) -> Result<Option<String>, AccessError> {
        let Some(raw) = patch.get("budget_group_id") else {
            return Ok(self.group.clone());
        };
        let group: Option<String> = serde_json::from_value(raw.clone())
            .map_err(|_| Problem::invalid("budget_group_id", "Use a budget group UUID or null."))?;
        resolve_budget_group(tx, group.as_deref(), self.project.as_deref()).await
    }

    fn patched(&self, patch: &Map<String, Value>) -> Result<(KeyInput, StoredKeyPolicy), Problem> {
        let mut merged = self
            .document
            .as_object()
            .cloned()
            .ok_or_else(|| Problem::invalid("policy", "Invalid policy value."))?;
        let previous: StoredKeyPolicy = serde_json::from_value(self.document.clone())
            .map_err(|_| Problem::invalid("policy", "Invalid policy value."))?;
        for (k, v) in patch {
            merged.insert(k.clone(), v.clone());
        }
        let input: KeyInput = serde_json::from_value(Value::Object(merged))
            .map_err(|_| Problem::invalid("policy", "Invalid policy value."))?;
        let expiration_changed = patch.contains_key("expires_at");
        let normalized = validate_and_normalize_key(input, expiration_changed)?;
        Ok((normalized, previous))
    }
}

async fn resolve_budget_group(
    tx: &mut Transaction<'_, Postgres>,
    group: Option<&str>,
    project: Option<&str>,
) -> Result<Option<String>, AccessError> {
    let Some(raw) = group else {
        check_budget_group(&mut **tx, None, project).await?;
        return Ok(None);
    };
    let parsed = ids::parse(raw)?;
    check_budget_group(&mut **tx, Some(&parsed), project).await?;
    Ok(Some(parsed))
}

pub fn key_event(action: &str, id: &str) -> AuditEvent {
    AuditEvent::success(action, "api_key", id)
}

pub async fn create_api_key(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    mut input: KeyInput,
) -> Result<RawReply, AccessError> {
    let project = ids::parse_project(input.project_id.as_deref())?;
    input.project_id.clone_from(&project);
    let state_for_lock = Arc::clone(&state);
    let state_for_apply = Arc::clone(&state);
    let project_for_lock = project.clone();
    let input_for_apply = input.clone();
    state
        .access()
        .mutate(
            &meta,
            &input,
            move |tx, principal| {
                Box::pin(async move {
                    state_for_lock
                        .access()
                        .require_project(&mut **tx, principal, project_for_lock.as_deref())
                        .await
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    insert_key(&state_for_apply, tx, principal, input_for_apply).await
                })
            },
        )
        .await
}

async fn insert_key(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    requested: KeyInput,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let input = validate_and_normalize_key(requested, true)?;
    let group = resolve_budget_group(
        tx,
        input.budget_group_id.as_deref(),
        input.project_id.as_deref(),
    )
    .await?;
    let agent_resources = input.policy.to_agent_resources_policy();
    check_key_references(
        tx,
        &input.policy,
        &agent_resources,
        input.project_id.as_deref(),
    )
    .await?;
    let id = new_uuid_v7();
    let etag = new_uuid_v7();
    let (lookup, secret) = generate_api_key_secret();
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::ApiKey, &secret);
    let policy = serde_json::to_value(&input.policy)
        .map_err(|_| AccessError::Unexpected("policy_encode_failed"))?;
    let key_uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let creator_uuid = Uuid::parse_str(principal.user_id()).map_err(|_| Problem::not_found())?;
    let project_uuid = input
        .project_id
        .as_deref()
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    let group_uuid = group
        .as_deref()
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    let etag_uuid = Uuid::parse_str(&etag).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.api_keys(\
             id, lookup_id, digest, name, created_by, project_id, budget_group_id, \
             policy, etag, expires_at\
         ) VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)",
    )
    .bind(key_uuid)
    .bind(&lookup)
    .bind(digest.as_slice())
    .bind(input.name.trim())
    .bind(creator_uuid)
    .bind(project_uuid)
    .bind(group_uuid)
    .bind(policy)
    .bind(etag_uuid)
    .bind(input.policy.expires_at)
    .execute(&mut **tx)
    .await?;
    ensure_route_budget_accounts(tx, &id, &input.policy.route_limits).await?;
    let generation = advance_authority(tx).await?;
    let body = json!({
        "id": id,
        "lookup_id": lookup,
        "secret": secret,
        "runtime_generation": generation,
    });
    let reply = Reply::created(body)
        .with_etag(etag)
        .with_location(format!("/api/v1/api-keys/{id}"));
    Ok((reply, key_event("api_key.create", &id)))
}

pub fn validate_key_patch(patch: &Map<String, Value>) -> Result<(), Problem> {
    for (field, value) in patch {
        if !KEY_PATCH_FIELDS.contains(&field.as_str()) {
            return Err(Problem::invalid(field.clone(), "Unknown policy field."));
        }
        if value.is_null() && matches!(field.as_str(), "name" | "scopes" | "allowed_routes") {
            return Err(Problem::invalid(
                field.clone(),
                "This field cannot be null.",
            ));
        }
    }
    Ok(())
}

pub async fn update_api_key(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
    patch: Option<Map<String, Value>>,
) -> Result<RawReply, AccessError> {
    let Some(patch) = patch else {
        return Err(Problem::invalid("policy", "Send a policy object.").into());
    };
    validate_key_patch(&patch)?;
    let headers = meta.headers.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let key = lock_key(tx, principal, &id).await?;
                    if key.managed {
                        return Err(Problem::fail(
                            409,
                            "workload_managed",
                            "Edit this principal's workload issuer mapping instead.",
                        )
                        .into());
                    }
                    key.ensure_live(&headers, "A revoked key cannot be edited.")?;
                    Ok(key)
                })
            },
            move |tx, _principal, key| Box::pin(async move { patch_key(tx, &key, &patch).await }),
        )
        .await
}

async fn patch_key(
    tx: &mut Transaction<'_, Postgres>,
    key: &StoredKey,
    patch: &Map<String, Value>,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let (input, previous) = key.patched(patch)?;
    let group = key.regrouped(tx, patch).await?;
    let added = added_key_agent_resources(
        &input.policy.to_agent_resources_policy(),
        &previous.to_agent_resources_policy(),
    );
    check_key_references(tx, &input.policy, &added, key.project.as_deref()).await?;
    let policy = serde_json::to_value(&input.policy)
        .map_err(|_| AccessError::Unexpected("policy_encode_failed"))?;
    let etag = new_uuid_v7();
    let etag_uuid = Uuid::parse_str(&etag).map_err(|_| Problem::not_found())?;
    let key_uuid = Uuid::parse_str(&key.id).map_err(|_| Problem::not_found())?;
    let group_uuid = group
        .as_deref()
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.api_keys \
         SET name = $1, policy = $2, expires_at = $3, budget_group_id = $4, etag = $5 \
         WHERE id = $6",
    )
    .bind(input.name.trim())
    .bind(policy)
    .bind(input.policy.expires_at)
    .bind(group_uuid)
    .bind(etag_uuid)
    .bind(key_uuid)
    .execute(&mut **tx)
    .await?;
    ensure_route_budget_accounts(tx, &key.id, &input.policy.route_limits).await?;
    let generation = advance_authority(tx).await?;
    let body = json!({
        "etag": etag,
        "runtime_generation": generation,
    });
    Ok((
        Reply::detail(body, etag),
        key_event("api_key.update", &key.id),
    ))
}

pub async fn revoke_api_key(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
) -> Result<RawReply, AccessError> {
    let headers = meta.headers.clone();
    let id_for_apply = id.clone();
    state
        .access()
        .mutate(
            &meta,
            &Value::Null,
            move |tx, principal| Box::pin(async move { lock_key(tx, principal, &id).await }),
            move |tx, _principal, key| {
                Box::pin(async move {
                    key.ensure_live(&headers, "This key is already revoked.")?;
                    let etag = new_uuid_v7();
                    let etag_uuid = Uuid::parse_str(&etag).map_err(|_| Problem::not_found())?;
                    let key_uuid =
                        Uuid::parse_str(&id_for_apply).map_err(|_| Problem::not_found())?;
                    sqlx::query(
                        "UPDATE olp.api_keys SET revoked_at = now(), etag = $1 WHERE id = $2",
                    )
                    .bind(etag_uuid)
                    .bind(key_uuid)
                    .execute(&mut **tx)
                    .await?;
                    let generation = advance_authority(tx).await?;
                    Ok((
                        Reply::detail(generation, etag),
                        key_event("api_key.revoke", &id_for_apply),
                    ))
                })
            },
        )
        .await
}
