use std::sync::Arc;

use chrono::Utc;
use olp_access::{AccessError, Actor, RawReply, RequestMeta, audit_record};
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, SealPurpose};
use serde::Deserialize;
use serde_json::value::RawValue;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::shared::{admit_auth, read_secret_tx};
use crate::state::IdentityState;

use super::complete::{activate_mfa, complete_mfa_outcome};
use super::state::{
    MfaFlow, load_mfa_flow, load_webauthn_credentials, normalize_recovery_code, read_mfa_flow_pool,
};
use super::totp::totp_counter;
use super::webauthn::{StoredCredential, WebAuthnConfig};

#[derive(Debug, Deserialize)]
pub struct MfaProof {
    #[serde(default)]
    pub challenge: String,
    #[serde(default)]
    pub method: String,
    #[serde(default)]
    pub code: String,
    #[serde(default)]
    pub credential: Option<Box<RawValue>>,
}

struct MfaVerification {
    valid: bool,
    credential: Option<StoredCredential>,
    counter: i64,
}

pub async fn mfa_verify_handler(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: MfaProof,
) -> Result<RawReply, AccessError> {
    admit_auth(state.access(), &meta, "mfa_request", "").await?;
    let preflight = read_mfa_flow_pool(state.access(), &meta, &input.challenge).await?;
    admit_auth(state.access(), &meta, "mfa_verify", &preflight.user_id).await?;
    let state_clone = Arc::clone(&state);
    let outcome = state
        .access()
        .serialize(move |tx| {
            Box::pin(async move { finish_mfa_verify(&state_clone, &meta, tx, &input).await })
        })
        .await?;
    outcome.map_err(AccessError::from)
}

async fn finish_mfa_verify(
    state: &IdentityState,
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    input: &MfaProof,
) -> Result<(Result<RawReply, Problem>, bool), AccessError> {
    let flow = load_mfa_flow(state.access(), tx, meta, &input.challenge).await?;
    let result = evaluate_mfa_flow(state, tx, &flow, input).await?;
    if !result.valid {
        return record_mfa_failure(meta, tx, &flow).await;
    }
    let codes = if flow.purpose.starts_with("enroll_") {
        activate_mfa(
            state,
            meta,
            tx,
            &flow,
            result.credential.as_ref(),
            result.counter,
        )
        .await?
    } else {
        None
    };
    let flow_uuid = Uuid::parse_str(&flow.id).map_err(|_| Problem::not_found())?;
    sqlx::query("DELETE FROM olp.mfa_challenges WHERE id = $1")
        .bind(flow_uuid)
        .execute(&mut **tx)
        .await?;
    let reply = complete_mfa_outcome(state, meta, tx, &flow, codes).await?;
    audit_record(
        tx,
        meta,
        &Actor::user(&flow.user_id),
        "mfa.verify",
        "user",
        &flow.user_id,
        "success",
    )
    .await?;
    Ok((Ok(reply), true))
}

async fn record_mfa_failure(
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
) -> Result<(Result<RawReply, Problem>, bool), AccessError> {
    let flow_uuid = Uuid::parse_str(&flow.id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.mfa_challenges SET attempts = attempts + 1 WHERE id = $1 AND attempts < 5",
    )
    .bind(flow_uuid)
    .execute(&mut **tx)
    .await?;
    audit_record(
        tx,
        meta,
        &Actor::user(&flow.user_id),
        "mfa.verify",
        "user",
        &flow.user_id,
        "failure",
    )
    .await?;
    Ok((
        Err(Problem::fail(
            401,
            "mfa_verification_failed",
            "The verification did not succeed. Try another current factor or recovery code.",
        )),
        true,
    ))
}

async fn evaluate_mfa_flow(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    input: &MfaProof,
) -> Result<MfaVerification, AccessError> {
    match flow.purpose.as_str() {
        "login" | "manage" | "reauth" => {
            let valid = verify_mfa_proof(state, tx, flow, input).await?;
            Ok(MfaVerification {
                valid,
                credential: None,
                counter: 0,
            })
        }
        "enroll_totp" => verify_totp_enrollment(state, tx, flow, input).await,
        "enroll_webauthn" => Ok(verify_webauthn_enrollment(state, flow, input)),
        _ => Err(Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.").into()),
    }
}

async fn verify_mfa_proof(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    input: &MfaProof,
) -> Result<bool, AccessError> {
    match input.method.as_str() {
        "totp" => verify_totp_proof(state, tx, &flow.user_id, &input.code).await,
        "recovery" => verify_recovery_proof(state, tx, &flow.user_id, &input.code).await,
        "webauthn" => {
            let raw = input
                .credential
                .as_deref()
                .map(|r| r.get().as_bytes())
                .unwrap_or_default();
            verify_webauthn_proof(state, tx, flow, raw).await
        }
        _ => Ok(false),
    }
}

async fn verify_totp_proof(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    code: &str,
) -> Result<bool, AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let row: Option<(Uuid, i64)> = sqlx::query_as(
        "SELECT id, last_counter FROM olp.mfa_factors WHERE user_id = $1 AND kind = 'totp' FOR UPDATE",
    )
    .bind(user_uuid)
    .fetch_optional(&mut **tx)
    .await?;
    let Some((factor_uuid, last)) = row else {
        return Ok(false);
    };
    let mut secret_bytes = read_secret_tx(
        state.access().key_ring(),
        tx,
        state.access().installation(),
        factor_uuid,
        SealPurpose::MfaTotp,
    )
    .await?;
    let secret = String::from_utf8_lossy(&secret_bytes).into_owned();
    secret_bytes.fill(0);
    let Some(counter) = totp_counter(&secret, code, Utc::now(), last) else {
        return Ok(false);
    };
    sqlx::query("UPDATE olp.mfa_factors SET last_counter = $2, last_used_at = now() WHERE id = $1")
        .bind(factor_uuid)
        .bind(counter)
        .execute(&mut **tx)
        .await?;
    Ok(true)
}

