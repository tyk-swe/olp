use olp_domain::code::{Adapter, validate_models};
use olp_domain::ids;
use olp_domain::problem::{self, Problem};
use serde::{Deserialize, Serialize};
use sqlx::{AssertSqlSafe, Executor, Postgres, Row, Transaction};

use crate::contract::adapter_str;
use crate::cycle::parse_cycle_anchor;
use crate::plans::{QWEN_TOKEN_PLAN_CN_PROFILE, QWEN_TOKEN_PLAN_PROFILE};
use crate::sessions::{LIVE_GRANT_CONDITION, SessionError, account_list_query, sql_adapter};

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AccountSettings {
    pub name: String,
    pub enabled: bool,
    pub models: Vec<String>,
    pub extra_usage_enabled: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cycle_anchor: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_concurrency: Option<i32>,
}

impl AccountSettings {
    pub fn validate(&self) -> Result<(), Problem> {
        problem::validate_text("name", &self.name, 100)?;
        if let Err(err) = validate_models(&self.models) {
            return Err(Problem::invalid("models", err));
        }
        if self.max_concurrency.is_some_and(|cap| cap < 1) {
            return Err(Problem::invalid(
                "max_concurrency",
                "Set a positive generation limit or leave it unset.",
            ));
        }
        if let Some(anchor) = &self.cycle_anchor
            && parse_cycle_anchor(anchor).is_none()
        {
            return Err(Problem::invalid(
                "cycle_anchor",
                "Use a calendar date as the subscription cycle anchor.",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AccountInput {
    pub project_id: String,
    pub provider_id: String,
    pub credential_id: String,
    #[serde(flatten)]
    pub settings: AccountSettings,
}

impl AccountInput {
    pub fn validated(&self) -> Result<Self, Problem> {
        let project_id = ids::parse(&self.project_id)
            .map_err(|_| Problem::invalid("project_id", "Invalid project identifier."))?;
        let provider_id = ids::parse(&self.provider_id)
            .map_err(|_| Problem::invalid("provider_id", "Invalid provider identifier."))?;
        let credential_id = ids::parse(&self.credential_id)
            .map_err(|_| Problem::invalid("credential_id", "Invalid credential identifier."))?;
        self.settings.validate()?;
        Ok(Self {
            project_id,
            provider_id,
            credential_id,
            settings: self.settings.clone(),
        })
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AccountSummary {
    pub id: String,
    pub project: String,
    pub provider: String,
    pub settings: AccountSettings,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GrantedAccount {
    pub provider_id: String,
    pub principal: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AccountProfile {
    pub project_id: String,
    pub kind: String,
    pub auth_mode: String,
    pub profile_id: String,
}

pub async fn read_accounts<'e, E>(executor: E) -> Result<Vec<AccountSummary>, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let rows = sqlx::query(
        "SELECT a.id::text,p.name,v.name,a.name,a.enabled,a.models,a.extra_usage_enabled,a.cycle_anchor::text,a.max_concurrency \
        FROM olp.code_accounts a JOIN olp.projects p ON p.id=a.project_id JOIN olp.providers v ON v.id=a.provider_id",
    )
    .fetch_all(executor)
    .await?;
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        let models_json: serde_json::Value = row.try_get(5)?;
        out.push(AccountSummary {
            id: row.try_get(0)?,
            project: row.try_get(1)?,
            provider: row.try_get(2)?,
            settings: AccountSettings {
                name: row.try_get(3)?,
                enabled: row.try_get(4)?,
                models: serde_json::from_value(models_json)?,
                extra_usage_enabled: row.try_get(6)?,
                cycle_anchor: row.try_get(7)?,
                max_concurrency: row.try_get(8)?,
            },
        });
    }
    Ok(out)
}

pub async fn account_ids<'e, E>(
    executor: E,
    project_id: &str,
    provider_id: &str,
    principal: &str,
) -> Result<Vec<String>, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let ids = sqlx::query_scalar(
        "SELECT id::text FROM olp.code_accounts WHERE project_id=$1::uuid AND provider_id=$2::uuid AND principal=$3",
    )
    .bind(project_id)
    .bind(provider_id)
    .bind(principal)
    .fetch_all(executor)
    .await?;
    Ok(ids)
}

pub async fn read_account_input<'e, E>(executor: E, id: &str) -> Result<AccountInput, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let row = sqlx::query(
        "SELECT project_id::text,provider_id::text,credential_id::text,name,enabled,models,extra_usage_enabled,cycle_anchor::text,max_concurrency FROM olp.code_accounts WHERE id=$1::uuid",
    )
    .bind(id)
    .fetch_one(executor)
    .await?;
    let models_json: serde_json::Value = row.try_get(5)?;
    Ok(AccountInput {
        project_id: row.try_get(0)?,
        provider_id: row.try_get(1)?,
        credential_id: row.try_get(2)?,
        settings: AccountSettings {
            name: row.try_get(3)?,
            enabled: row.try_get(4)?,
            models: serde_json::from_value(models_json)?,
            extra_usage_enabled: row.try_get(6)?,
            cycle_anchor: row.try_get(7)?,
            max_concurrency: row.try_get(8)?,
        },
    })
}

pub async fn read_granted<'e, E>(
    executor: E,
    provider_name: &str,
    project_id: &str,
    credential_id: &str,
) -> Result<Option<GrantedAccount>, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let query = format!(
        "SELECT p.id::text,c.principal FROM olp.providers p JOIN olp.provider_credentials c ON c.provider_id=p.id JOIN olp.provider_grants g ON g.credential_id=c.id \
        WHERE lower(p.name)=lower($1) AND p.project_id=$2::uuid AND c.id=$3::uuid AND c.principal<>'' AND c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION}"
    );
    let maybe_row: Option<(String, String)> = sqlx::query_as(AssertSqlSafe(query))
        .bind(provider_name)
        .bind(project_id)
        .bind(credential_id)
        .fetch_optional(executor)
        .await?;
    Ok(maybe_row.map(|(provider_id, principal)| GrantedAccount {
        provider_id,
        principal,
    }))
}

