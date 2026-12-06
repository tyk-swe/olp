use olp_platform::database::{advance_installation_authority, bind_installation_keys};
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing, SealPurpose, SecretError};
use serde::{Deserialize, Serialize};
use sqlx::{PgPool, Postgres, Transaction};
use subtle::ConstantTimeEq;
use thiserror::Error;
use uuid::Uuid;

#[derive(Debug, Error)]
pub enum PrepareInstallationError {
    #[error("authentication key does not match the installation")]
    AuthKeyMismatch,
    #[error(
        "master key active version differs; run master-key reencrypt or reload the current ring"
    )]
    MasterKeyVersionMismatch,
    #[error(transparent)]
    Database(#[from] sqlx::Error),
    #[error(transparent)]
    Secret(#[from] SecretError),
}

pub async fn prepare_installation(
    pool: &PgPool,
    installation: &str,
    auth: &AuthKey,
    keys: &KeyRing,
) -> Result<(), PrepareInstallationError> {
    let expected = auth.digest(DigestPurpose::Installation, "identity");
    let (fingerprint, active): (Option<Vec<u8>>, Option<i32>) = sqlx::query_as(
        "SELECT auth_fingerprint, active_key_version FROM olp.installation WHERE singleton",
    )
    .fetch_one(pool)
    .await?;
    check_installation_keys(
        fingerprint.as_deref(),
        &expected,
        active,
        keys.active_version(),
    )?;
    if fingerprint.is_some() && active.is_some() {
        keys.verify_all(pool, installation).await?;
        return Ok(());
    }
    let mut tx = pool.begin().await?;
    let (fingerprint, active): (Option<Vec<u8>>, Option<i32>) = sqlx::query_as(
        "SELECT auth_fingerprint, active_key_version FROM olp.installation WHERE singleton FOR UPDATE",
    )
    .fetch_one(&mut *tx)
    .await?;
    check_installation_keys(
        fingerprint.as_deref(),
        &expected,
        active,
        keys.active_version(),
    )?;
    verify_all_secrets_in_tx(&mut tx, installation, keys).await?;
    bind_installation_keys(&mut tx, &expected, keys.active_version()).await?;
    tx.commit().await?;
    Ok(())
}

async fn verify_all_secrets_in_tx(
    tx: &mut Transaction<'_, Postgres>,
    installation: &str,
    keys: &KeyRing,
) -> Result<(), PrepareInstallationError> {
    let rows: Vec<(String, String, i32, Vec<u8>)> = sqlx::query_as(
        "SELECT id::text, purpose, key_version, ciphertext FROM olp.secrets ORDER BY id",
    )
    .fetch_all(&mut **tx)
    .await?;
    for (id, purpose_name, version, ciphertext) in rows {
        let purpose = SealPurpose::parse(&purpose_name).ok_or(SecretError::UnknownPurpose)?;
        if !keys.has(version) {
            return Err(SecretError::MissingStoredVersion.into());
        }
        let _ = keys.open(installation, purpose, &id, version, &ciphertext)?;
    }
    Ok(())
}

fn check_installation_keys(
    fingerprint: Option<&[u8]>,
    expected: &[u8],
    active: Option<i32>,
    want_active: i32,
) -> Result<(), PrepareInstallationError> {
    if let Some(fp) = fingerprint
        && !bool::from(fp.ct_eq(expected))
    {
        return Err(PrepareInstallationError::AuthKeyMismatch);
    }
    if let Some(version) = active
        && version != want_active
    {
        return Err(PrepareInstallationError::MasterKeyVersionMismatch);
    }
    Ok(())
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AuthorityGeneration {
    pub id: String,
    pub sequence: i64,
}

pub async fn advance_authority(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<AuthorityGeneration, sqlx::Error> {
    let (id, sequence) = advance_installation_authority(tx, Uuid::now_v7()).await?;
    Ok(AuthorityGeneration { id, sequence })
}
