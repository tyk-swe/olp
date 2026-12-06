use chrono::{DateTime, Utc};
use olp_access::{AccessError, AccessServer, Actor, Principal, RequestMeta, User, audit_record};
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, KeyRing, SealPurpose, SecretError};
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::{oidc, saml};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SessionAuth {
    pub method: String,
    pub mfa: bool,
}

impl SessionAuth {
    pub fn local(mfa: bool) -> Self {
        Self {
            method: "local".to_owned(),
            mfa,
        }
    }

    pub fn oidc() -> Self {
        Self {
            method: "oidc".to_owned(),
            mfa: false,
        }
    }

    pub fn saml() -> Self {
        Self {
            method: "saml".to_owned(),
            mfa: false,
        }
    }
}

pub type UserRow = (
    String,
    String,
    String,
    String,
    bool,
    String,
    String,
    DateTime<Utc>,
    DateTime<Utc>,
);

pub fn user_from_row(row: UserRow) -> User {
    User {
        id: row.0,
        email: row.1,
        display_name: row.2,
        role: row.3,
        active: row.4,
        access_scope: row.5,
        etag: row.6,
        created_at: row.7,
        updated_at: row.8,
    }
}

const LOAD_USER_SQL: &str = "\
SELECT u.id::text, u.email, u.display_name, u.role, u.active, u.access_scope, \
       u.etag::text, u.created_at, u.updated_at \
FROM olp.users u WHERE u.id = $1";

pub async fn load_user<'e, E>(executor: E, user_id: &str) -> Result<User, AccessError>
where
    E: PgExecutor<'e>,
{
    let uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let row: UserRow = sqlx::query_as(LOAD_USER_SQL)
        .bind(uuid)
        .fetch_one(executor)
        .await?;
    Ok(user_from_row(row))
}

pub async fn admit_auth(
    server: &AccessServer,
    meta: &RequestMeta,
    action: &str,
    target: &str,
) -> Result<(), AccessError> {
    let source = &meta.client_ip;
    let source_limit = if action == "invitation" {
        30_i32
    } else {
        60_i32
    };
    let mut buckets: Vec<(String, i32)> = vec![
        ("global".to_owned(), 10_000),
        (format!("source:{source}"), source_limit),
    ];
    if !target.is_empty() {
        buckets.push((format!("target:{source}:{target}"), 5));
        buckets.push((format!("account:{target}"), 30));
    }

    let mut admitted = true;
    let mut tx = server.pool().begin().await?;
    for (key, limit) in &buckets {
        let digest = server.auth_key().digest(DigestPurpose::Admission, key);
        let count: i32 = sqlx::query_scalar(
            "INSERT INTO olp.auth_admission(action, digest, attempts) VALUES($1, $2, 1) \
             ON CONFLICT(action, digest) DO UPDATE SET \
                 attempts = CASE WHEN auth_admission.window_started_at <= now() - interval '1 minute' \
                                 THEN 1 ELSE LEAST(auth_admission.attempts + 1, $3 + 1) END, \
                 window_started_at = CASE WHEN auth_admission.window_started_at <= now() - interval '1 minute' \
                                          THEN now() ELSE auth_admission.window_started_at END \
             RETURNING attempts",
        )
        .bind(action)
        .bind(digest.as_slice())
        .bind(*limit)
        .fetch_one(&mut *tx)
        .await?;
        if count > *limit {
            admitted = false;
            break;
        }
    }
    sqlx::query(
        "DELETE FROM olp.auth_admission WHERE ctid IN ( \
             SELECT ctid FROM olp.auth_admission \
             WHERE window_started_at < now() - interval '10 minutes' LIMIT 1000 \
         )",
    )
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    if !admitted {
        return Err(Problem::fail(
            429,
            "authentication_rate_limited",
            "Too many attempts. Try again in a minute.",
        )
        .into());
    }
    Ok(())
}