pub async fn read_project_etag(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
) -> Result<(String, String), SessionError> {
    let row: (String, String) = sqlx::query_as(
        "SELECT project_id::text,etag::text FROM olp.code_accounts WHERE id=$1::uuid",
    )
    .bind(id)
    .fetch_one(&mut **tx)
    .await?;
    Ok(row)
}

pub async fn set_draining(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    draining: bool,
    etag: &str,
) -> Result<serde_json::Value, SessionError> {
    sqlx::query("UPDATE olp.code_accounts SET draining=$2,etag=$3::uuid WHERE id=$1::uuid")
        .bind(id)
        .bind(draining)
        .bind(etag)
        .execute(&mut **tx)
        .await?;
    let query = format!("{} WHERE x.id=$1::uuid", account_list_query());
    let body: serde_json::Value = sqlx::query_scalar(AssertSqlSafe(query))
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    Ok(body)
}

pub async fn read_profile(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
) -> Result<AccountProfile, SessionError> {
    let (project_id, kind, auth_mode, profile_id): (
        String,
        Option<String>,
        Option<String>,
        Option<String>,
    ) = sqlx::query_as(
        "SELECT a.project_id::text,p.configuration->>'kind',p.configuration->>'auth_mode',p.configuration->>'profile_id' \
        FROM olp.code_accounts a JOIN olp.providers p ON p.id=a.provider_id WHERE a.id=$1::uuid",
    )
    .bind(id)
    .fetch_one(&mut **tx)
    .await?;
    Ok(AccountProfile {
        project_id,
        kind: kind.unwrap_or_default(),
        auth_mode: auth_mode.unwrap_or_default(),
        profile_id: profile_id.unwrap_or_default(),
    })
}

pub async fn request_allowance_read(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
) -> Result<serde_json::Value, SessionError> {
    sqlx::query("UPDATE olp.code_accounts SET allowance_read_requested_at=now() WHERE id=$1::uuid")
        .bind(id)
        .execute(&mut **tx)
        .await?;
    let query = format!("{} WHERE x.id=$1::uuid", account_list_query());
    let body: serde_json::Value = sqlx::query_scalar(AssertSqlSafe(query))
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    Ok(body)
}

