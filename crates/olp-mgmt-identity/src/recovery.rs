use http::{HeaderMap, Method};
use olp_access::{AccessError, Actor, RequestMeta, audit_record};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::secrets::{SecretError, delete_by_id, hash_password};
use serde::{Deserialize, Serialize};
use sqlx::{PgPool, Postgres, Transaction};
use thiserror::Error;
use uuid::Uuid;

use crate::validation::{normalize_email, validate_password};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RecoveryResult {
    pub id: String,
    pub email: String,
    pub password_recovered: bool,
    pub mfa_reset: bool,
}

#[derive(Debug, Error)]
pub enum RecoveryError {
    #[error("account recovery failed")]
    Failed,
    #[error(transparent)]
    Problem(#[from] Problem),
    #[error(transparent)]
    Access(#[from] AccessError),
    #[error(transparent)]
    Database(#[from] sqlx::Error),
    #[error(transparent)]
    Secret(#[from] SecretError),
}

pub async fn recover_password(
    pool: &PgPool,
    address: &str,
    secret: &str,
    reset_mfa: bool,
) -> Result<RecoveryResult, RecoveryError> {
    let normalized_email = normalize_email(address)?;
    validate_password(secret)?;
    let secret_owned = secret.to_owned();
    let hash = tokio::task::spawn_blocking(move || hash_password(&secret_owned))
        .await
        .map_err(|_| RecoveryError::Failed)??;

    let mut tx = pool.begin().await?;
    let user_id = recover_user_password(&mut tx, &normalized_email, &hash, reset_mfa).await?;
    tx.commit().await?;
    Ok(RecoveryResult {
        id: user_id,
        email: normalized_email,
        password_recovered: true,
        mfa_reset: reset_mfa,
    })
}

async fn recover_user_password(
    tx: &mut Transaction<'_, Postgres>,
    address: &str,
    hash: &str,
    clear_mfa: bool,
) -> Result<String, RecoveryError> {
    sqlx::query("SELECT id FROM olp.installation WHERE singleton FOR UPDATE")
        .execute(&mut **tx)
        .await?;
    let row: Option<(Uuid, bool)> =
        sqlx::query_as("SELECT id, active FROM olp.users WHERE email = $1 FOR UPDATE")
            .bind(address)
            .fetch_optional(&mut **tx)
            .await?;
    let Some((user_uuid, true)) = row else {
        return Err(RecoveryError::Failed);
    };
    let user_id = user_uuid.to_string();
    let new_etag = Uuid::parse_str(&new_uuid_v7()).map_err(|_| RecoveryError::Failed)?;
    sqlx::query(
        "UPDATE olp.users SET password_hash = $1, etag = $2, updated_at = now() WHERE id = $3",
    )
    .bind(hash)
    .bind(new_etag)
    .bind(user_uuid)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "DELETE FROM olp.recent_auth WHERE session_id IN (SELECT id FROM olp.sessions WHERE user_id = $1)",
    )
    .bind(user_uuid)
    .execute(&mut **tx)
    .await?;
    sqlx::query("DELETE FROM olp.sessions WHERE user_id = $1")
        .bind(user_uuid)
        .execute(&mut **tx)
        .await?;
    let empty_meta = empty_request_meta();
    if clear_mfa {
        clear_recovered_mfa(tx, &empty_meta, user_uuid, &user_id).await?;
    }
    audit_record(
        tx,
        &empty_meta,
        &Actor::System,
        "user.password_recover",
        "user",
        &user_id,
        "success",
    )
    .await?;
    Ok(user_id)
}

async fn clear_recovered_mfa(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    user_uuid: Uuid,
    user_id: &str,
) -> Result<(), RecoveryError> {
    let secret_ids: Vec<Uuid> = sqlx::query_scalar(
        "SELECT id FROM olp.mfa_factors WHERE user_id = $1 \
         UNION \
         SELECT secret_id FROM olp.mfa_challenges WHERE user_id = $1 AND secret_id IS NOT NULL",
    )
    .bind(user_uuid)
    .fetch_all(&mut **tx)
    .await?;
    for query in [
        "DELETE FROM olp.mfa_challenges WHERE user_id = $1",
        "DELETE FROM olp.mfa_factors WHERE user_id = $1",
        "DELETE FROM olp.mfa_recovery_codes WHERE user_id = $1",
        "UPDATE olp.users SET mfa_revision = uuidv7() WHERE id = $1",
    ] {
        sqlx::query(query)
            .bind(user_uuid)
            .execute(&mut **tx)
            .await?;
    }
    if !secret_ids.is_empty() {
        delete_by_id(tx, &secret_ids).await?;
    }
    audit_record(
        tx,
        meta,
        &Actor::System,
        "user.mfa_recover",
        "user",
        user_id,
        "success",
    )
    .await?;
    Ok(())
}

fn empty_request_meta() -> RequestMeta {
    RequestMeta {
        method: Method::POST,
        path: String::new(),
        headers: HeaderMap::new(),
        client_ip: String::new(),
        requirement: None,
    }
}
