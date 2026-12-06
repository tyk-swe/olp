use chrono::{DateTime, Utc};
use sqlx::{Postgres, Transaction};

const PURGE_SESSIONS_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.sessions WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.sessions target USING expired WHERE target.ctid = expired.ctid";

const PURGE_INVITATIONS_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.invitations \
    WHERE expires_at <= $1 AND accepted_at IS NULL AND revoked_at IS NULL \
    LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.invitations target USING expired WHERE target.ctid = expired.ctid";

const PURGE_SAML_FLOWS_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.saml_flows WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.saml_flows target USING expired WHERE target.ctid = expired.ctid";

const PURGE_SAML_ASSERTION_REPLAYS_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.saml_assertion_replays WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.saml_assertion_replays target USING expired WHERE target.ctid = expired.ctid";

const PURGE_OIDC_FLOWS_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.oidc_flows WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.oidc_flows target USING expired WHERE target.ctid = expired.ctid";

const PURGE_MFA_CHALLENGES_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.mfa_challenges WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.mfa_challenges target USING expired WHERE target.ctid = expired.ctid";

const PURGE_RECENT_AUTH_SQL: &str = "\
WITH expired AS ( \
    SELECT ctid FROM olp.recent_auth WHERE expires_at <= $1 LIMIT $2 FOR UPDATE SKIP LOCKED \
) \
DELETE FROM olp.recent_auth target USING expired WHERE target.ctid = expired.ctid";

pub async fn purge_expired_sessions(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_SESSIONS_SQL, before, limit).await
}

pub async fn purge_expired_invitations(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_INVITATIONS_SQL, before, limit).await
}

pub async fn purge_expired_saml_flows(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_SAML_FLOWS_SQL, before, limit).await
}

pub async fn purge_expired_saml_assertion_replays(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_SAML_ASSERTION_REPLAYS_SQL, before, limit).await
}

pub async fn purge_expired_oidc_flows(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_OIDC_FLOWS_SQL, before, limit).await
}

pub async fn purge_expired_mfa_challenges(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_MFA_CHALLENGES_SQL, before, limit).await
}

pub async fn purge_expired_recent_auth(
    tx: &mut Transaction<'_, Postgres>,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    purge_expired(tx, PURGE_RECENT_AUTH_SQL, before, limit).await
}

async fn purge_expired(
    tx: &mut Transaction<'_, Postgres>,
    statement: &'static str,
    before: DateTime<Utc>,
    limit: i64,
) -> Result<u64, sqlx::Error> {
    let result = sqlx::query(statement)
        .bind(before)
        .bind(limit)
        .execute(&mut **tx)
        .await?;
    Ok(result.rows_affected())
}
