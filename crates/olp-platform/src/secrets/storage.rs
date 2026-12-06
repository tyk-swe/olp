use std::collections::HashMap;

use chrono::{DateTime, Utc};
use olp_domain::ids::new_uuid_v7;
use sqlx::{PgPool, Postgres, Transaction};
use uuid::Uuid;

use super::crypto::{KeyRing, SecretError};
use super::purpose::SealPurpose;

impl KeyRing {
    pub async fn verify_all(
        &self,
        pool: &PgPool,
        installation: &str,
    ) -> Result<HashMap<i32, usize>, SecretError> {
        let rows: Vec<(String, String, i32, Vec<u8>)> = sqlx::query_as(
            "SELECT id::text, purpose, key_version, ciphertext FROM olp.secrets ORDER BY id",
        )
        .fetch_all(pool)
        .await
        .map_err(|_| SecretError::StorageInspectFailed)?;

        let mut versions = HashMap::new();
        for (id, purpose_name, version, ciphertext) in rows {
            let purpose = SealPurpose::parse(&purpose_name).ok_or(SecretError::UnknownPurpose)?;
            if !self.has(version) {
                return Err(SecretError::MissingStoredVersion);
            }
            let _ = self.open(installation, purpose, &id, version, &ciphertext)?;
            *versions.entry(version).or_insert(0) += 1;
        }
        Ok(versions)
    }

    pub async fn store(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        installation: &str,
        id: Uuid,
        purpose: SealPurpose,
        plaintext: &[u8],
        expires: Option<DateTime<Utc>>,
    ) -> Result<(), SecretError> {
        let active: i32 = sqlx::query_scalar(
            "SELECT active_key_version FROM olp.installation WHERE singleton FOR KEY SHARE",
        )
        .fetch_one(&mut **tx)
        .await
        .map_err(|_| SecretError::StorageOperationFailed)?;
        if active != self.active_version() {
            return Err(SecretError::StaleActiveVersion);
        }
        let id_str = id.to_string();
        let ciphertext = self.seal(installation, purpose, &id_str, plaintext)?;
        sqlx::query(
            "INSERT INTO olp.secrets(id, purpose, key_version, ciphertext, expires_at) \
             VALUES ($1, $2, $3, $4, $5) \
             ON CONFLICT (id) DO UPDATE SET \
                 key_version = excluded.key_version, \
                 ciphertext = excluded.ciphertext, \
                 expires_at = excluded.expires_at",
        )
        .bind(id)
        .bind(purpose.as_str())
        .bind(self.active_version())
        .bind(&ciphertext)
        .bind(expires)
        .execute(&mut **tx)
        .await
        .map_err(|_| SecretError::StorageOperationFailed)?;
        Ok(())
    }

    pub async fn read(
        &self,
        pool: &PgPool,
        installation: &str,
        id: Uuid,
        purpose: SealPurpose,
    ) -> Result<Vec<u8>, SecretError> {
        let (version, ciphertext): (i32, Vec<u8>) = sqlx::query_as(
            "SELECT key_version, ciphertext FROM olp.secrets \
             WHERE id = $1 AND purpose = $2 AND (expires_at IS NULL OR expires_at > now())",
        )
        .bind(id)
        .bind(purpose.as_str())
        .fetch_one(pool)
        .await
        .map_err(|_| SecretError::StorageReadFailed)?;
        let id_str = id.to_string();
        self.open(installation, purpose, &id_str, version, &ciphertext)
    }

    pub async fn rotate(&self, pool: &PgPool, installation: &str) -> Result<usize, SecretError> {
        let mut total = 0;
        loop {
            let count = self.rotate_batch(pool, installation, total == 0).await?;
            total += count;
            if count == 0 {
                return Ok(total);
            }
        }
    }

