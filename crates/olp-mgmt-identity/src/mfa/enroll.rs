use std::sync::Arc;

use chrono::{DateTime, Duration, Utc};
use olp_access::{AccessError, AuditEvent, RawReply, Reply, RequestMeta, unlocked};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::{Problem, validate_text};
use olp_platform::secrets::SealPurpose;
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::shared::{admit_auth, load_user, mfa_configured};
use crate::state::IdentityState;

use super::state::{
    MFA_TTL_MINUTES, MfaFlow, MfaFlowData, load_mfa_flow, load_webauthn_credentials, store_mfa_flow,
};
use super::totp::generate_totp;
use super::webauthn::{CredentialCreationEnvelope, WebAuthnConfig};

#[derive(Debug, Clone, Deserialize)]
pub(super) struct MfaEnrollInput {
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub challenge: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MfaEnrollmentResponse {
    pub kind: String,
    pub challenge: String,
    pub expires_at: DateTime<Utc>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub secret: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub otpauth_url: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub qr_code: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub public_key: Option<CredentialCreationEnvelope>,
}

pub(super) async fn mfa_enroll(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: MfaEnrollInput,
) -> Result<RawReply, AccessError> {
    validate_enroll_input(&input)?;
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                state_clone
                    .access()
                    .consume_recent(tx, &meta_clone.headers, principal, "mfa_manage", "")
                    .await?;
                let reply = start_mfa_enrollment(
                    &state_clone,
                    tx,
                    &input,
                    &principal.user.id,
                    Some(&principal.session_id),
                )
                .await?;
                Ok((reply, AuditEvent::default()))
            })
        })
        .await
}

pub(super) async fn mfa_bootstrap(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: MfaEnrollInput,
) -> Result<RawReply, AccessError> {
    admit_auth(state.access(), &meta, "mfa_enrollment", "").await?;
    validate_enroll_input(&input)?;
    let state_clone = Arc::clone(&state);
    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                let parent =
                    load_mfa_flow(state_clone.access(), tx, &meta, &input.challenge).await?;
                let enabled = mfa_configured(&mut **tx, &parent.user_id).await?;
                if parent.purpose != "bootstrap" || enabled {
                    return Err(Problem::fail(
                        401,
                        "mfa_challenge_invalid",
                        "Start sign-in again.",
                    )
                    .into());
                }
                let parent_uuid = Uuid::parse_str(&parent.id).map_err(|_| Problem::not_found())?;
                sqlx::query("DELETE FROM olp.mfa_challenges WHERE id = $1")
                    .bind(parent_uuid)
                    .execute(&mut **tx)
                    .await?;
                let reply =
                    start_mfa_enrollment(&state_clone, tx, &input, &parent.user_id, None).await?;
                let raw = reply
                    .into_raw()
                    .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
                Ok((raw, true))
            })
        })
        .await
}

fn validate_enroll_input(input: &MfaEnrollInput) -> Result<(), Problem> {
    if input.kind != "totp" && input.kind != "webauthn" {
        return Err(Problem::invalid("kind", "Use totp or webauthn."));
    }
    validate_text("name", &input.name, 100)
}

async fn start_mfa_enrollment(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    input: &MfaEnrollInput,
    user_id: &str,
    session_id: Option<&str>,
) -> Result<Reply<MfaEnrollmentResponse>, AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let (count, has_totp): (i64, bool) = sqlx::query_as(
        "SELECT count(*), COALESCE(bool_or(kind = 'totp'), false) FROM olp.mfa_factors WHERE user_id = $1",
    )
    .bind(user_uuid)
    .fetch_one(&mut **tx)
    .await?;
    if count >= 10 || (input.kind == "totp" && has_totp) {
        return Err(Problem::fail(
            409,
            "mfa_factor_limit",
            "Remove an existing authenticator before replacing it; at most ten factors and one TOTP authenticator are allowed.",
        )
        .into());
    }
    let (flow, mut response) = if input.kind == "totp" {
        build_totp_enrollment(state, tx, user_id, &input.name, session_id).await?
    } else {
        build_webauthn_enrollment(state, tx, user_id, &input.name, session_id).await?
    };
    let (token, expires_at) = store_mfa_flow(state.access(), tx, flow).await?;
    response.challenge = token;
    response.expires_at = expires_at;
    Ok(Reply::ok(response))
}

async fn build_totp_enrollment(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    name: &str,
    session_id: Option<&str>,
) -> Result<(MfaFlow, MfaEnrollmentResponse), AccessError> {
    let user = load_user(&mut **tx, user_id).await?;
    let key = generate_totp("OpenLLMProxy", &user.email);
    let secret_id = new_uuid_v7();
    let secret_uuid = Uuid::parse_str(&secret_id).map_err(|_| Problem::not_found())?;
    let expires = Utc::now() + Duration::minutes(MFA_TTL_MINUTES);
    state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            secret_uuid,
            SealPurpose::MfaTotp,
            key.secret.as_bytes(),
            Some(expires),
        )
        .await?;
    let flow = MfaFlow {
        id: new_uuid_v7(),
        user_id: user_id.to_owned(),
        session_id: session_id.map(str::to_owned),
        secret_id: Some(secret_id),
        purpose: "enroll_totp".to_owned(),
        data: MfaFlowData {
            name: name.to_owned(),
            ..MfaFlowData::default()
        },
    };
    let resp = MfaEnrollmentResponse {
        kind: "totp".to_owned(),
        challenge: String::new(),
        expires_at: expires,
        secret: Some(key.secret),
        otpauth_url: Some(key.otpauth_url),
        qr_code: Some(key.qr_code),
        public_key: None,
    };
    Ok((flow, resp))
}

async fn build_webauthn_enrollment(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    name: &str,
    session_id: Option<&str>,
) -> Result<(MfaFlow, MfaEnrollmentResponse), AccessError> {
    let cfg = WebAuthnConfig::from_origin(state.access().origin()).map_err(|_| {
        Problem::invalid(
            "kind",
            "Security keys require an HTTPS DNS public origin, or localhost for development.",
        )
    })?;
    let user = load_user(&mut **tx, user_id).await?;
    let existing = load_webauthn_credentials(state, tx, user_id).await?;
    let (options, wa_session) = cfg.begin_registration(
        user_id,
        &user.email,
        &user.display_name,
        &existing,
        Duration::minutes(MFA_TTL_MINUTES),
    );
    let expires = wa_session.expires;
    let flow = MfaFlow {
        id: new_uuid_v7(),
        user_id: user_id.to_owned(),
        session_id: session_id.map(str::to_owned),
        secret_id: None,
        purpose: "enroll_webauthn".to_owned(),
        data: MfaFlowData {
            name: name.to_owned(),
            webauthn: Some(wa_session),
            ..MfaFlowData::default()
        },
    };
    let resp = MfaEnrollmentResponse {
        kind: "webauthn".to_owned(),
        challenge: String::new(),
        expires_at: expires,
        secret: None,
        otpauth_url: None,
        qr_code: None,
        public_key: Some(options),
    };
    Ok((flow, resp))
}
