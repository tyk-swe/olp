use thiserror::Error;

#[derive(Debug, Error)]
pub enum RuntimeError {
    #[error("key authority is stale")]
    StaleAuthority,
    #[error("invalid API key")]
    InvalidKey,
    #[error("api key is paused")]
    PausedKey,
    #[error("credential unavailable: {0}")]
    CredentialUnavailable(String),
    #[error("agent task attempt limit reached")]
    TaskAttemptLimit,
    #[error("forbidden")]
    Forbidden,
    #[error("not found")]
    NotFound,
    #[error("release rejected: {0}")]
    ReleaseRejected(String),
    #[error("snapshot digest mismatch")]
    DigestMismatch,
    #[error("installation mismatch: {0}")]
    InstallationMismatch(String),
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("routing error: {0}")]
    Routing(#[from] olp_routing::RoutingError),
    #[error("limits error: {0}")]
    Limits(#[from] olp_limits::LimitsError),
    #[error("signal load error: {0}")]
    Signals(#[from] olp_usage::signals::SignalLoadError),
    #[error("secret error: {0}")]
    Secret(#[from] olp_platform::secrets::SecretError),
    #[error("json error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("{0}")]
    Invalid(String),
}

impl RuntimeError {
    pub fn invalid(msg: impl Into<String>) -> Self {
        Self::Invalid(msg.into())
    }

    pub fn credential_unavailable(msg: impl Into<String>) -> Self {
        Self::CredentialUnavailable(msg.into())
    }
}
