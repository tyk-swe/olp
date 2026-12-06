use std::sync::Arc;

use http::Method;
use olp_access::{
    AccessError, AccessServer, AuditEvent, AuthPrincipal, CursorPage, ManagementRouter, PageCursor,
    PathId, RawReply, Reply, RequestMeta, RouterError, StrictJson, User, advance_authority,
    check_if_match, unlocked, valid_role,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::secrets::verify_password;
use serde::Deserialize;
use uuid::Uuid;

use crate::mfa::{self, MfaFlowData};
use crate::sessions::grant_recent;
use crate::shared::{
    UserRow, admit_auth, ensure_usable_owner, keep_scim_managers, load_user, mfa_configured,
    retire_issued_invitations, scim_managed_projects, user_from_row,
};
use crate::state::IdentityState;
use crate::validation::validate_purpose;

#[derive(Deserialize)]
struct UpdateUserInput {
    role: Option<String>,
    active: Option<bool>,
    access_scope: Option<String>,
}

#[derive(Deserialize)]
struct ReauthInput {
    #[serde(default)]
    current_password: String,
    #[serde(default)]
    purpose: String,
    #[serde(default)]
    resource_id: String,
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(Method::GET, "/api/v1/users", move |cursor: PageCursor| {
        let s = Arc::clone(&s1);
        async move { list_users(s, cursor).await }
    })?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/users/{user_id}",
        move |PathId(id): PathId| {
            let s = Arc::clone(&s2);
            async move { get_user(s, id.to_string()).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/users/{user_id}",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(input): StrictJson<UpdateUserInput>| {
            let s = Arc::clone(&s3);
            async move { update_user(s, meta, id.to_string(), input).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/profile/reauthenticate",
        move |meta: RequestMeta, p: AuthPrincipal, StrictJson(input): StrictJson<ReauthInput>| {
            let s = Arc::clone(&s4);
            async move { reauthenticate(s, meta, p, input).await }
        },
    )
}

const LIST_USERS_SQL: &str = "\
SELECT u.id::text, u.email, u.display_name, u.role, u.active, u.access_scope, \
       u.etag::text, u.created_at, u.updated_at \
FROM olp.users u WHERE u.id < $1 ORDER BY u.id DESC LIMIT $2";

async fn list_users(
    state: Arc<IdentityState>,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<User>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<UserRow> = sqlx::query_as(LIST_USERS_SQL)
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    let items: Vec<User> = rows.into_iter().map(user_from_row).collect();
    Ok(Reply::ok(CursorPage::from_rows(items, cursor.limit, |u| {
        u.id.clone()
    })))
}

async fn get_user(state: Arc<IdentityState>, id: String) -> Result<Reply<User>, AccessError> {
    let user = load_user(state.access().pool(), &id).await?;
    let etag = user.etag.clone();
    Ok(Reply::detail(user, etag))
}

async fn update_user(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
    input: UpdateUserInput,
) -> Result<RawReply, AccessError> {
    validate_update_user_input(&input)?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let current = load_user(&mut **tx, &id).await?;
                check_if_match(&meta_clone.headers, &current.etag)?;
                let next_role = input.role.unwrap_or_else(|| current.role.clone());
                let next_active = input.active.unwrap_or(current.active);
                let next_scope = input
                    .access_scope
                    .unwrap_or_else(|| current.access_scope.clone());
                if id == principal.user.id
                    && (!next_active
                        || next_role != principal.user.role
                        || next_scope != principal.user.access_scope)
                {
                    return Err(Problem::fail(
                        409,
                        "cannot_change_current_user_access",
                        "Ask another owner to change your access.",
                    )
                    .into());
                }
                let managed = scim_managed_projects(tx).await?;
                let user_uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
                let new_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
                sqlx::query(
                    "UPDATE olp.users \
                     SET role = $1, active = $2, access_scope = $3, etag = $4, updated_at = now(), \
                         role_management = CASE WHEN role_management = 'provisioned' THEN 'local' ELSE role_management END \
                     WHERE id = $5",
                )
                .bind(&next_role)
                .bind(next_active)
                .bind(&next_scope)
                .bind(new_etag)
                .bind(user_uuid)
                .execute(&mut **tx)
                .await?;
                ensure_usable_owner(tx, state_clone.access().local_login_disabled()).await?;
                keep_scim_managers(tx, &managed).await?;
                sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
                    .bind(user_uuid)
                    .execute(&mut **tx)
                    .await?;
                if !next_active || next_role != "owner" || next_scope != "global" {
                    retire_issued_invitations(
                        tx,
                        &meta_clone,
                        &id,
                        &principal.actor(),
                        principal.user_id(),
                    )
                    .await?;
                }
                advance_authority(tx).await?;
                let reloaded = load_user(&mut **tx, &id).await?;
                let etag = reloaded.etag.clone();
                Ok((
                    Reply::detail(reloaded, etag),
                    AuditEvent::success("user.update", "user", &id),
                ))
            })
        })
        .await
}

