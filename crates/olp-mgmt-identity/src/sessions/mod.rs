mod profile;
mod recent;

use std::collections::BTreeMap;
use std::sync::Arc;

use axum::extract::RawQuery;
use chrono::{DateTime, Utc};
use http::Method;
use olp_access::{
    AccessError, AccessServer, Actor, AuditEvent, AuthPrincipal, CSRF_COOKIE, CursorPage,
    ManagementRouter, Operation, PageCursor, PathId, Principal, RECENT_COOKIE, RawReply, Reply,
    RequestMeta, RouterError, SESSION_COOKIE, SESSION_TTL, StrictJson, User, audit_record,
    clear_cookie, new_cookie, query_param,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, random_token};
use serde::{Deserialize, Serialize};
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::shared::{SessionAuth, load_user};
use crate::state::IdentityState;

use profile::{
    PasswordWriteInput, UpdateProfileInput, get_profile, update_profile, write_password,
};
pub use profile::{ProfileResponse, ProjectOption};
pub use recent::{consume_recent, grant_recent};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SessionUser {
    pub id: String,
    pub email: String,
    pub display_name: String,
    pub role: String,
    pub access_scope: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SessionResponse {
    pub user: SessionUser,
    pub session_id: String,
    pub csrf_token: String,
    pub operations: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SessionSummary {
    pub id: String,
    pub user_id: String,
    pub current: bool,
    pub expires_at: DateTime<Utc>,
    pub last_seen_at: DateTime<Utc>,
    pub browser_hint: String,
    pub created_at: DateTime<Utc>,
}

type SessionListRow = (
    String,
    String,
    bool,
    DateTime<Utc>,
    DateTime<Utc>,
    String,
    DateTime<Utc>,
);

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/sessions",
        move |p: AuthPrincipal, cursor: PageCursor, raw: RawQuery| {
            let s = Arc::clone(&s1);
            async move { list_sessions(s, p, cursor, raw).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/sessions/current",
        move |p: AuthPrincipal| {
            let s = Arc::clone(&s2);
            async move { current_session(s, p).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::DELETE,
        "/api/v1/sessions/current",
        move |meta: RequestMeta| {
            let s = Arc::clone(&s3);
            async move { delete_session(s, meta, None).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::DELETE,
        "/api/v1/sessions/{session_id}",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s4);
            async move { delete_session(s, meta, Some(id.to_string())).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let router = router.route(Method::GET, "/api/v1/profile", move |p: AuthPrincipal| {
        let s = Arc::clone(&s5);
        async move { get_profile(s, p).await }
    })?;
    let s6 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/profile",
        move |meta: RequestMeta, StrictJson(input): StrictJson<UpdateProfileInput>| {
            let s = Arc::clone(&s6);
            async move { update_profile(s, meta, input).await }
        },
    )?;
    let s7 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/profile/password",
        move |meta: RequestMeta,
              p: AuthPrincipal,
              StrictJson(input): StrictJson<PasswordWriteInput>| {
            let s = Arc::clone(&s7);
            async move { write_password(s, meta, p, input, false).await }
        },
    )?;
    let s8 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/profile/password/enroll",
        move |meta: RequestMeta,
              p: AuthPrincipal,
              StrictJson(input): StrictJson<PasswordWriteInput>| {
            let s = Arc::clone(&s8);
            async move { write_password(s, meta, p, input, true).await }
        },
    )
}

pub async fn session_body<'e, E>(
    state: &IdentityState,
    executor: E,
    user: &User,
    token: &str,
) -> Result<SessionResponse, AccessError>
where
    E: PgExecutor<'e>,
{
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::Session, token);
    let session_id: String = sqlx::query_scalar(
        "SELECT COALESCE((SELECT id::text FROM olp.sessions WHERE digest = $1), '')",
    )
    .bind(digest.as_slice())
    .fetch_one(executor)
    .await?;
    let principal = Principal::from_user(
        user.clone(),
        session_id.clone(),
        token.to_owned(),
        user.access_scope == "global",
        BTreeMap::new(),
        BTreeMap::new(),
    );
    let operations = principal
        .operations()
        .into_iter()
        .map(|op| op.as_str().to_owned())
        .collect();
    Ok(SessionResponse {
        user: SessionUser {
            id: user.id.clone(),
            email: user.email.clone(),
            display_name: user.display_name.clone(),
            role: user.role.clone(),
            access_scope: user.access_scope.clone(),
        },
        session_id,
        csrf_token: state.access().csrf_token(token),
        operations,
    })
}

pub async fn new_session(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    strength: SessionAuth,
) -> Result<Reply<SessionResponse>, AccessError> {
    let token = random_token();
    let id = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "DELETE FROM olp.sessions WHERE id IN (SELECT id FROM olp.sessions WHERE expires_at <= now() LIMIT 100)",
    )
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "DELETE FROM olp.sessions WHERE id IN (SELECT id FROM olp.sessions WHERE user_id = $1 ORDER BY created_at DESC OFFSET 19)",
    )
    .bind(user_uuid)
    .execute(&mut **tx)
    .await?;
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::Session, &token);
    let expires_at = Utc::now() + chrono::Duration::seconds(SESSION_TTL.as_secs().cast_signed());
    let agent = meta
        .headers
        .get(http::header::USER_AGENT)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    sqlx::query(
        "INSERT INTO olp.sessions(id, user_id, digest, expires_at, browser_hint, auth_method, mfa_verified) \
         VALUES($1, $2, $3, $4, $5, $6, $7)",
    )
    .bind(id)
    .bind(user_uuid)
    .bind(digest.as_slice())
    .bind(expires_at)
    .bind(browser_hint(agent))
    .bind(&strength.method)
    .bind(strength.mfa)
    .execute(&mut **tx)
    .await?;
    let user = load_user(&mut **tx, user_id).await?;
    let body = session_body(state, &mut **tx, &user, &token).await?;
    let csrf = state.access().csrf_token(&token);
    Ok(Reply::created(body).with_csrf(csrf.clone()).with_cookies([
        new_cookie(SESSION_COOKIE, token, SESSION_TTL, true),
        new_cookie(CSRF_COOKIE, csrf, SESSION_TTL, false),
        clear_cookie(RECENT_COOKIE),
    ]))
}

