use chrono::{DateTime, Duration, Utc};
use olp_access::{AccessError, AccessServer, Principal, RequestMeta, check_if_match};
use olp_domain::problem::Problem;
use olp_platform::secrets::{DigestPurpose, SealPurpose, delete_by_id, random_token};
use rand::Rng;
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::shared::{is_local_login_enabled, read_secret_tx};
use crate::state::IdentityState;

use super::webauthn::{StoredCredential, WebAuthnSession};

pub const MFA_TTL_MINUTES: i64 = 5;

const MFA_FLOW_SELECT_SQL: &str = "\
SELECT c.id::text, c.user_id::text, c.user_etag::text, c.mfa_revision::text, \
       c.session_id::text, c.secret_id::text, c.purpose, c.data \
FROM olp.mfa_challenges c \
JOIN olp.users u ON u.id = c.user_id \
WHERE c.digest = $1 AND c.expires_at > clock_timestamp() AND c.attempts < 5 \
  AND u.etag = c.user_etag AND u.mfa_revision = c.mfa_revision \
  AND u.active AND u.oidc_authorized";

const MFA_FLOW_SELECT_LOCK_SQL: &str = "\
SELECT c.id::text, c.user_id::text, c.user_etag::text, c.mfa_revision::text, \
       c.session_id::text, c.secret_id::text, c.purpose, c.data \
FROM olp.mfa_challenges c \
JOIN olp.users u ON u.id = c.user_id \
WHERE c.digest = $1 AND c.expires_at > clock_timestamp() AND c.attempts < 5 \
  AND u.etag = c.user_etag AND u.mfa_revision = c.mfa_revision \
  AND u.active AND u.oidc_authorized \
FOR UPDATE OF c";

#[derive(Debug, Default, Clone, Serialize, Deserialize)]
pub struct MfaFlowData {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub webauthn: Option<WebAuthnSession>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub recent_purpose: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub recent_resource: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub name: String,
}

#[derive(Debug, Clone)]
pub(crate) struct MfaFlow {
    pub id: String,
    pub user_id: String,
    pub session_id: Option<String>,
    pub secret_id: Option<String>,
    pub purpose: String,
    pub data: MfaFlowData,
}

type MfaFlowRow = (
    String,
    String,
    String,
    String,
    Option<String>,
    Option<String>,
    String,
    Json<MfaFlowData>,
);

pub(crate) async fn check_mfa_revision(
    headers: &http::HeaderMap,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
) -> Result<(), AccessError> {
    let user_uuid = Uuid::parse_str(&principal.user.id).map_err(|_| Problem::not_found())?;
    let revision: String =
        sqlx::query_scalar("SELECT mfa_revision::text FROM olp.users WHERE id = $1")
            .bind(user_uuid)
            .fetch_one(&mut **tx)
            .await?;
    check_if_match(headers, &revision)?;
    Ok(())
}

pub(crate) async fn load_webauthn_credentials(
    state: &IdentityState,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
) -> Result<Vec<StoredCredential>, AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let ids: Vec<Uuid> = sqlx::query_scalar(
        "SELECT id FROM olp.mfa_factors WHERE user_id = $1 AND kind = 'webauthn' ORDER BY id FOR UPDATE",
    )
    .bind(user_uuid)
    .fetch_all(&mut **tx)
    .await?;
    let mut credentials = Vec::with_capacity(ids.len());
    for factor_uuid in ids {
        let raw = read_secret_tx(
            state.access().key_ring(),
            tx,
            state.access().installation(),
            factor_uuid,
            SealPurpose::MfaWebAuthn,
        )
        .await?;
        let cred: StoredCredential = serde_json::from_slice(&raw)
            .map_err(|_| AccessError::Unexpected("webauthn_unmarshal_failed"))?;
        credentials.push(cred);
    }
    Ok(credentials)
}