#[allow(
    clippy::too_many_arguments,
    reason = "persists a validated account upsert without depending on olp-access principal types"
)]
pub async fn save_account(
    tx: &mut Transaction<'_, Postgres>,
    created_by: &str,
    id: &str,
    etag: &str,
    input: &AccountInput,
    existing: bool,
) -> Result<serde_json::Value, SessionError> {
    let validated = input.validated()?;
    let lookup_sql = format!(
        "SELECT c.principal,{},p.configuration->>'profile_id' FROM olp.provider_credentials c \
        JOIN olp.providers p ON p.id=c.provider_id JOIN olp.provider_grants g ON g.credential_id=c.id \
        WHERE p.id=$1::uuid AND p.project_id=$2::uuid AND c.id=$3::uuid AND (NOT $4 OR (c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION}))",
        sql_adapter("p.configuration")
    );
    let (principal, adapter, profile_id): (String, Option<String>, Option<String>) =
        sqlx::query_as(AssertSqlSafe(lookup_sql))
            .bind(&validated.provider_id)
            .bind(&validated.project_id)
            .bind(&validated.credential_id)
            .bind(validated.settings.enabled)
            .fetch_one(&mut **tx)
            .await?;
    if principal.is_empty() {
        return Err(Problem::invalid(
            "credential_id",
            "Enrollment must establish an upstream principal.",
        )
        .into());
    }
    if validated.settings.extra_usage_enabled.is_some()
        && adapter.as_deref() != Some(adapter_str(Adapter::KimiCode))
    {
        return Err(Problem::invalid(
            "extra_usage_enabled",
            "Extra Usage applies only to Kimi Code accounts.",
        )
        .into());
    }
    if validated.settings.cycle_anchor.is_some()
        && !matches!(
            profile_id.as_deref(),
            Some(QWEN_TOKEN_PLAN_PROFILE | QWEN_TOKEN_PLAN_CN_PROFILE)
        )
    {
        return Err(Problem::invalid(
            "cycle_anchor",
            "A cycle anchor applies only to Qwen Token Plan accounts.",
        )
        .into());
    }
    if existing {
        let (old_principal, old_provider): (String, String) = sqlx::query_as(
            "SELECT principal,provider_id::text FROM olp.code_accounts WHERE id=$1::uuid",
        )
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
        if old_principal != principal || old_provider != validated.provider_id {
            return Err(Problem::invalid(
                "credential_id",
                "Account identity cannot change during credential rotation.",
            )
            .into());
        }
    }
    let models_json = serde_json::to_value(&validated.settings.models)?;
    sqlx::query(
        "INSERT INTO olp.code_accounts(id,project_id,provider_id,credential_id,principal,name,enabled,models,extra_usage_enabled,etag,created_by,cycle_anchor,max_concurrency) \
        VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7,$8,$9,$10::uuid,$11::uuid,$12::date,$13) \
        ON CONFLICT(id) DO UPDATE SET credential_id=excluded.credential_id,name=excluded.name,enabled=excluded.enabled,models=excluded.models,extra_usage_enabled=excluded.extra_usage_enabled,etag=excluded.etag,cycle_anchor=excluded.cycle_anchor,max_concurrency=excluded.max_concurrency,\
        health=CASE WHEN code_accounts.credential_id<>excluded.credential_id THEN 'unknown' ELSE code_accounts.health END,\
        health_observed_at=CASE WHEN code_accounts.credential_id<>excluded.credential_id THEN NULL ELSE code_accounts.health_observed_at END,\
        unavailable_until=CASE WHEN code_accounts.credential_id<>excluded.credential_id THEN NULL ELSE code_accounts.unavailable_until END",
    )
    .bind(id)
    .bind(&validated.project_id)
    .bind(&validated.provider_id)
    .bind(&validated.credential_id)
    .bind(&principal)
    .bind(&validated.settings.name)
    .bind(validated.settings.enabled)
    .bind(models_json)
    .bind(validated.settings.extra_usage_enabled)
    .bind(etag)
    .bind(created_by)
    .bind(validated.settings.cycle_anchor.as_deref())
    .bind(validated.settings.max_concurrency)
    .execute(&mut **tx)
    .await?;
    let select = format!("{} WHERE x.id=$1::uuid", account_list_query());
    let body: serde_json::Value = sqlx::query_scalar(AssertSqlSafe(select))
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    Ok(body)
}