    async fn rotate_batch(
        &self,
        pool: &PgPool,
        installation: &str,
        validate_destination: bool,
    ) -> Result<usize, SecretError> {
        let mut tx = pool
            .begin()
            .await
            .map_err(|_| SecretError::StorageOperationFailed)?;
        let active: i32 = sqlx::query_scalar(
            "SELECT active_key_version FROM olp.installation WHERE singleton FOR UPDATE",
        )
        .fetch_one(&mut *tx)
        .await
        .map_err(|_| SecretError::StorageOperationFailed)?;
        if self.active_version() < active || !self.has(active) {
            return Err(SecretError::InvalidRotationVersion);
        }
        if validate_destination {
            self.validate_destination_rows(&mut tx, installation)
                .await?;
        }
        let rows: Vec<(Uuid, String, i32, Vec<u8>)> = sqlx::query_as(
            "SELECT id, purpose, key_version, ciphertext FROM olp.secrets \
             WHERE key_version <> $1 ORDER BY id LIMIT 100 FOR UPDATE",
        )
        .bind(self.active_version())
        .fetch_all(&mut *tx)
        .await
        .map_err(|_| SecretError::StorageOperationFailed)?;

        for &(id, ref purpose_name, version, ref ciphertext) in &rows {
            let purpose = SealPurpose::parse(purpose_name).ok_or(SecretError::UnknownPurpose)?;
            let id_str = id.to_string();
            let mut plain = self.open(installation, purpose, &id_str, version, ciphertext)?;
            let encrypted = self.seal(installation, purpose, &id_str, &plain);
            plain.fill(0);
            let encrypted = encrypted?;
            sqlx::query("UPDATE olp.secrets SET key_version = $1, ciphertext = $2 WHERE id = $3")
                .bind(self.active_version())
                .bind(&encrypted)
                .bind(id)
                .execute(&mut *tx)
                .await
                .map_err(|_| SecretError::StorageOperationFailed)?;
        }
        sqlx::query("UPDATE olp.installation SET active_key_version = $1 WHERE singleton")
            .bind(self.active_version())
            .execute(&mut *tx)
            .await
            .map_err(|_| SecretError::StorageOperationFailed)?;
        if active != self.active_version() {
            sqlx::query(
                "INSERT INTO olp.audit(id, action, resource_type, resource_id, outcome, user_agent_family) \
                 VALUES ($1::uuid, 'master_key.rotate', 'installation', $2, 'success', 'olp-cli')",
            )
            .bind(new_uuid_v7())
            .bind(installation)
            .execute(&mut *tx)
            .await
            .map_err(|_| SecretError::StorageOperationFailed)?;
        }
        tx.commit()
            .await
            .map_err(|_| SecretError::StorageOperationFailed)?;
        Ok(rows.len())
    }

    async fn validate_destination_rows(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        installation: &str,
    ) -> Result<(), SecretError> {
        let rows: Vec<(String, String, Vec<u8>)> = sqlx::query_as(
            "SELECT id::text, purpose, ciphertext FROM olp.secrets WHERE key_version = $1",
        )
        .bind(self.active_version())
        .fetch_all(&mut **tx)
        .await
        .map_err(|_| SecretError::StorageInspectFailed)?;
        for (id, purpose_name, ciphertext) in rows {
            let purpose = SealPurpose::parse(&purpose_name).ok_or(SecretError::UnknownPurpose)?;
            let _ = self.open(
                installation,
                purpose,
                &id,
                self.active_version(),
                &ciphertext,
            )?;
        }
        Ok(())
    }
}

pub async fn clear_expiry(tx: &mut Transaction<'_, Postgres>, id: Uuid) -> Result<(), sqlx::Error> {
    sqlx::query("UPDATE olp.secrets SET expires_at = NULL WHERE id = $1")
        .bind(id)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub async fn delete(
    tx: &mut Transaction<'_, Postgres>,
    purpose: SealPurpose,
    secret_ids: &[Uuid],
) -> Result<(), sqlx::Error> {
    sqlx::query("DELETE FROM olp.secrets WHERE id = ANY($1::uuid[]) AND purpose = $2")
        .bind(secret_ids)
        .bind(purpose.as_str())
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub async fn delete_unretained_continuation(
    tx: &mut Transaction<'_, Postgres>,
    resource_id: Uuid,
) -> Result<(), sqlx::Error> {
    sqlx::query(
        "DELETE FROM olp.secrets WHERE id = $1 AND purpose = $2 \
         AND NOT EXISTS (SELECT 1 FROM olp.provider_resources WHERE id = $1)",
    )
    .bind(resource_id)
    .bind(SealPurpose::ProviderContinuation.as_str())
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn delete_by_id(
    tx: &mut Transaction<'_, Postgres>,
    secret_ids: &[Uuid],
) -> Result<u64, sqlx::Error> {
    let result = sqlx::query("DELETE FROM olp.secrets WHERE id = ANY($1::uuid[])")
        .bind(secret_ids)
        .execute(&mut **tx)
        .await?;
    Ok(result.rows_affected())
}

pub async fn delete_purpose(
    tx: &mut Transaction<'_, Postgres>,
    purpose: SealPurpose,
) -> Result<(), sqlx::Error> {
    sqlx::query("DELETE FROM olp.secrets WHERE purpose = $1")
        .bind(purpose.as_str())
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub async fn delete_expired(
    tx: &mut Transaction<'_, Postgres>,
    limit: i64,
) -> Result<(), sqlx::Error> {
    sqlx::query(
        "WITH expired AS ( \
             SELECT ctid FROM olp.secrets WHERE expires_at <= now() LIMIT $1 FOR UPDATE SKIP LOCKED \
         ) \
         DELETE FROM olp.secrets target USING expired WHERE target.ctid = expired.ctid",
    )
    .bind(limit)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn purge_expired(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    let result = sqlx::query(
        "WITH expired AS ( \
             SELECT ctid FROM olp.secrets WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
         ) \
         DELETE FROM olp.secrets target USING expired WHERE target.ctid = expired.ctid",
    )
    .bind(before)
    .bind(limit)
    .execute(&mut **tx)
    .await?;
    Ok(result.rows_affected())
}