pub(crate) async fn available_mfa_methods<'e, E>(
    executor: E,
    user_id: &str,
) -> Result<Vec<String>, AccessError>
where
    E: PgExecutor<'e>,
{
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    let (has_totp, has_recovery): (bool, bool) = sqlx::query_as(
        "SELECT EXISTS(SELECT 1 FROM olp.mfa_factors WHERE user_id = $1 AND kind = 'totp'), \
                EXISTS(SELECT 1 FROM olp.mfa_recovery_codes WHERE user_id = $1)",
    )
    .bind(user_uuid)
    .fetch_one(executor)
    .await?;
    let mut methods = Vec::new();
    if has_totp {
        methods.push("totp".to_owned());
    }
    if has_recovery {
        methods.push("recovery".to_owned());
    }
    Ok(methods)
}

pub(crate) async fn store_mfa_flow(
    server: &AccessServer,
    tx: &mut Transaction<'_, Postgres>,
    flow: MfaFlow,
) -> Result<(String, DateTime<Utc>), AccessError> {
    let user_uuid = Uuid::parse_str(&flow.user_id).map_err(|_| Problem::not_found())?;
    let abandoned: Vec<Uuid> = sqlx::query_scalar(
        "WITH expired AS ( \
             DELETE FROM olp.mfa_challenges \
             WHERE expires_at <= clock_timestamp() \
                OR (user_id = $1 AND id IN (SELECT id FROM olp.mfa_challenges WHERE user_id = $1 ORDER BY created_at DESC OFFSET 7)) \
             RETURNING secret_id \
         ) \
         SELECT secret_id FROM expired \
         WHERE secret_id IS NOT NULL \
           AND NOT EXISTS (SELECT 1 FROM olp.mfa_factors WHERE mfa_factors.id = expired.secret_id)",
    )
    .bind(user_uuid)
    .fetch_all(&mut **tx)
    .await?;
    if !abandoned.is_empty() {
        delete_by_id(tx, &abandoned).await?;
    }
    let token = random_token();
    let until = Utc::now() + Duration::minutes(MFA_TTL_MINUTES);
    let flow_uuid = Uuid::parse_str(&flow.id).map_err(|_| Problem::not_found())?;
    let session_uuid = flow
        .session_id
        .as_deref()
        .and_then(|s| Uuid::parse_str(s).ok());
    let secret_uuid = flow
        .secret_id
        .as_deref()
        .and_then(|s| Uuid::parse_str(s).ok());
    let digest = server
        .auth_key()
        .digest(DigestPurpose::MfaChallenge, &token);
    sqlx::query(
        "INSERT INTO olp.mfa_challenges \
         (id, digest, user_id, user_etag, mfa_revision, session_id, purpose, data, secret_id, expires_at) \
         SELECT $1, $2, u.id, u.etag, u.mfa_revision, $4, $5, $6, $7, $8 \
         FROM olp.users u WHERE u.id = $3 AND active AND oidc_authorized",
    )
    .bind(flow_uuid)
    .bind(digest.as_slice())
    .bind(user_uuid)
    .bind(session_uuid)
    .bind(&flow.purpose)
    .bind(Json(&flow.data))
    .bind(secret_uuid)
    .bind(until)
    .execute(&mut **tx)
    .await?;
    Ok((token, until))
}

pub(crate) async fn load_mfa_flow(
    server: &AccessServer,
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    token: &str,
) -> Result<MfaFlow, AccessError> {
    if token.len() > 256 {
        return Err(
            Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.").into(),
        );
    }
    let digest = server.auth_key().digest(DigestPurpose::MfaChallenge, token);
    let row: Option<MfaFlowRow> = sqlx::query_as(MFA_FLOW_SELECT_LOCK_SQL)
        .bind(digest.as_slice())
        .fetch_optional(&mut **tx)
        .await?;
    let flow = flow_from_row(row)?;
    let Some(expected_session) = flow.session_id.as_deref() else {
        if !is_local_login_enabled(server, &mut **tx).await? {
            return Err(Problem::fail(
                401,
                "mfa_challenge_invalid",
                "Local sign-in is unavailable. Start authentication again.",
            )
            .into());
        }
        return Ok(flow);
    };
    let principal = server
        .authenticate_tx(tx, &meta.method, &meta.headers)
        .await
        .map_err(|_| Problem::fail(401, "mfa_challenge_invalid", "Start authentication again."))?;
    if principal.session_id != expected_session || principal.user.id != flow.user_id {
        return Err(
            Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.").into(),
        );
    }
    Ok(flow)
}

