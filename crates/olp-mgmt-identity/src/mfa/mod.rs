mod complete;
pub mod cose;
mod enroll;
pub mod state;
pub mod totp;
pub mod verify;
pub mod webauthn;

use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use http::{Method, StatusCode};
use olp_access::{
    AccessError, AccessServer, AuditEvent, AuthPrincipal, ManagementRouter, PathId, RawReply,
    Reply, RequestMeta, RouteOptions, RouterError, StrictJson, unlocked,
};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::secrets::delete_by_id;
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::sessions::new_session;
use crate::shared::{SessionAuth, mfa_configured, read_local_mfa_required};
use crate::state::IdentityState;

pub use self::enroll::MfaEnrollmentResponse;
use self::enroll::{MfaEnrollInput, mfa_bootstrap, mfa_enroll};
use self::state::{
    MFA_TTL_MINUTES, MfaFlow, available_mfa_methods, check_mfa_revision, load_webauthn_credentials,
    replace_recovery_codes, store_mfa_flow,
};
pub use self::state::{MfaFlowData, format_recovery_code, normalize_recovery_code};
use self::verify::{MfaProof, mfa_verify_handler};
use self::webauthn::{CredentialAssertionEnvelope, WebAuthnConfig};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MfaFactorSummary {
    pub id: String,
    pub kind: String,
    pub name: String,
    pub created_at: DateTime<Utc>,
    pub last_used_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MfaStatusResponse {
    pub factors: Vec<MfaFactorSummary>,
    pub recovery_codes_remaining: i64,
    pub required: bool,
    pub etag: String,
    pub webauthn_available: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MfaChallengeResponse {
    pub challenge: String,
    pub expires_at: DateTime<Utc>,
    pub methods: Vec<String>,
    pub enrollment_required: bool,
    pub public_key: Option<CredentialAssertionEnvelope>,
    pub webauthn_available: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MfaRecoveryCodesResponse {
    pub recovery_codes: Vec<String>,
}

type FactorRow = (String, String, String, DateTime<Utc>, Option<DateTime<Utc>>);

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.public(
        Method::POST,
        "/api/v1/auth/mfa/verify",
        RouteOptions::default(),
        move |meta: RequestMeta, StrictJson(input): StrictJson<MfaProof>| {
            let s = Arc::clone(&s1);
            async move { mfa_verify_handler(s, meta, input).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.public(
        Method::POST,
        "/api/v1/auth/mfa/enroll",
        RouteOptions::default(),
        move |meta: RequestMeta, StrictJson(input): StrictJson<MfaEnrollInput>| {
            let s = Arc::clone(&s2);
            async move { mfa_bootstrap(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/profile/mfa",
        move |p: AuthPrincipal| {
            let s = Arc::clone(&s3);
            async move { mfa_status(s, p).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/profile/mfa/challenge",
        move |meta: RequestMeta| {
            let s = Arc::clone(&s4);
            async move { mfa_manage_challenge(s, meta).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/profile/mfa/enroll",
        move |meta: RequestMeta, StrictJson(input): StrictJson<MfaEnrollInput>| {
            let s = Arc::clone(&s5);
            async move { mfa_enroll(s, meta, input).await }
        },
    )?;
    let s6 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/profile/mfa/recovery-codes",
        move |meta: RequestMeta| {
            let s = Arc::clone(&s6);
            async move { mfa_recovery_codes(s, meta).await }
        },
    )?;
    let s7 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/profile/mfa/factors/{factor_id}",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s7);
            async move { mfa_remove(s, meta, id.as_uuid()).await }
        },
    )
}

pub async fn local_session(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
) -> Result<RawReply, AccessError> {
    if mfa_configured(&mut **tx, user_id).await? {
        let reply = mfa_challenge(
            state,
            meta,
            tx,
            user_id,
            "login",
            None,
            MfaFlowData::default(),
        )
        .await?;
        return reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"));
    }
    if read_local_mfa_required(&mut **tx).await? {
        let reply = mfa_challenge(
            state,
            meta,
            tx,
            user_id,
            "bootstrap",
            None,
            MfaFlowData::default(),
        )
        .await?;
        return reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"));
    }
    let reply = new_session(state, meta, tx, user_id, SessionAuth::local(false)).await?;
    reply
        .into_raw()
        .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))
}

pub async fn mfa_challenge(
    state: &IdentityState,
    _meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    purpose: &str,
    session: Option<&str>,
    mut data: MfaFlowData,
) -> Result<Reply<MfaChallengeResponse>, AccessError> {
    let credentials = load_webauthn_credentials(state, tx, user_id).await?;
    let mut methods = available_mfa_methods(&mut **tx, user_id).await?;
    let webauthn_cfg = WebAuthnConfig::from_origin(state.access().origin()).ok();
    let mut options = None;
    if !credentials.is_empty()
        && let Some(cfg) = &webauthn_cfg
    {
        let (assertion, wa_session) =
            cfg.begin_login(user_id, &credentials, Duration::minutes(MFA_TTL_MINUTES));
        data.webauthn = Some(wa_session);
        options = Some(assertion);
        methods.push("webauthn".to_owned());
    }
    if purpose != "bootstrap" && methods.is_empty() {
        return Err(Problem::fail(
            403,
            "mfa_recovery_required",
            "No enrolled factor is available at this public origin. Restore the WebAuthn origin or use offline account recovery.",
        )
        .into());
    }
    let (token, expires_at) = store_mfa_flow(
        state.access(),
        tx,
        MfaFlow {
            id: new_uuid_v7(),
            user_id: user_id.to_owned(),
            session_id: session.map(str::to_owned),
            secret_id: None,
            purpose: purpose.to_owned(),
            data,
        },
    )
    .await?;
    Ok(Reply::ok(MfaChallengeResponse {
        challenge: token,
        expires_at,
        methods,
        enrollment_required: purpose == "bootstrap",
        public_key: options,
        webauthn_available: webauthn_cfg.is_some(),
    })
    .with_status(StatusCode::ACCEPTED))
}

async fn mfa_status(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<MfaStatusResponse>, AccessError> {
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let rows: Vec<FactorRow> = sqlx::query_as(
        "SELECT id::text, kind, name, created_at, last_used_at \
         FROM olp.mfa_factors WHERE user_id = $1 ORDER BY created_at",
    )
    .bind(user_uuid)
    .fetch_all(state.access().pool())
    .await?;
    let factors = rows
        .into_iter()
        .map(|row| MfaFactorSummary {
            id: row.0,
            kind: row.1,
            name: row.2,
            created_at: row.3,
            last_used_at: row.4,
        })
        .collect();
    let (remaining, revision): (i64, String) = sqlx::query_as(
        "SELECT (SELECT count(*) FROM olp.mfa_recovery_codes WHERE user_id = $1), mfa_revision::text \
         FROM olp.users WHERE id = $1",
    )
    .bind(user_uuid)
    .fetch_one(state.access().pool())
    .await?;
    let required = read_local_mfa_required(state.access().pool()).await?;
    let webauthn_available = WebAuthnConfig::from_origin(state.access().origin()).is_ok();
    Ok(Reply::detail(
        MfaStatusResponse {
            factors,
            recovery_codes_remaining: remaining,
            required,
            etag: revision.clone(),
            webauthn_available,
        },
        revision,
    ))
}

async fn mfa_manage_challenge(
    state: Arc<IdentityState>,
    meta: RequestMeta,
) -> Result<RawReply, AccessError> {
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                if !mfa_configured(&mut **tx, &principal.user.id).await? {
                    return Err(Problem::fail(
                        428,
                        "reauthentication_required",
                        "Confirm your password or linked identity before enrolling your first factor.",
                    )
                    .into());
                }
                let reply = mfa_challenge(
                    &state_clone,
                    &meta_clone,
                    tx,
                    &principal.user.id,
                    "manage",
                    Some(&principal.session_id),
                    MfaFlowData {
                        recent_purpose: "mfa_manage".to_owned(),
                        ..MfaFlowData::default()
                    },
                )
                .await?;
                Ok((reply, AuditEvent::default()))
            })
        })
        .await
}

async fn mfa_remove(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    factor_uuid: Uuid,
) -> Result<RawReply, AccessError> {
    let headers_lock = meta.headers.clone();
    let headers_apply = meta.headers.clone();
    let state_apply = Arc::clone(&state);
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    check_mfa_revision(&headers_lock, tx, principal).await?;
                    let user_uuid =
                        Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                    let _locked: Uuid = sqlx::query_scalar(
                        "SELECT id FROM olp.mfa_factors WHERE id = $1 AND user_id = $2 FOR UPDATE",
                    )
                    .bind(factor_uuid)
                    .bind(user_uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    Ok(())
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    state_apply
                        .access()
                        .consume_recent(tx, &headers_apply, principal, "mfa_manage", "")
                        .await?;
                    delete_mfa_factor(tx, &principal.user.id, &principal.session_id, factor_uuid)
                        .await?;
                    Ok((
                        Reply::no_content(),
                        AuditEvent::success("mfa.remove", "mfa_factor", factor_uuid.to_string()),
                    ))
                })
            },
        )
        .await
}

async fn delete_mfa_factor(
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    session_id: &str,
    factor_uuid: Uuid,
) -> Result<(), AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let count: i64 = sqlx::query_scalar("SELECT count(*) FROM olp.mfa_factors WHERE user_id = $1")
        .bind(user_uuid)
        .fetch_one(&mut **tx)
        .await?;
    if read_local_mfa_required(&mut **tx).await? && count <= 1 {
        return Err(Problem::fail(
            409,
            "mfa_required",
            "Enroll a replacement before removing your last required factor.",
        )
        .into());
    }
    let deleted = sqlx::query("DELETE FROM olp.mfa_factors WHERE id = $1 AND user_id = $2")
        .bind(factor_uuid)
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    if deleted.rows_affected() != 1 {
        return Err(Problem::not_found().into());
    }
    delete_by_id(tx, &[factor_uuid]).await?;
    sqlx::query("UPDATE olp.users SET mfa_revision = uuidv7() WHERE id = $1")
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    if count == 1 {
        sqlx::query(
            "UPDATE olp.sessions SET mfa_verified = false WHERE user_id = $1 AND auth_method = 'local'",
        )
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
        sqlx::query("DELETE FROM olp.mfa_recovery_codes WHERE user_id = $1")
            .bind(user_uuid)
            .execute(&mut **tx)
            .await?;
    }
    if let Ok(session_uuid) = Uuid::parse_str(session_id) {
        sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1 AND id <> $2")
            .bind(user_uuid)
            .bind(session_uuid)
            .execute(&mut **tx)
            .await?;
    }
    Ok(())
}

async fn mfa_recovery_codes(
    state: Arc<IdentityState>,
    meta: RequestMeta,
) -> Result<RawReply, AccessError> {
    let state_clone = Arc::clone(&state);
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                check_mfa_revision(&headers, tx, principal).await?;
                state_clone
                    .access()
                    .consume_recent(tx, &headers, principal, "mfa_manage", "")
                    .await?;
                if !mfa_configured(&mut **tx, &principal.user.id).await? {
                    return Err(Problem::fail(
                        409,
                        "mfa_not_enrolled",
                        "Enroll a factor before creating recovery codes.",
                    )
                    .into());
                }
                let codes =
                    replace_recovery_codes(state_clone.access(), tx, &principal.user.id).await?;
                let user_uuid =
                    Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
                sqlx::query("UPDATE olp.users SET mfa_revision = uuidv7() WHERE id = $1")
                    .bind(user_uuid)
                    .execute(&mut **tx)
                    .await?;
                Ok((
                    Reply::ok(MfaRecoveryCodesResponse {
                        recovery_codes: codes,
                    }),
                    AuditEvent::success("mfa.recovery.rotate", "user", &principal.user.id),
                ))
            })
        })
        .await
}