fn validate_update_user_input(input: &UpdateUserInput) -> Result<(), Problem> {
    if input.role.is_none() && input.active.is_none() && input.access_scope.is_none() {
        return Err(Problem::invalid("user", "Provide a role or active status."));
    }
    if let Some(role) = &input.role
        && !valid_role(role)
    {
        return Err(Problem::invalid(
            "role",
            "Use owner, operator, developer, or viewer.",
        ));
    }
    if let Some(scope) = &input.access_scope
        && scope != "global"
        && scope != "assigned"
    {
        return Err(Problem::invalid("access_scope", "Use global or assigned."));
    }
    Ok(())
}

async fn verify_reauth_password(
    state: &IdentityState,
    user_id: &str,
    secret: String,
) -> Result<String, AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let stored: Option<String> =
        sqlx::query_scalar("SELECT password_hash FROM olp.users WHERE id = $1")
            .bind(user_uuid)
            .fetch_one(state.access().pool())
            .await?;
    let Some(hash) = stored else {
        return Err(Problem::fail(
            403,
            "local_password_unavailable",
            "Use your linked identity to authenticate.",
        )
        .into());
    };
    let hash_for_verify = hash.clone();
    let valid = state
        .passwords()
        .run(move || verify_password(&secret, &hash_for_verify))
        .await?;
    if !valid {
        return Err(Problem::fail(
            403,
            "current_password_invalid",
            "The current password is invalid.",
        )
        .into());
    }
    Ok(hash)
}

async fn reauthenticate(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    AuthPrincipal(principal): AuthPrincipal,
    input: ReauthInput,
) -> Result<RawReply, AccessError> {
    validate_purpose(&input.purpose, &input.resource_id)?;
    admit_auth(
        state.access(),
        &meta,
        "reauthentication",
        &principal.user.id,
    )
    .await?;
    let hash = verify_reauth_password(&state, &principal.user.id, input.current_password).await?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    let purpose = input.purpose;
    let resource_id = input.resource_id;
    state
        .access()
        .run(&meta, move |tx, principal| {
            Box::pin(async move {
                let user_uuid =
                    Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                let current: bool = sqlx::query_scalar(
                    "SELECT COALESCE(password_hash = $2, false) FROM olp.users WHERE id = $1",
                )
                .bind(user_uuid)
                .bind(&hash)
                .fetch_one(&mut **tx)
                .await?;
                if !current {
                    return Err(Problem::fail(
                        403,
                        "current_password_invalid",
                        "Authenticate again with the current password.",
                    )
                    .into());
                }
                if mfa_configured(&mut **tx, &principal.user.id).await? {
                    let reply = mfa::mfa_challenge(
                        &state_clone,
                        &meta_clone,
                        tx,
                        &principal.user.id,
                        "reauth",
                        Some(&principal.session_id),
                        MfaFlowData {
                            recent_purpose: purpose,
                            recent_resource: resource_id,
                            ..MfaFlowData::default()
                        },
                    )
                    .await?;
                    let raw = reply
                        .into_raw()
                        .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
                    return Ok((raw, AuditEvent::default()));
                }
                let reply =
                    grant_recent(&state_clone, tx, principal, &purpose, &resource_id, false)
                        .await?;
                let raw = reply
                    .into_raw()
                    .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
                Ok((
                    raw,
                    AuditEvent::success("session.reauthenticate", "session", &principal.session_id),
                ))
            })
        })
        .await
}