pub(crate) async fn read_mfa_flow_pool(
    server: &AccessServer,
    meta: &RequestMeta,
    token: &str,
) -> Result<MfaFlow, AccessError> {
    if token.len() > 256 {
        return Err(
            Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.").into(),
        );
    }
    let digest = server.auth_key().digest(DigestPurpose::MfaChallenge, token);
    let row: Option<MfaFlowRow> = sqlx::query_as(MFA_FLOW_SELECT_SQL)
        .bind(digest.as_slice())
        .fetch_optional(server.pool())
        .await?;
    let flow = flow_from_row(row)?;
    let Some(expected_session) = flow.session_id.as_deref() else {
        if !is_local_login_enabled(server, server.pool()).await? {
            return Err(Problem::fail(
                401,
                "mfa_challenge_invalid",
                "Local sign-in is unavailable. Start authentication again.",
            )
            .into());
        }
        return Ok(flow);
    };
    let principal = server
        .authenticate_pool(&meta.method, &meta.headers)
        .await
        .map_err(|_| Problem::fail(401, "mfa_challenge_invalid", "Start authentication again."))?;
    if principal.session_id != expected_session || principal.user.id != flow.user_id {
        return Err(
            Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.").into(),
        );
    }
    Ok(flow)
}

fn flow_from_row(row: Option<MfaFlowRow>) -> Result<MfaFlow, AccessError> {
    let Some(row) = row else {
        return Err(
            Problem::fail(401, "mfa_challenge_invalid", "Start authentication again.").into(),
        );
    };
    Ok(MfaFlow {
        id: row.0,
        user_id: row.1,
        session_id: row.4,
        secret_id: row.5,
        purpose: row.6,
        data: row.7.0,
    })
}

pub fn format_recovery_code(raw: [u8; 16]) -> (String, String) {
    let normalized = hex::encode_upper(raw);
    let formatted = format!(
        "{}-{}-{}-{}",
        &normalized[..8],
        &normalized[8..16],
        &normalized[16..24],
        &normalized[24..]
    );
    (formatted, normalized)
}

pub fn normalize_recovery_code(input: &str) -> Option<String> {
    let code: String = input
        .trim()
        .chars()
        .filter(|&c| c != '-')
        .map(|c| c.to_ascii_uppercase())
        .collect();
    if code.len() != 32 || !code.bytes().all(|b| b.is_ascii_hexdigit()) {
        return None;
    }
    Some(code)
}

pub(crate) async fn replace_recovery_codes(
    server: &AccessServer,
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
) -> Result<Vec<String>, AccessError> {
    let user_uuid = Uuid::parse_str(user_id).map_err(|_| Problem::not_found())?;
    sqlx::query("DELETE FROM olp.mfa_recovery_codes WHERE user_id = $1")
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    let mut codes = Vec::with_capacity(10);
    for _ in 0..10 {
        let mut raw = [0_u8; 16];
        rand::rng().fill_bytes(&mut raw);
        let (formatted, normalized) = format_recovery_code(raw);
        let digest = server.auth_key().digest(
            DigestPurpose::MfaRecovery,
            &format!("{user_id}:{normalized}"),
        );
        sqlx::query("INSERT INTO olp.mfa_recovery_codes(user_id, digest) VALUES($1, $2)")
            .bind(user_uuid)
            .bind(digest.as_slice())
            .execute(&mut **tx)
            .await?;
        codes.push(formatted);
    }
    Ok(codes)
}
