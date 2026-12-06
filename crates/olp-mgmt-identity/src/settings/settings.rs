use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, Operation, Principal, RawReply, Reply, RequestMeta, check_if_match,
};
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use sqlx::{Postgres, Transaction};
use url::Url;
use uuid::Uuid;

use crate::settings::installation_budget::validate_budget_time_zone;
use crate::shared::ensure_usable_owner;
use crate::state::IdentityState;

const DEFAULT_INSTALLATION_SETTINGS: &[(&str, &str)] = &[
    ("retention.requests_days", "30"),
    ("trace_url_template", ""),
    ("retention.usage_days", "90"),
    ("retention.audit_days", "365"),
    ("limits.valkey_unavailable", "fail_closed"),
    ("budgets.time_zone", "UTC"),
    ("guardrails.stream_window_bytes", "65536"),
    ("auth.mfa_required", "false"),
    ("auth.local_login_enabled", "true"),
];

const LIST_SETTINGS_SQL: &str = "\
SELECT to_jsonb(s) || CASE WHEN s.key = 'budgets.time_zone' \
    THEN jsonb_build_object('calendar', olp.budget_calendar_status(now())) \
    ELSE '{}'::jsonb END \
FROM olp.settings s ORDER BY key";

const GET_SETTING_SQL: &str = "\
SELECT to_jsonb(s) || CASE WHEN s.key = 'budgets.time_zone' \
    THEN jsonb_build_object('calendar', olp.budget_calendar_status(now())) \
    ELSE '{}'::jsonb END, \
    etag::text \
FROM olp.settings s WHERE key = $1";

const READ_SETTING_JSON_SQL: &str = "\
SELECT to_jsonb(s) || CASE WHEN s.key = 'budgets.time_zone' \
    THEN jsonb_build_object('calendar', olp.budget_calendar_status(now())) \
    ELSE '{}'::jsonb END \
FROM olp.settings s WHERE key = $1";

#[derive(Debug, Clone, Serialize)]
pub struct SettingsListResponse {
    pub items: Vec<Value>,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UpdateSettingInput {
    #[serde(default)]
    pub value: String,
}

pub async fn seed_defaults(
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
) -> Result<(), AccessError> {
    let user_uuid =
        Uuid::parse_str(user_id).map_err(|_| AccessError::Unexpected("invalid_seed_user_id"))?;
    for &(key, value) in DEFAULT_INSTALLATION_SETTINGS {
        sqlx::query(
            "INSERT INTO olp.settings(key, value, etag, updated_by) VALUES($1, $2, $3, $4)",
        )
        .bind(key)
        .bind(value)
        .bind(Uuid::now_v7())
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    }
    Ok(())
}

pub async fn set_local_mfa_required(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    required: bool,
) -> Result<(), AccessError> {
    let current: String = sqlx::query_scalar(
        "SELECT value FROM olp.settings WHERE key = 'auth.mfa_required' FOR UPDATE",
    )
    .fetch_one(&mut **tx)
    .await?;
    let desired = if required { "true" } else { "false" };
    if current == desired {
        return Ok(());
    }
    principal.authorize(Operation::Access)?;
    let user_uuid = Uuid::parse_str(principal.user_id())
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(
        "UPDATE olp.settings SET value = $1, etag = $2, updated_by = $3, updated_at = now() \
         WHERE key = 'auth.mfa_required'",
    )
    .bind(desired)
    .bind(Uuid::now_v7())
    .bind(user_uuid)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub fn validate_trace_url_template(value: &str) -> bool {
    const PLACEHOLDER: &str = "{trace_id}";
    if value.is_empty() {
        return true;
    }
    if !value.contains(PLACEHOLDER) {
        return false;
    }
    let resolved = value.replace(PLACEHOLDER, "0123456789abcdef0123456789abcdef");
    if resolved
        .chars()
        .any(|c| matches!(c, '{' | '}' | '\\' | ' ' | '\t' | '\r' | '\n'))
    {
        return false;
    }
    let Some(after_scheme) = resolved.strip_prefix("https://") else {
        return false;
    };
    let authority = after_scheme
        .split(['/', '?', '#'])
        .next()
        .unwrap_or_default();
    if authority.is_empty() || authority.contains('@') {
        return false;
    }
    let Ok(parsed) = Url::parse(&resolved) else {
        return false;
    };
    parsed.scheme() == "https"
        && parsed.host_str().is_some_and(|h| !h.is_empty())
        && parsed.username().is_empty()
        && parsed.password().is_none()
}

pub fn validate_setting_value(key: &str, value: &str) -> Result<(), Problem> {
    match key {
        "trace_url_template" => {
            if !validate_trace_url_template(value) {
                return Err(Problem::invalid(
                    "value",
                    "Use an HTTPS URL with {trace_id}, or leave it empty.",
                ));
            }
        }
        "retention.requests_days" | "retention.usage_days" | "retention.audit_days" => {
            let parsed = value.parse::<i64>().ok();
            if !parsed.is_some_and(|n| (1..=3650).contains(&n)) {
                return Err(Problem::invalid("value", "Use an integer from 1 to 3650."));
            }
        }
        "guardrails.stream_window_bytes" => {
            let parsed = value.parse::<i64>().ok();
            if !parsed.is_some_and(|n| (256..=(1 << 20)).contains(&n)) {
                return Err(Problem::invalid(
                    "value",
                    "Use a byte window between 256 and 1048576.",
                ));
            }
        }
        "budgets.time_zone" => {
            validate_budget_time_zone(value)?;
        }
        "limits.valkey_unavailable" => {
            if value != "fail_open" && value != "fail_closed" {
                return Err(Problem::invalid("value", "Use fail_open or fail_closed."));
            }
        }
        "auth.local_login_enabled" | "auth.mfa_required" => {
            if value != "true" && value != "false" {
                return Err(Problem::invalid("value", "Use true or false."));
            }
        }
        _ => {
            return Err(Problem::fail(
                404,
                "not_found",
                "This setting does not exist.",
            ));
        }
    }
    Ok(())
}

pub async fn list_settings(
    state: Arc<IdentityState>,
) -> Result<Reply<SettingsListResponse>, AccessError> {
    let items: Vec<Value> = sqlx::query_scalar(LIST_SETTINGS_SQL)
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(SettingsListResponse { items }))
}

pub async fn get_setting(
    state: Arc<IdentityState>,
    key: String,
) -> Result<Reply<Value>, AccessError> {
    let (data, etag): (Value, String) = sqlx::query_as(GET_SETTING_SQL)
        .bind(&key)
        .fetch_one(state.access().pool())
        .await?;
    Ok(Reply::detail(data, etag))
}

pub async fn update_setting(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    key: String,
    input: UpdateSettingInput,
) -> Result<RawReply, AccessError> {
    validate_setting_value(&key, &input.value)?;
    let key_lock = key.clone();
    let meta_lock = meta.clone();
    let state_apply = Arc::clone(&state);
    let value = input.value;
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(
                    async move { setting_changeable(tx, &meta_lock, principal, &key_lock).await },
                )
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    let reply = store_setting(&state_apply, tx, principal, &key, &value).await?;
                    Ok((reply, AuditEvent::success("setting.update", "setting", key)))
                })
            },
        )
        .await
}

