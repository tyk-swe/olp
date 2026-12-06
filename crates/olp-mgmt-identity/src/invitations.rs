use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use http::Method;
use olp_access::{
    AccessError, AccessServer, Actor, AuditEvent, CursorPage, ManagementRouter, PageCursor, PathId,
    RawReply, Reply, RequestMeta, RouteOptions, RouterError, StrictJson, audit_record, valid_role,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use olp_platform::secrets::{DigestPurpose, hash_password, random_token};
use serde::{Deserialize, Serialize};
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::mfa;
use crate::shared::{admit_auth, is_local_login_enabled};
use crate::state::IdentityState;
use crate::validation::{normalize_email, validate_password};

const LOAD_INVITATION_SQL: &str = "\
SELECT i.id::text, i.email, i.role, i.invited_by::text, \
       inviter.email, accepted.email, revoker.email, \
       i.accepted_at, i.revoked_at, i.expires_at, i.created_at, \
       CASE WHEN i.accepted_at IS NOT NULL THEN 'accepted' \
            WHEN i.revoked_at IS NOT NULL THEN 'revoked' \
            WHEN i.expires_at <= now() THEN 'expired' \
            ELSE 'pending' END \
FROM olp.invitations i \
LEFT JOIN olp.users inviter ON inviter.id = i.invited_by \
LEFT JOIN olp.users accepted ON accepted.id = i.accepted_by \
LEFT JOIN olp.users revoker ON revoker.id = i.revoked_by \
WHERE i.id = $1";

const LIST_INVITATIONS_SQL: &str = "\
SELECT i.id::text, i.email, i.role, i.invited_by::text, \
       inviter.email, accepted.email, revoker.email, \
       i.accepted_at, i.revoked_at, i.expires_at, i.created_at, \
       CASE WHEN i.accepted_at IS NOT NULL THEN 'accepted' \
            WHEN i.revoked_at IS NOT NULL THEN 'revoked' \
            WHEN i.expires_at <= now() THEN 'expired' \
            ELSE 'pending' END \
FROM olp.invitations i \
LEFT JOIN olp.users inviter ON inviter.id = i.invited_by \
LEFT JOIN olp.users accepted ON accepted.id = i.accepted_by \
LEFT JOIN olp.users revoker ON revoker.id = i.revoked_by \
WHERE i.id < $1 ORDER BY i.id DESC LIMIT $2";

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct InvitationRecord {
    pub id: String,
    pub email: String,
    pub role: String,
    pub invited_by: String,
    pub invited_by_email: Option<String>,
    pub accepted_by_email: Option<String>,
    pub revoked_by_email: Option<String>,
    pub accepted_at: Option<DateTime<Utc>>,
    pub revoked_at: Option<DateTime<Utc>>,
    pub expires_at: DateTime<Utc>,
    pub created_at: DateTime<Utc>,
    pub status: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CreateInvitationResponse {
    pub invitation: InvitationRecord,
    pub token: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct CreateInvitationInput {
    #[serde(default)]
    email: String,
    #[serde(default)]
    role: String,
    expires_in_hours: Option<i64>,
}

#[derive(Deserialize)]
struct AcceptInvitationInput {
    #[serde(default)]
    token: String,
    #[serde(default)]
    display_name: String,
    #[serde(default)]
    password: String,
}

type InvitationRow = (
    String,
    String,
    String,
    String,
    Option<String>,
    Option<String>,
    Option<String>,
    Option<DateTime<Utc>>,
    Option<DateTime<Utc>>,
    DateTime<Utc>,
    DateTime<Utc>,
    String,
);

fn invitation_from_row(row: InvitationRow) -> InvitationRecord {
    InvitationRecord {
        id: row.0,
        email: row.1,
        role: row.2,
        invited_by: row.3,
        invited_by_email: row.4,
        accepted_by_email: row.5,
        revoked_by_email: row.6,
        accepted_at: row.7,
        revoked_at: row.8,
        expires_at: row.9,
        created_at: row.10,
        status: row.11,
    }
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/invitations",
        move |cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { list_invitations(s, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/invitations",
        move |meta: RequestMeta, StrictJson(input): StrictJson<CreateInvitationInput>| {
            let s = Arc::clone(&s2);
            async move { create_invitation(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::DELETE,
        "/api/v1/invitations/{invitation_id}",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { retire_invitation(s, meta, id.to_string()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.public(
        Method::POST,
        "/api/v1/invitations/accept",
        RouteOptions::default(),
        move |meta: RequestMeta, StrictJson(input): StrictJson<AcceptInvitationInput>| {
            let s = Arc::clone(&s4);
            async move { accept_invitation(s, meta, input).await }
        },
    )
}

async fn load_invitation<'e, E>(executor: E, id: Uuid) -> Result<InvitationRecord, AccessError>
where
    E: PgExecutor<'e>,
{
    let row: InvitationRow = sqlx::query_as(LOAD_INVITATION_SQL)
        .bind(id)
        .fetch_one(executor)
        .await?;
    Ok(invitation_from_row(row))
}

async fn list_invitations(
    state: Arc<IdentityState>,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<InvitationRecord>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<InvitationRow> = sqlx::query_as(LIST_INVITATIONS_SQL)
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    let items: Vec<InvitationRecord> = rows.into_iter().map(invitation_from_row).collect();
    Ok(Reply::ok(CursorPage::from_rows(items, cursor.limit, |r| {
        r.id.clone()
    })))
}

async fn create_invitation(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: CreateInvitationInput,
) -> Result<RawReply, AccessError> {
    let address = normalize_email(&input.email)?;
    if !valid_role(&input.role) {
        return Err(Problem::invalid("role", "Use owner, operator, developer, or viewer.").into());
    }
    let hours = input.expires_in_hours.unwrap_or(168);
    if !(1..=720).contains(&hours) {
        return Err(Problem::invalid("expires_in_hours", "Use 1\u{2013}720 hours.").into());
    }
    let state_lock = Arc::clone(&state);
    let state_apply = Arc::clone(&state);
    let role = input.role.clone();
    state
        .access()
        .mutate(
            &meta,
            &input,
            move |tx, _principal| {
                Box::pin(async move {
                    require_invitation_login(state_lock.access(), &mut **tx).await
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    let exists: bool = sqlx::query_scalar(
                        "SELECT EXISTS(SELECT 1 FROM olp.users WHERE email = $1)",
                    )
                    .bind(&address)
                    .fetch_one(&mut **tx)
                    .await?;
                    if exists {
                        return Err(Problem::fail(
                            409,
                            "user_exists",
                            "This email already belongs to a member.",
                        )
                        .into());
                    }
                    let id_str = new_uuid_v7();
                    let id = Uuid::parse_str(&id_str).map_err(|_| Problem::not_found())?;
                    let token = random_token();
                    let inviter_uuid =
                        Uuid::parse_str(principal.user_id()).map_err(|_| Problem::not_found())?;
                    sqlx::query(
                        "UPDATE olp.invitations SET revoked_at = now(), revoked_by = $2 \
                         WHERE email = $1 AND accepted_at IS NULL AND revoked_at IS NULL",
                    )
                    .bind(&address)
                    .bind(inviter_uuid)
                    .execute(&mut **tx)
                    .await?;
                    let digest = state_apply
                        .access()
                        .auth_key()
                        .digest(DigestPurpose::Invitation, &token);
                    let expires_at = Utc::now() + Duration::hours(hours);
                    sqlx::query(
                        "INSERT INTO olp.invitations(id, email, role, digest, invited_by, expires_at) \
                         VALUES($1, $2, $3, $4, $5, $6)",
                    )
                    .bind(id)
                    .bind(&address)
                    .bind(&role)
                    .bind(digest.as_slice())
                    .bind(inviter_uuid)
                    .bind(expires_at)
                    .execute(&mut **tx)
                    .await?;
                    let record = load_invitation(&mut **tx, id).await?;
                    let reply = Reply::created(CreateInvitationResponse {
                        invitation: record,
                        token,
                    })
                    .with_location(format!("/api/v1/invitations/{id_str}"));
                    Ok((
                        reply,
                        AuditEvent::success("invitation.create", "invitation", id_str),
                    ))
                })
            },
        )
        .await
}

async fn retire_invitation(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: String,
) -> Result<RawReply, AccessError> {
    let uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let id_for_apply = id.clone();
    state
        .access()
        .remove(
            &meta,
            &id,
            move |tx, _principal| {
                Box::pin(async move {
                    let row: (Option<DateTime<Utc>>, Option<DateTime<Utc>>) = sqlx::query_as(
                        "SELECT accepted_at, revoked_at FROM olp.invitations WHERE id = $1 FOR UPDATE",
                    )
                    .bind(uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    Ok(row)
                })
            },
            move |tx, principal, (accepted, revoked)| {
                Box::pin(async move {
                    if accepted.is_some() {
                        return Err(Problem::fail(
                            409,
                            "invitation_accepted",
                            "An accepted invitation cannot be revoked.",
                        )
                        .into());
                    }
                    if revoked.is_some() {
                        let record = load_invitation(&mut **tx, uuid).await?;
                        return Ok((Reply::ok(record), AuditEvent::default()));
                    }
                    let revoker =
                        Uuid::parse_str(principal.user_id()).map_err(|_| Problem::not_found())?;
                    sqlx::query(
                        "UPDATE olp.invitations SET revoked_at = now(), revoked_by = $2 WHERE id = $1",
                    )
                    .bind(uuid)
                    .bind(revoker)
                    .execute(&mut **tx)
                    .await?;
                    let record = load_invitation(&mut **tx, uuid).await?;
                    Ok((
                        Reply::ok(record),
                        AuditEvent::success("invitation.revoke", "invitation", id_for_apply),
                    ))
                })
            },
        )
        .await
}

async fn accept_invitation(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: AcceptInvitationInput,
) -> Result<RawReply, AccessError> {
    admit_auth(state.access(), &meta, "invitation", &input.token).await?;
    validate_password(&input.password)?;
    validate_text("display_name", &input.display_name, 100)?;
    let pwd = input.password;
    let hash = state.passwords().run(move || hash_password(&pwd)).await??;
    let display_name = input.display_name.trim().to_owned();
    let token = input.token;
    let state_clone = Arc::clone(&state);
    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let reply = complete_invitation_acceptance(
                    &state_clone,
                    &meta,
                    tx,
                    &token,
                    &display_name,
                    &hash,
                )
                .await?;
                Ok((reply, true))
            })
        })
        .await
}

async fn complete_invitation_acceptance(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    token: &str,
    display_name: &str,
    hash: &str,
) -> Result<RawReply, AccessError> {
    require_invitation_login(state.access(), &mut **tx).await?;
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::Invitation, token);
    let row: Option<(Uuid, String, String)> = sqlx::query_as(
        "SELECT id, email, role FROM olp.invitations \
         WHERE digest = $1 AND expires_at > now() AND accepted_at IS NULL AND revoked_at IS NULL",
    )
    .bind(digest.as_slice())
    .fetch_optional(&mut **tx)
    .await?;
    let Some((inv_uuid, address, role)) = row else {
        return Err(Problem::fail(
            410,
            "invitation_invalid",
            "The invitation is expired, retired, or already used.",
        )
        .into());
    };
    let user_id = new_uuid_v7();
    let user_uuid = Uuid::parse_str(&user_id).map_err(|_| Problem::not_found())?;
    let etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.users(id, email, display_name, password_hash, role, etag) \
         VALUES($1, $2, $3, $4, $5, $6)",
    )
    .bind(user_uuid)
    .bind(&address)
    .bind(display_name)
    .bind(hash)
    .bind(&role)
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    sqlx::query("UPDATE olp.invitations SET accepted_at = now(), accepted_by = $2 WHERE id = $1")
        .bind(inv_uuid)
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    audit_record(
        tx,
        meta,
        &Actor::user(&user_id),
        "invitation.accept",
        "invitation",
        &inv_uuid.to_string(),
        "success",
    )
    .await?;
    mfa::local_session(state, meta, tx, &user_id).await
}

async fn require_invitation_login<'e, E>(
    server: &AccessServer,
    executor: E,
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    if !is_local_login_enabled(server, executor).await? {
        return Err(Problem::fail(
            409,
            "invitation_local_login_required",
            "Password invitations require local sign-in. Ask an owner to configure an OIDC role mapping, then sign in with single sign-on, or enable local sign-in before using this invitation.",
        )
        .into());
    }
    Ok(())
}
