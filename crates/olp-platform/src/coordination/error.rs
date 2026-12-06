use std::error::Error;
use std::fmt;

use redis::{ErrorKind, RedisError};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CommandErrorKind {
    ServerRefusal,
    ClientValidation,
    TransportOrTimeout,
    Cancelled,
}

#[derive(Debug)]
pub struct CommandError {
    pub ambiguous: bool,
    pub kind: CommandErrorKind,
    cause: Option<Box<dyn Error + Send + Sync>>,
}

impl CommandError {
    pub fn from_redis(err: RedisError) -> Self {
        let (kind, ambiguous) = classify_redis_error(&err);
        Self {
            ambiguous,
            kind,
            cause: Some(Box::new(err)),
        }
    }

    pub fn timeout() -> Self {
        Self {
            ambiguous: true,
            kind: CommandErrorKind::TransportOrTimeout,
            cause: None,
        }
    }

    pub fn cancelled() -> Self {
        Self {
            ambiguous: false,
            kind: CommandErrorKind::Cancelled,
            cause: None,
        }
    }

    pub fn rejected(message: &'static str) -> Self {
        Self {
            ambiguous: false,
            kind: CommandErrorKind::ServerRefusal,
            cause: Some(message.into()),
        }
    }

    pub fn connection_failed(err: RedisError) -> Self {
        Self {
            ambiguous: false,
            kind: CommandErrorKind::TransportOrTimeout,
            cause: Some(Box::new(err)),
        }
    }

    pub fn is_ambiguous(&self) -> bool {
        self.ambiguous
    }
}

impl fmt::Display for CommandError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.ambiguous {
            f.write_str("Valkey command failed; execution outcome is unknown")
        } else {
            f.write_str("Valkey command rejected")
        }
    }
}

impl Error for CommandError {
    fn source(&self) -> Option<&(dyn Error + 'static)> {
        self.cause
            .as_deref()
            .map(|err| err as &(dyn Error + 'static))
    }
}

pub fn classify_redis_error(err: &RedisError) -> (CommandErrorKind, bool) {
    if err.is_timeout() || err.is_io_error() || err.is_connection_dropped() {
        return (CommandErrorKind::TransportOrTimeout, true);
    }
    match err.kind() {
        ErrorKind::Server(_) | ErrorKind::Extension | ErrorKind::AuthenticationFailed => {
            (CommandErrorKind::ServerRefusal, false)
        }
        ErrorKind::InvalidClientConfig | ErrorKind::Client => {
            (CommandErrorKind::ClientValidation, false)
        }
        _ => (CommandErrorKind::TransportOrTimeout, true),
    }
}

#[cfg(test)]
mod tests {
    use std::io;

    use super::*;

    #[test]
    fn io_and_timeout_errors_are_classified_as_ambiguous() {
        let io_err = RedisError::from(io::Error::new(io::ErrorKind::BrokenPipe, "pipe broken"));
        let cmd_err = CommandError::from_redis(io_err);
        assert!(cmd_err.ambiguous);
        assert_eq!(cmd_err.kind, CommandErrorKind::TransportOrTimeout);
        assert_eq!(
            cmd_err.to_string(),
            "Valkey command failed; execution outcome is unknown"
        );

        let timed_out = RedisError::from(io::Error::new(io::ErrorKind::TimedOut, "timed out"));
        let timeout_err = CommandError::from_redis(timed_out);
        assert!(timeout_err.ambiguous);
        assert!(CommandError::timeout().ambiguous);
    }

    #[test]
    fn server_refusals_and_pre_cancel_are_not_ambiguous_and_redact_text() {
        let refusal = RedisError::from((
            ErrorKind::Extension,
            "WRONGTYPE",
            "secret-key-name-must-not-leak".to_owned(),
        ));
        let cmd_err = CommandError::from_redis(refusal);
        assert!(!cmd_err.ambiguous);
        assert_eq!(cmd_err.kind, CommandErrorKind::ServerRefusal);
        assert_eq!(cmd_err.to_string(), "Valkey command rejected");
        assert!(!cmd_err.to_string().contains("secret-key-name"));

        let cancelled = CommandError::cancelled();
        assert!(!cancelled.ambiguous);
        assert_eq!(cancelled.kind, CommandErrorKind::Cancelled);
    }
}