async fn setting_changeable(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    principal: &Principal,
    key: &str,
) -> Result<(), AccessError> {
    let required_op = match key {
        "auth.local_login_enabled" => Some(Operation::LocalLogin),
        "auth.mfa_required" => Some(Operation::Access),
        _ => None,
    };
    if let Some(op) = required_op {
        principal.authorize(op)?;
    }
    let etag: String =
        sqlx::query_scalar("SELECT etag::text FROM olp.settings WHERE key = $1 FOR UPDATE")
            .bind(key)
            .fetch_one(&mut **tx)
            .await?;
    check_if_match(&meta.headers, &etag)?;
    Ok(())
}

async fn store_setting(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    key: &str,
    value: &str,
) -> Result<Reply<Value>, AccessError> {
    if key == "budgets.time_zone" {
        sqlx::query("SELECT olp.schedule_budget_zone($1, now())")
            .bind(value)
            .execute(&mut **tx)
            .await?;
    }
    let etag = Uuid::now_v7();
    let user_uuid = Uuid::parse_str(principal.user_id())
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(
        "UPDATE olp.settings SET value = $1, etag = $2, updated_by = $3, updated_at = now() \
         WHERE key = $4",
    )
    .bind(value)
    .bind(etag)
    .bind(user_uuid)
    .bind(key)
    .execute(&mut **tx)
    .await?;
    if key == "auth.local_login_enabled" {
        ensure_usable_owner(tx, state.access().local_login_disabled()).await?;
    }
    if key == "guardrails.stream_window_bytes"
        && state
            .publish_runtime(tx, principal.user_id())
            .await
            .is_err()
    {
        return Err(Problem::invalid(
            "value",
            "The window is incompatible with published guardrails.",
        )
        .into());
    }
    let data: Value = sqlx::query_scalar(READ_SETTING_JSON_SQL)
        .bind(key)
        .fetch_one(&mut **tx)
        .await?;
    Ok(Reply::detail(data, etag.to_string()))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_trace_url_templates() {
        for valid in [
            "",
            "https://traces.example.test/view?trace={trace_id}",
            "https://traces.example.test/#/trace/{trace_id}",
            "https://traces.example.test:65535/{trace_id}",
        ] {
            assert!(
                validate_trace_url_template(valid),
                "refused template {valid:?}"
            );
        }
        for invalid in [
            "http://traces.example.test/{trace_id}",
            "https://traces.example.test",
            "https:///{trace_id}",
            "https://user:secret@example.test/{trace_id}",
            "https://@example.test/{trace_id}",
            "https://traces.example.test/{trace_id}/{request_id}",
            "https://traces.example.test:65536/{trace_id}",
        ] {
            assert!(
                !validate_trace_url_template(invalid),
                "accepted template {invalid:?}"
            );
        }
    }

    #[test]
    fn validates_setting_values_by_key() {
        assert!(validate_setting_value("retention.requests_days", "30").is_ok());
        assert!(validate_setting_value("retention.requests_days", "0").is_err());
        assert!(validate_setting_value("retention.usage_days", "3651").is_err());
        assert!(validate_setting_value("guardrails.stream_window_bytes", "256").is_ok());
        assert!(validate_setting_value("guardrails.stream_window_bytes", "255").is_err());
        assert!(validate_setting_value("limits.valkey_unavailable", "fail_open").is_ok());
        assert!(validate_setting_value("limits.valkey_unavailable", "other").is_err());
        assert!(validate_setting_value("auth.mfa_required", "true").is_ok());
        assert!(validate_setting_value("auth.local_login_enabled", "yes").is_err());
        assert_eq!(
            validate_setting_value("unknown.key", "x")
                .expect_err("unknown")
                .status,
            404
        );
    }
}
