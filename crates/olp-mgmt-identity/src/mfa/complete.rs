use http::StatusCode;
use olp_access::{AccessError, Actor, RawReply, Reply, RequestMeta, audit_record};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::secrets::{SealPurpose, clear_expiry};
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::sessions::{SessionResponse, grant_recent, new_session};
use crate::shared::{SessionAuth, is_local_login_enabled};
use crate::state::IdentityState;

use super::state::{MfaFlow, replace_recovery_codes};
use super::webauthn::StoredCredential;

#[derive(Debug, Clone, Serialize, Deserialize)]
struct MfaEnrolledResponse {
    enrolled: bool,
    recovery_codes: Option<Vec<String>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct MfaBootstrapEnrolledResponse {
    session: SessionResponse,
    recovery_codes: Vec<String>,
}

pub(super) async fn activate_mfa(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    credential: Option<&StoredCredential>,
    counter: i64,
) -> Result<Option<Vec<String>>, AccessError> {
    let user_uuid = Uuid::parse_str(&flow.user_id).map_err(|_| Problem::not_found())?;
    let count: i64 = sqlx::query_scalar("SELECT count(*) FROM olp.mfa_factors WHERE user_id = $1")
        .bind(user_uuid)
        .fetch_one(&mut **tx)
        .await?;
    if count >= 10 {
        return Err(Problem::fail(
            409,
            "mfa_factor_limit",
            "At most ten factors may be enrolled.",
        )
        .into());
    }
    let (factor_uuid, kind, cred_id) = store_mfa_factor_secret(state, tx, flow, credential).await?;
    sqlx::query(
        "INSERT INTO olp.mfa_factors(id, user_id, kind, name, credential_id, last_counter) \
         VALUES($1, $2, $3, $4, $5, $6)",
    )
    .bind(factor_uuid)
    .bind(user_uuid)
    .bind(kind)
    .bind(&flow.data.name)
    .bind(cred_id)
    .bind(counter)
    .execute(&mut **tx)
    .await?;
    sqlx::query("UPDATE olp.users SET mfa_revision = uuidv7() WHERE id = $1")
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    if let Some(session_id) = flow.session_id.as_deref()
        && let Ok(session_uuid) = Uuid::parse_str(session_id)
    {
        sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1 AND id <> $2")
            .bind(user_uuid)
            .bind(session_uuid)
            .execute(&mut **tx)
            .await?;
        sqlx::query("UPDATE olp.sessions SET mfa_verified = true WHERE id = $1")
            .bind(session_uuid)
            .execute(&mut **tx)
            .await?;
    }
    audit_record(
        tx,
        meta,
        &Actor::user(&flow.user_id),
        "mfa.enroll",
        "mfa_factor",
        &factor_uuid.to_string(),
        "success",
    )
    .await?;
    if count == 0 {
        let codes = replace_recovery_codes(state.access(), tx, &flow.user_id).await?;
        return Ok(Some(codes));
    }
    Ok(None)
}

async fn store_mfa_factor_secret(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    credential: Option<&StoredCredential>,
) -> Result<(Uuid, &'static str, Option<Vec<u8>>), AccessError> {
    if let Some(cred) = credential {
        let id = Uuid::parse_str(&new_uuid_v7()).map_err(|_| Problem::not_found())?;
        let raw = serde_json::to_vec(cred)
            .map_err(|_| AccessError::Unexpected("webauthn_marshal_failed"))?;
        state
            .access()
            .key_ring()
            .store(
                tx,
                state.access().installation(),
                id,
                SealPurpose::MfaWebAuthn,
                &raw,
                None,
            )
            .await?;
        return Ok((id, "webauthn", Some(cred.id.clone())));
    }
    let Some(secret_id) = flow.secret_id.as_deref() else {
        return Err(Problem::fail(401, "mfa_challenge_invalid", "Start enrollment again.").into());
    };
    let secret_uuid = Uuid::parse_str(secret_id).map_err(|_| Problem::not_found())?;
    clear_expiry(tx, secret_uuid).await?;
    Ok((secret_uuid, "totp", None))
}

pub(super) async fn complete_mfa_outcome(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    codes: Option<Vec<String>>,
) -> Result<RawReply, AccessError> {
    if flow.purpose == "login" || flow.session_id.is_none() {
        return complete_local_session(
            state,
            meta,
            tx,
            &flow.user_id,
            flow.session_id.is_none(),
            codes,
        )
        .await;
    }
    if flow.purpose == "manage" || flow.purpose == "reauth" {
        let principal = state
            .access()
            .authenticate_tx(tx, &meta.method, &meta.headers)
            .await?;
        let purpose = if flow.data.recent_purpose.is_empty() {
            "mfa_manage"
        } else {
            &flow.data.recent_purpose
        };
        let reply = grant_recent(
            state,
            tx,
            &principal,
            purpose,
            &flow.data.recent_resource,
            true,
        )
        .await?;
        return reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"));
    }
    let session_id = flow.session_id.as_deref().ok_or_else(|| {
        Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.")
    })?;
    let session_uuid = Uuid::parse_str(session_id).map_err(|_| Problem::not_found())?;
    let method: String = sqlx::query_scalar("SELECT auth_method FROM olp.sessions WHERE id = $1")
        .bind(session_uuid)
        .fetch_one(&mut **tx)
        .await?;
    sqlx::query("DELETE FROM olp.sessions WHERE id = $1")
        .bind(session_uuid)
        .execute(&mut **tx)
        .await?;
    let session_reply = new_session(
        state,
        meta,
        tx,
        &flow.user_id,
        SessionAuth { method, mfa: true },
    )
    .await?;
    let mut reply = Reply::ok(MfaEnrolledResponse {
        enrolled: true,
        recovery_codes: codes,
    })
    .with_status(StatusCode::OK)
    .with_cookies(session_reply.cookies);
    if let Some(csrf) = session_reply.csrf {
        reply = reply.with_csrf(csrf);
    }
    reply
        .into_raw()
        .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))
}

async fn complete_local_session(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    bootstrap: bool,
    codes: Option<Vec<String>>,
) -> Result<RawReply, AccessError> {
    if !is_local_login_enabled(state.access(), &mut **tx).await? {
        return Err(
            Problem::fail(401, "local_login_disabled", "Local sign-in is unavailable.").into(),
        );
    }
    let session_reply = new_session(state, meta, tx, user_id, SessionAuth::local(true)).await?;
    if let (Some(recovery_codes), true, Some(session)) =
        (codes, bootstrap, session_reply.body.clone())
    {
        let mut reply = Reply::created(MfaBootstrapEnrolledResponse {
            session,
            recovery_codes,
        })
        .with_cookies(session_reply.cookies);
        if let Some(csrf) = session_reply.csrf {
            reply = reply.with_csrf(csrf);
        }
        return reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"));
    }
    session_reply
        .into_raw()
        .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))
}