pub async fn is_local_login_enabled<'e, E>(
    server: &AccessServer,
    executor: E,
) -> Result<bool, AccessError>
where
    E: PgExecutor<'e>,
{
    let enabled: bool = sqlx::query_scalar(
        "SELECT COALESCE((SELECT value = 'true' FROM olp.settings WHERE key = 'auth.local_login_enabled'), true)",
    )
    .fetch_one(executor)
    .await?;
    Ok(enabled && !server.local_login_disabled())
}

pub async fn session_strength<'e, E>(
    executor: E,
    session_id: &str,
) -> Result<SessionAuth, AccessError>
where
    E: PgExecutor<'e>,
{
    let uuid = Uuid::parse_str(session_id).map_err(|_| Problem::not_found())?;
    let (method, mfa): (String, bool) =
        sqlx::query_as("SELECT auth_method, mfa_verified FROM olp.sessions WHERE id = $1")
            .bind(uuid)
            .fetch_one(executor)
            .await?;
    Ok(SessionAuth { method, mfa })
}

pub async fn mfa_configured<'e, E>(executor: E, user_id: &str) -> Result<bool, AccessError>
where
    E: PgExecutor<'e>,
{
    let uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let enabled: bool =
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.mfa_factors WHERE user_id = $1)")
            .bind(uuid)
            .fetch_one(executor)
            .await?;
    Ok(enabled)
}

pub async fn read_local_mfa_required<'e, E>(executor: E) -> Result<bool, AccessError>
where
    E: PgExecutor<'e>,
{
    let value: String = sqlx::query_scalar(
        "SELECT COALESCE((SELECT value FROM olp.settings WHERE key = 'auth.mfa_required'), 'false')",
    )
    .fetch_one(executor)
    .await?;
    match value.as_str() {
        "true" => Ok(true),
        "false" => Ok(false),
        _ => Err(AccessError::Unexpected("invalid_local_mfa_policy")),
    }
}

pub async fn retire_issued_invitations(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    issuer: &str,
    actor: &Actor,
    revoked_by: &str,
) -> Result<(), AccessError> {
    let issuer_uuid = Uuid::parse_str(issuer).map_err(|_| Problem::not_found())?;
    let revoker_uuid = if revoked_by.is_empty() {
        None
    } else {
        Some(Uuid::parse_str(revoked_by).map_err(|_| Problem::not_found())?)
    };
    let res = sqlx::query(
        "UPDATE olp.invitations \
         SET revoked_at = now(), revoked_by = $2 \
         WHERE invited_by = $1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now()",
    )
    .bind(issuer_uuid)
    .bind(revoker_uuid)
    .execute(&mut **tx)
    .await?;
    if res.rows_affected() == 0 {
        return Ok(());
    }
    audit_record(
        tx,
        meta,
        actor,
        "invitation.revoke_for_access_loss",
        "user",
        issuer,
        "success",
    )
    .await
}

