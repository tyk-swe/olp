use std::sync::Arc;

use chrono::{DateTime, Utc};
use http::StatusCode;
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, Principal, RawReply, Reply, RequestMeta,
    check_if_match, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use olp_platform::secrets::{hash_password, verify_password};
use serde::{Deserialize, Serialize};
use sqlx::PgExecutor;
use uuid::Uuid;

use crate::shared::{admit_auth, load_user, session_strength};
use crate::state::IdentityState;
use crate::validation::validate_password;

use super::new_session;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProjectOption {
    pub id: String,
    pub name: String,
    pub role: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProfileResponse {
    pub id: String,
    pub email: String,
    pub display_name: String,
    pub role: String,
    pub active: bool,
    pub access_scope: String,
    pub etag: String,
    pub created_at: DateTime<Utc>,
    pub updated_at: DateTime<Utc>,
    pub projects: Vec<ProjectOption>,
}

#[derive(Deserialize)]
pub(super) struct UpdateProfileInput {
    #[serde(default)]
    pub display_name: String,
}

#[derive(Deserialize)]
pub(super) struct PasswordWriteInput {
    #[serde(default)]
    pub current_password: String,
    #[serde(default)]
    pub new_password: String,
}

pub(super) async fn get_profile(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<ProfileResponse>, AccessError> {
    profile_reply(state.access().pool(), &principal).await
}

async fn profile_reply<'e, E>(
    executor: E,
    principal: &Principal,
) -> Result<Reply<ProfileResponse>, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<(String, String, String)> = if principal.all_projects {
        sqlx::query_as("SELECT id::text, name, 'manager' FROM olp.projects ORDER BY lower(name)")
            .fetch_all(executor)
            .await?
    } else {
        let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
        sqlx::query_as(
            "SELECT p.id::text, p.name, m.role \
             FROM olp.effective_project_members m \
             JOIN olp.projects p ON p.id = m.project_id \
             WHERE m.user_id = $1 ORDER BY lower(p.name)",
        )
        .bind(user_uuid)
        .fetch_all(executor)
        .await?
    };
    let projects = rows
        .into_iter()
        .map(|(id, name, role)| ProjectOption { id, name, role })
        .collect();
    let body = ProfileResponse {
        id: principal.user.id.clone(),
        email: principal.user.email.clone(),
        display_name: principal.user.display_name.clone(),
        role: principal.user.role.clone(),
        active: principal.user.active,
        access_scope: principal.user.access_scope.clone(),
        etag: principal.user.etag.clone(),
        created_at: principal.user.created_at,
        updated_at: principal.user.updated_at,
        projects,
    };
    Ok(Reply::detail(body, principal.user.etag.clone()))
}

pub(super) async fn update_profile(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: UpdateProfileInput,
) -> Result<RawReply, AccessError> {
    validate_text("display_name", &input.display_name, 100)?;
    let trimmed_name = input.display_name.trim().to_owned();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                check_if_match(&headers, &principal.user.etag)?;
                let user_uuid =
                    Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                let new_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
                sqlx::query(
                    "UPDATE olp.users SET display_name = $1, etag = $2, updated_at = now() WHERE id = $3",
                )
                .bind(&trimmed_name)
                .bind(new_etag)
                .bind(user_uuid)
                .execute(&mut **tx)
                .await?;
                let user = load_user(&mut **tx, &principal.user.id).await?;
                let mut updated = principal.clone();
                updated.user = user;
                let reply = profile_reply(&mut **tx, &updated).await?;
                Ok((
                    reply,
                    AuditEvent::success("profile.update", "user", &principal.user.id),
                ))
            })
        })
        .await
}

async fn prepare_password_write(
    state: &IdentityState,
    meta: &RequestMeta,
    principal: &Principal,
    input: PasswordWriteInput,
    enroll: bool,
) -> Result<String, AccessError> {
    validate_password(&input.new_password)?;
    admit_auth(state.access(), meta, "password", &principal.user.id).await?;
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let stored: Option<String> =
        sqlx::query_scalar("SELECT password_hash FROM olp.users WHERE id = $1")
            .bind(user_uuid)
            .fetch_one(state.access().pool())
            .await?;
    if enroll && stored.is_some() {
        return Err(Problem::fail(
            409,
            "password_already_enrolled",
            "A local password is already configured.",
        )
        .into());
    }
    if !enroll && stored.is_none() {
        return Err(Problem::fail(
            403,
            "local_password_unavailable",
            "This profile has no local password.",
        )
        .into());
    }
    let current_password = input.current_password;
    let new_password = input.new_password;
    let (valid, hash) = state
        .passwords()
        .run(move || {
            let valid = if enroll {
                true
            } else {
                stored
                    .as_deref()
                    .is_some_and(|h| verify_password(&current_password, h))
            };
            let hash = if valid {
                Some(hash_password(&new_password))
            } else {
                None
            };
            (valid, hash)
        })
        .await?;
    if !valid {
        return Err(Problem::fail(
            403,
            "current_password_invalid",
            "The current password is invalid.",
        )
        .into());
    }
    hash.transpose()
        .map_err(AccessError::Secret)?
        .ok_or(AccessError::Unexpected("missing_password_hash"))
}

pub(super) async fn write_password(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    AuthPrincipal(principal): AuthPrincipal,
    input: PasswordWriteInput,
    enroll: bool,
) -> Result<RawReply, AccessError> {
    let hash = prepare_password_write(&state, &meta, &principal, input, enroll).await?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                check_if_match(&meta_clone.headers, &principal.user.etag)?;
                if enroll {
                    state_clone
                        .access()
                        .consume_recent(
                            tx,
                            &meta_clone.headers,
                            principal,
                            "password_enrollment",
                            "",
                        )
                        .await?;
                }
                let user_uuid =
                    Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                let new_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
                sqlx::query(
                    "UPDATE olp.users SET password_hash = $1, etag = $2, updated_at = now() WHERE id = $3",
                )
                .bind(&hash)
                .bind(new_etag)
                .bind(user_uuid)
                .execute(&mut **tx)
                .await?;
                let strength = session_strength(&mut **tx, &principal.session_id).await?;
                sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
                    .bind(user_uuid)
                    .execute(&mut **tx)
                    .await?;
                let session_reply =
                    new_session(&state_clone, &meta_clone, tx, &principal.user.id, strength)
                        .await?;
                let user = load_user(&mut **tx, &principal.user.id).await?;
                let mut reply = Reply::detail(user.clone(), user.etag)
                    .with_status(StatusCode::OK)
                    .with_cookies(session_reply.cookies);
                if let Some(csrf) = session_reply.csrf {
                    reply = reply.with_csrf(csrf);
                }
                Ok((
                    reply,
                    AuditEvent::success("profile.password.update", "user", &principal.user.id),
                ))
            })
        })
        .await
}