async fn verify_recovery_proof(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    raw_code: &str,
) -> Result<bool, AccessError> {
    let Some(code) = normalize_recovery_code(raw_code) else {
        return Ok(false);
    };
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::MfaRecovery, &format!("{user_id}:{code}"));
    let res = sqlx::query("DELETE FROM olp.mfa_recovery_codes WHERE user_id = $1 AND digest = $2")
        .bind(user_uuid)
        .bind(digest.as_slice())
        .execute(&mut **tx)
        .await?;
    Ok(res.rows_affected() == 1)
}

async fn verify_webauthn_proof(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    raw_credential: &[u8],
) -> Result<bool, AccessError> {
    let Some(session) = flow.data.webauthn.as_ref() else {
        return Ok(false);
    };
    if raw_credential.is_empty() {
        return Ok(false);
    }
    let Ok(cfg) = WebAuthnConfig::from_origin(state.access().origin()) else {
        return Ok(false);
    };
    let credentials = load_webauthn_credentials(state, tx, &flow.user_id).await?;
    let Ok(updated) = cfg.verify_assertion(session, &credentials, raw_credential, Utc::now())
    else {
        return Ok(false);
    };
    let user_uuid = Uuid::parse_str(&flow.user_id).map_err(|_| Problem::not_found())?;
    let factor_uuid: Uuid = sqlx::query_scalar(
        "SELECT id FROM olp.mfa_factors WHERE user_id = $1 AND credential_id = $2 FOR UPDATE",
    )
    .bind(user_uuid)
    .bind(&updated.id)
    .fetch_one(&mut **tx)
    .await?;
    let raw = serde_json::to_vec(&updated)
        .map_err(|_| AccessError::Unexpected("webauthn_marshal_failed"))?;
    state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            factor_uuid,
            SealPurpose::MfaWebAuthn,
            &raw,
            None,
        )
        .await?;
    sqlx::query("UPDATE olp.mfa_factors SET last_used_at = now() WHERE id = $1")
        .bind(factor_uuid)
        .execute(&mut **tx)
        .await?;
    Ok(true)
}

async fn verify_totp_enrollment(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    flow: &MfaFlow,
    input: &MfaProof,
) -> Result<MfaVerification, AccessError> {
    let Some(secret_id) = flow.secret_id.as_deref() else {
        return Ok(MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        });
    };
    if input.method != "totp" {
        return Ok(MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        });
    }
    let secret_uuid = Uuid::parse_str(secret_id).map_err(|_| Problem::not_found())?;
    let mut secret_bytes = read_secret_tx(
        state.access().key_ring(),
        tx,
        state.access().installation(),
        secret_uuid,
        SealPurpose::MfaTotp,
    )
    .await?;
    let secret = String::from_utf8_lossy(&secret_bytes).into_owned();
    secret_bytes.fill(0);
    match totp_counter(&secret, &input.code, Utc::now(), -1) {
        Some(counter) => Ok(MfaVerification {
            valid: true,
            credential: None,
            counter,
        }),
        None => Ok(MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        }),
    }
}

fn verify_webauthn_enrollment(
    state: &IdentityState,
    flow: &MfaFlow,
    input: &MfaProof,
) -> MfaVerification {
    let (Some(session), Some(raw)) = (flow.data.webauthn.as_ref(), input.credential.as_deref())
    else {
        return MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        };
    };
    if input.method != "webauthn" {
        return MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        };
    }
    let Ok(cfg) = WebAuthnConfig::from_origin(state.access().origin()) else {
        return MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        };
    };
    match cfg.verify_registration(session, raw.get().as_bytes(), Utc::now()) {
        Ok(cred) => MfaVerification {
            valid: true,
            credential: Some(cred),
            counter: 0,
        },
        Err(_) => MfaVerification {
            valid: false,
            credential: None,
            counter: 0,
        },
    }
}
