use std::str::FromStr;
use std::time::Duration;

use sqlx::postgres::{PgConnectOptions, PgPool, PgPoolOptions};
use thiserror::Error;

pub const APPLICATION_NAME: &str = "olp";
pub const STATEMENT_TIMEOUT_MS: &str = "10000";
pub const LOCK_TIMEOUT_MS: &str = "10000";
pub const IDLE_IN_TRANSACTION_SESSION_TIMEOUT_MS: &str = "15000";
pub const SESSION_TIMEZONE: &str = "UTC";

#[derive(Debug, Error)]
pub enum DbError {
    #[error("invalid OLP_DATABASE_URL")]
    InvalidUrl,
    #[error("cannot create PostgreSQL pool")]
    PoolCreation,
    #[error("PostgreSQL connection failed")]
    ConnectionFailed,
    #[error("PostgreSQL health check failed")]
    HealthCheckFailed,
    #[error("PostgreSQL listener failed: {0}")]
    Listener(#[source] sqlx::Error),
    #[error(transparent)]
    Sqlx(#[from] sqlx::Error),
}

#[derive(Debug, Clone)]
pub struct PoolConfig {
    connect_options: PgConnectOptions,
    max_connections: u32,
    connect_timeout: Duration,
}

impl PoolConfig {
    pub fn parse(
        raw_url: &str,
        max_connections: u32,
        connect_timeout: Duration,
    ) -> Result<Self, DbError> {
        if raw_url.trim().is_empty() || max_connections == 0 {
            return Err(DbError::InvalidUrl);
        }
        let parsed = PgConnectOptions::from_str(raw_url).map_err(|_| DbError::InvalidUrl)?;
        let connect_options = parsed.application_name(APPLICATION_NAME).options([
            ("statement_timeout", STATEMENT_TIMEOUT_MS),
            ("lock_timeout", LOCK_TIMEOUT_MS),
            (
                "idle_in_transaction_session_timeout",
                IDLE_IN_TRANSACTION_SESSION_TIMEOUT_MS,
            ),
            ("TimeZone", SESSION_TIMEZONE),
        ]);
        Ok(Self {
            connect_options,
            max_connections,
            connect_timeout,
        })
    }

    pub fn connect_options(&self) -> &PgConnectOptions {
        &self.connect_options
    }

    pub const fn max_connections(&self) -> u32 {
        self.max_connections
    }

    pub const fn connect_timeout(&self) -> Duration {
        self.connect_timeout
    }
}

pub async fn open_pool(config: &PoolConfig) -> Result<PgPool, DbError> {
    let pool = PgPoolOptions::new()
        .max_connections(config.max_connections)
        .acquire_timeout(config.connect_timeout)
        .connect_with(config.connect_options.clone())
        .await
        .map_err(|_| DbError::ConnectionFailed)?;
    if health_check(&pool).await.is_err() {
        pool.close().await;
        return Err(DbError::ConnectionFailed);
    }
    Ok(pool)
}

pub async fn health_check(pool: &PgPool) -> Result<(), DbError> {
    sqlx::query_scalar::<_, i32>("SELECT 1")
        .fetch_one(pool)
        .await
        .map_err(|_| DbError::HealthCheckFailed)?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pool_config_parses_valid_url_and_sets_limits() {
        let cfg = PoolConfig::parse(
            "postgres://olp:secret@localhost:5432/olp",
            16,
            Duration::from_secs(5),
        );
        assert!(cfg.is_ok());
        if let Ok(cfg) = cfg {
            assert_eq!(cfg.max_connections(), 16);
            assert_eq!(cfg.connect_timeout(), Duration::from_secs(5));
            assert_eq!(cfg.connect_options().get_application_name(), Some("olp"));
        }
    }

    #[test]
    fn pool_config_rejects_invalid_inputs() {
        assert!(matches!(
            PoolConfig::parse("", 4, Duration::from_secs(1)),
            Err(DbError::InvalidUrl)
        ));
        assert!(matches!(
            PoolConfig::parse("not-a-url", 4, Duration::from_secs(1)),
            Err(DbError::InvalidUrl)
        ));
        assert!(matches!(
            PoolConfig::parse("postgres://localhost:5432/olp", 0, Duration::from_secs(1)),
            Err(DbError::InvalidUrl)
        ));
    }
}