pub async fn scim_managed_projects(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<Vec<String>, AccessError> {
    let ids: Vec<String> = sqlx::query_scalar(
        "SELECT COALESCE(array_agg(DISTINCT project_id::text), '{}'::text[]) \
         FROM olp.effective_project_members \
         WHERE role = 'manager' \
           AND project_id IN (SELECT project_id FROM olp.scim_group_projects WHERE role = 'manager')",
    )
    .fetch_one(&mut **tx)
    .await?;
    Ok(ids)
}

pub async fn keep_scim_managers(
    tx: &mut Transaction<'_, Postgres>,
    projects: &[String],
) -> Result<(), AccessError> {
    if projects.is_empty() {
        return Ok(());
    }
    let uuids: Vec<Uuid> = projects
        .iter()
        .filter_map(|id| Uuid::parse_str(id).ok())
        .collect();
    if uuids.is_empty() {
        return Ok(());
    }
    let orphaned: bool = sqlx::query_scalar(
        "SELECT EXISTS( \
             SELECT 1 FROM olp.projects p \
             WHERE p.id = ANY($1::uuid[]) \
               AND NOT EXISTS( \
                   SELECT 1 FROM olp.effective_project_members m \
                   WHERE m.project_id = p.id AND m.role = 'manager' \
               ) \
         )",
    )
    .bind(&uuids)
    .fetch_one(&mut **tx)
    .await?;
    if orphaned {
        return Err(Problem::fail(
            409,
            "last_project_manager",
            "Keep at least one project manager.",
        )
        .into());
    }
    Ok(())
}

pub async fn ensure_usable_owner(
    tx: &mut Transaction<'_, Postgres>,
    local_login_disabled: bool,
) -> Result<(), AccessError> {
    let exists: bool = sqlx::query_scalar(
        "SELECT EXISTS( \
             SELECT 1 FROM olp.users \
             WHERE active AND oidc_authorized AND role = 'owner' \
               AND access_scope = 'global' AND password_hash IS NOT NULL \
               AND $1 \
               AND COALESCE((SELECT value = 'true' FROM olp.settings WHERE key = 'auth.local_login_enabled'), true) \
         )",
    )
    .bind(!local_login_disabled)
    .fetch_one(&mut **tx)
    .await?;
    if exists {
        return Ok(());
    }
    if saml::usable_saml_owner(&mut **tx).await? {
        return Ok(());
    }
    if oidc::usable_oidc_owner(&mut **tx).await? {
        return Ok(());
    }
    Err(Problem::fail(
        409,
        "last_usable_owner",
        "Keep at least one active owner with a usable sign-in method and an owner role after sign-in.",
    )
    .into())
}

pub async fn ensure_remaining_sign_in(
    tx: &mut Transaction<'_, Postgres>,
    server: &AccessServer,
    principal: &Principal,
) -> Result<(), AccessError> {
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let (local, management): (bool, String) = sqlx::query_as(
        "SELECT password_hash IS NOT NULL AND $2 \
                AND COALESCE((SELECT value = 'true' FROM olp.settings WHERE key = 'auth.local_login_enabled'), true), \
                role_management \
         FROM olp.users WHERE id = $1",
    )
    .bind(user_uuid)
    .bind(!server.local_login_disabled())
    .fetch_one(&mut **tx)
    .await?;
    if local && management != "oidc" && management != "saml" {
        return Ok(());
    }
    if management != "saml" {
        let usable_oidc =
            oidc::usable_oidc_identities(&mut **tx, principal, management != "oidc").await?;
        if !usable_oidc.is_empty() {
            return Ok(());
        }
    }
    if management != "oidc" {
        let usable_saml = saml::usable_saml_identities_for(
            &mut **tx,
            &principal.user.id,
            &principal.user.role,
            &management,
        )
        .await?;
        if !usable_saml.is_empty() {
            return Ok(());
        }
    }
    Err(Problem::fail(
        409,
        "last_sign_in_method",
        "Keep at least one usable sign-in method.",
    )
    .into())
}

pub async fn read_secret_tx(
    keys: &KeyRing,
    tx: &mut Transaction<'_, Postgres>,
    installation: &str,
    id: Uuid,
    purpose: SealPurpose,
) -> Result<Vec<u8>, AccessError> {
    let (version, ciphertext): (i32, Vec<u8>) = sqlx::query_as(
        "SELECT key_version, ciphertext FROM olp.secrets \
         WHERE id = $1 AND purpose = $2 AND (expires_at IS NULL OR expires_at > now())",
    )
    .bind(id)
    .bind(purpose.as_str())
    .fetch_one(&mut **tx)
    .await
    .map_err(|_| AccessError::Secret(SecretError::StorageReadFailed))?;
    let id_str = id.to_string();
    keys.open(installation, purpose, &id_str, version, &ciphertext)
        .map_err(AccessError::Secret)
}