pub async fn change_sign_in_method(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    strength: SessionAuth,
) -> Result<Reply<SessionResponse>, AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let new_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
    sqlx::query("UPDATE olp.users SET etag = $2, updated_at = now() WHERE id = $1")
        .bind(user_uuid)
        .bind(new_etag)
        .execute(&mut **tx)
        .await?;
    sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    audit_record(
        tx,
        meta,
        &Actor::user(user_id),
        "user.authentication_method_change",
        "user",
        user_id,
        "success",
    )
    .await?;
    new_session(state, meta, tx, user_id, strength).await
}

async fn current_session(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<SessionResponse>, AccessError> {
    if let Ok(session_uuid) = Uuid::parse_str(&principal.session_id) {
        sqlx::query(
            "UPDATE olp.sessions SET last_seen_at = now() \
             WHERE id = $1 AND last_seen_at < now() - interval '1 minute'",
        )
        .bind(session_uuid)
        .execute(state.access().pool())
        .await?;
    }
    let body = session_body(
        &state,
        state.access().pool(),
        &principal.user,
        &principal.token,
    )
    .await?;
    Ok(Reply::ok(body))
}

async fn list_sessions(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
    RawQuery(raw_query): RawQuery,
) -> Result<Reply<CursorPage<SessionSummary>>, AccessError> {
    let user_id = query_param(raw_query.as_deref(), "user_id")
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| principal.user.id.clone());
    if user_id != principal.user.id {
        principal.authorize(Operation::ManageSessions)?;
    }
    let user_uuid = Uuid::parse_str(&user_id)
        .map_err(|_| Problem::fail(400, "invalid_identifier", "Use a valid UUID."))?;
    let before_uuid = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let current_uuid = Uuid::parse_str(&principal.session_id).ok();
    let rows: Vec<SessionListRow> = sqlx::query_as(
        "SELECT id::text, user_id::text, COALESCE(id = $1::uuid, false), \
                expires_at, last_seen_at, browser_hint, created_at \
         FROM olp.sessions \
         WHERE user_id = $2 AND expires_at > now() AND id < $3 \
         ORDER BY id DESC LIMIT $4",
    )
    .bind(current_uuid)
    .bind(user_uuid)
    .bind(before_uuid)
    .bind(cursor.query_limit_plus_one())
    .fetch_all(state.access().pool())
    .await?;
    let items: Vec<SessionSummary> = rows
        .into_iter()
        .map(|row| SessionSummary {
            id: row.0,
            user_id: row.1,
            current: row.2,
            expires_at: row.3,
            last_seen_at: row.4,
            browser_hint: row.5,
            created_at: row.6,
        })
        .collect();
    Ok(Reply::ok(CursorPage::from_rows(items, cursor.limit, |s| {
        s.id.clone()
    })))
}

async fn delete_session(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    explicit_id: Option<String>,
) -> Result<RawReply, AccessError> {
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                let explicit = explicit_id.clone();
                Box::pin(async move {
                    let target = explicit.unwrap_or_else(|| principal.session_id.clone());
                    let session_uuid =
                        Uuid::parse_str(&target).map_err(|_| Problem::not_found())?;
                    let user_id: String = sqlx::query_scalar(
                        "SELECT user_id::text FROM olp.sessions WHERE id = $1 FOR UPDATE",
                    )
                    .bind(session_uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    if user_id != principal.user.id
                        && principal.authorize(Operation::ManageSessions).is_err()
                    {
                        return Err(Problem::not_found().into());
                    }
                    Ok((target, session_uuid))
                })
            },
            |tx, principal, (session, session_uuid)| {
                Box::pin(async move {
                    sqlx::query("DELETE FROM olp.sessions WHERE id = $1")
                        .bind(session_uuid)
                        .execute(&mut **tx)
                        .await?;
                    let mut reply = Reply::no_content();
                    if session == principal.session_id {
                        reply = reply.with_cookies([
                            clear_cookie(SESSION_COOKIE),
                            clear_cookie(CSRF_COOKIE),
                            clear_cookie(RECENT_COOKIE),
                        ]);
                    }
                    Ok((
                        reply,
                        AuditEvent::success("session.revoke", "session", session),
                    ))
                })
            },
        )
        .await
}

pub fn browser_hint(agent: &str) -> String {
    let browser = [
        ("Edg/", "Edge"),
        ("Firefox/", "Firefox"),
        ("Chrome/", "Chrome"),
        ("Safari/", "Safari"),
        ("curl/", "curl"),
    ]
    .into_iter()
    .find_map(|(needle, label)| agent.contains(needle).then_some(label))
    .unwrap_or("Unknown browser");
    let platform = [
        ("Android", "Android"),
        ("iPhone", "iPhone"),
        ("iPad", "iPad"),
        ("Windows", "Windows"),
        ("Macintosh", "macOS"),
        ("Linux", "Linux"),
    ]
    .into_iter()
    .find_map(|(needle, label)| agent.contains(needle).then_some(label));
    match platform {
        Some(os) => format!("{browser} on {os}"),
        None => browser.to_owned(),
    }
}
