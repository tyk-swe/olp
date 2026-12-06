use std::collections::{HashMap, HashSet};
use std::sync::OnceLock;

use sha2::{Digest, Sha256};
use sqlx::PgPool;
use thiserror::Error;
use uuid::Uuid;

pub const MIGRATION_ADVISORY_LOCK_ID: i64 = 726_419_823_071;

const SCHEMA_INIT_SQL: &str = "CREATE SCHEMA IF NOT EXISTS olp;\n\
REVOKE ALL ON SCHEMA olp FROM PUBLIC;\n\
CREATE TABLE IF NOT EXISTS olp.migrations (\n\
    version text PRIMARY KEY,\n\
    checksum bytea NOT NULL,\n\
    applied_at timestamptz NOT NULL DEFAULT now()\n\
)";

const RAW_MIGRATIONS: &[(&str, &[u8])] = &[
    (
        "0001_schema.sql",
        include_bytes!("../../../../internal/platform/database/migrations/0001_schema.sql"),
    ),
    (
        "0002_mcp_grant_enrollment_session_secret_fk.sql",
        include_bytes!(
            "../../../../internal/platform/database/migrations/0002_mcp_grant_enrollment_session_secret_fk.sql"
        ),
    ),
];

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EmbeddedMigration {
    pub version: &'static str,
    pub sql: &'static str,
    pub checksum: [u8; 32],
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MigrationRecord {
    pub version: String,
    pub checksum: Vec<u8>,
}

#[derive(Debug, Error)]
pub enum MigrationError {
    #[error("embedded migration {0} is not valid UTF-8")]
    InvalidUtf8(&'static str),
    #[error("migration lock unavailable")]
    LockUnavailable,
    #[error("migration role cannot initialize the olp schema")]
    SchemaInitFailed,
    #[error("cannot read olp migration history")]
    HistoryUnreadable,
    #[error("database schema is newer than this olp binary")]
    DatabaseNewer,
    #[error("olp migration checksum mismatch: {0}")]
    ChecksumMismatch(String),
    #[error("olp migration history is not a sequential prefix: missing {missing} before {latest}")]
    NonSequentialHistory { missing: String, latest: String },
    #[error("migration {version} failed, transaction rolled back: {source}")]
    ExecutionFailed {
        version: String,
        #[source]
        source: sqlx::Error,
    },
    #[error("olp installation is not initialized; run olp migrate using the migration role")]
    NotInitialized,
    #[error("olp migrations are pending; run olp migrate using the migration role")]
    PendingMigrations,
    #[error(transparent)]
    Database(#[from] sqlx::Error),
}

pub fn embedded_migrations() -> Result<&'static [EmbeddedMigration], MigrationError> {
    static LOADED: OnceLock<Result<Vec<EmbeddedMigration>, &'static str>> = OnceLock::new();
    let result = LOADED.get_or_init(|| {
        let mut entries = Vec::with_capacity(RAW_MIGRATIONS.len());
        for &(version, raw) in RAW_MIGRATIONS {
            let Ok(sql) = std::str::from_utf8(raw) else {
                return Err(version);
            };
            let digest = Sha256::digest(raw);
            let mut checksum = [0_u8; 32];
            checksum.copy_from_slice(&digest);
            entries.push(EmbeddedMigration {
                version,
                sql,
                checksum,
            });
        }
        entries.sort_by(|a, b| a.version.cmp(b.version));
        Ok(entries)
    });
    match result {
        Ok(entries) => Ok(entries.as_slice()),
        Err(version) => Err(MigrationError::InvalidUtf8(version)),
    }
}

pub fn verify_migration_records(
    records: &[MigrationRecord],
    expected: &[EmbeddedMigration],
) -> Result<Vec<String>, MigrationError> {
    let by_name: HashMap<&str, &[u8; 32]> = expected
        .iter()
        .map(|entry| (entry.version, &entry.checksum))
        .collect();
    let mut versions = Vec::with_capacity(records.len());
    for record in records {
        let Some(checksum) = by_name.get(record.version.as_str()) else {
            return Err(MigrationError::DatabaseNewer);
        };
        if record.checksum.as_slice() != checksum.as_slice() {
            return Err(MigrationError::ChecksumMismatch(record.version.clone()));
        }
        versions.push(record.version.clone());
    }
    Ok(versions)
}

pub fn plan_pending_migrations<'a>(
    applied: &[String],
    expected: &'a [EmbeddedMigration],
) -> Result<Vec<&'a EmbeddedMigration>, MigrationError> {
    let applied_set: HashSet<&str> = applied.iter().map(String::as_str).collect();
    let latest = applied.iter().map(String::as_str).max().unwrap_or("");
    let mut pending = Vec::new();
    for entry in expected {
        if applied_set.contains(entry.version) {
            continue;
        }
        if !latest.is_empty() && entry.version < latest {
            return Err(MigrationError::NonSequentialHistory {
                missing: entry.version.to_owned(),
                latest: latest.to_owned(),
            });
        }
        pending.push(entry);
    }
    Ok(pending)
}

pub async fn migrate(pool: &PgPool) -> Result<(), MigrationError> {
    let embedded = embedded_migrations()?;
    let mut tx = pool.begin().await?;
    sqlx::raw_sql("SET LOCAL statement_timeout = 0; SET LOCAL lock_timeout = 0")
        .execute(&mut *tx)
        .await?;
    sqlx::query("SELECT pg_advisory_xact_lock($1)")
        .bind(MIGRATION_ADVISORY_LOCK_ID)
        .execute(&mut *tx)
        .await
        .map_err(|_| MigrationError::LockUnavailable)?;
    sqlx::raw_sql(SCHEMA_INIT_SQL)
        .execute(&mut *tx)
        .await
        .map_err(|_| MigrationError::SchemaInitFailed)?;

    let rows: Vec<(String, Vec<u8>)> =
        sqlx::query_as("SELECT version, checksum FROM olp.migrations")
            .fetch_all(&mut *tx)
            .await
            .map_err(|_| MigrationError::HistoryUnreadable)?;
    let records: Vec<MigrationRecord> = rows
        .into_iter()
        .map(|(version, checksum)| MigrationRecord { version, checksum })
        .collect();
    let applied = verify_migration_records(&records, embedded)?;
    let pending = plan_pending_migrations(&applied, embedded)?;

    for entry in pending {
        sqlx::raw_sql(entry.sql)
            .execute(&mut *tx)
            .await
            .map_err(|source| MigrationError::ExecutionFailed {
                version: entry.version.to_owned(),
                source,
            })?;
        sqlx::query("INSERT INTO olp.migrations(version, checksum) VALUES ($1, $2)")
            .bind(entry.version)
            .bind(entry.checksum.as_slice())
            .execute(&mut *tx)
            .await?;
    }

    sqlx::query(
        "INSERT INTO olp.installation(singleton, id, authority_id) VALUES (true, $1, $2) ON CONFLICT DO NOTHING",
    )
    .bind(Uuid::new_v4())
    .bind(Uuid::new_v4())
    .execute(&mut *tx)
    .await?;

    tx.commit().await?;
    Ok(())
}

pub async fn installation_id(pool: &PgPool) -> Result<String, MigrationError> {
    let id: String = sqlx::query_scalar("SELECT id::text FROM olp.installation WHERE singleton")
        .fetch_one(pool)
        .await
        .map_err(|_| MigrationError::NotInitialized)?;
    let embedded = embedded_migrations()?;
    let rows: Vec<(String, Vec<u8>)> =
        sqlx::query_as("SELECT version, checksum FROM olp.migrations")
            .fetch_all(pool)
            .await
            .map_err(|_| MigrationError::HistoryUnreadable)?;
    let records: Vec<MigrationRecord> = rows
        .into_iter()
        .map(|(version, checksum)| MigrationRecord { version, checksum })
        .collect();
    let applied = verify_migration_records(&records, embedded)?;
    if applied.len() != embedded.len() {
        return Err(MigrationError::PendingMigrations);
    }
    Ok(id)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn embedded_migrations_match_exact_go_sha256_checksums() {
        let migrations = match embedded_migrations() {
            Ok(list) => list,
            Err(err) => panic!("failed to load embedded migrations: {err}"),
        };
        assert_eq!(migrations.len(), 2);
        assert_eq!(migrations[0].version, "0001_schema.sql");
        assert_eq!(
            hex::encode(migrations[0].checksum),
            "510d989a63e829c2a6c9f8b1e67836bc8cb53dbdd8d3e414080f3091c95626ce"
        );
        assert_eq!(
            migrations[1].version,
            "0002_mcp_grant_enrollment_session_secret_fk.sql"
        );
        assert_eq!(
            hex::encode(migrations[1].checksum),
            "ba7bdcfea6ebdabe553324f9ee70f9ab298c13b5628d45507bf42c60826d1782"
        );
    }

    #[test]
    fn verify_and_plan_detect_tampering_newer_schema_and_gaps() {
        let migrations = match embedded_migrations() {
            Ok(list) => list,
            Err(err) => panic!("failed to load embedded migrations: {err}"),
        };
        let valid_first = MigrationRecord {
            version: migrations[0].version.to_owned(),
            checksum: migrations[0].checksum.to_vec(),
        };
        let applied = match verify_migration_records(std::slice::from_ref(&valid_first), migrations)
        {
            Ok(list) => list,
            Err(err) => panic!("valid record rejected: {err}"),
        };
        assert_eq!(applied, vec!["0001_schema.sql"]);
        let pending = match plan_pending_migrations(&applied, migrations) {
            Ok(list) => list,
            Err(err) => panic!("pending plan failed: {err}"),
        };
        assert_eq!(pending.len(), 1);
        assert_eq!(
            pending[0].version,
            "0002_mcp_grant_enrollment_session_secret_fk.sql"
        );

        let mut tampered_checksum = migrations[0].checksum.to_vec();
        tampered_checksum[0] ^= 0xff;
        let tampered = MigrationRecord {
            version: migrations[0].version.to_owned(),
            checksum: tampered_checksum,
        };
        assert!(matches!(
            verify_migration_records(&[tampered], migrations),
            Err(MigrationError::ChecksumMismatch(v)) if v == "0001_schema.sql"
        ));

        let future = MigrationRecord {
            version: "0099_future.sql".to_owned(),
            checksum: vec![0; 32],
        };
        assert!(matches!(
            verify_migration_records(&[future], migrations),
            Err(MigrationError::DatabaseNewer)
        ));

        let out_of_order = vec![migrations[1].version.to_owned()];
        assert!(matches!(
            plan_pending_migrations(&out_of_order, migrations),
            Err(MigrationError::NonSequentialHistory { missing, latest })
            if missing == "0001_schema.sql"
                && latest == "0002_mcp_grant_enrollment_session_secret_fk.sql"
        ));
    }
}
