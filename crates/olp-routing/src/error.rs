use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const ROUTE_NOT_FOUND: &str = "route_not_found";
pub const OPERATION_NOT_SUPPORTED: &str = "operation_not_supported";
pub const NO_ELIGIBLE_TARGETS: &str = "no_eligible_targets";
pub const ATTEMPT_BUDGET_INCREASE_FORBIDDEN: &str = "attempt_budget_increase_forbidden";

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Incompatibility {
    pub code: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub field: String,
    pub requirement: String,
    pub message: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{message}")]
pub struct ValidationError {
    pub field: String,
    pub message: String,
}

impl ValidationError {
    pub fn new(field: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            field: field.into(),
            message: message.into(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{message}")]
pub struct Refusal {
    pub code: String,
    pub message: String,
}

impl Refusal {
    pub fn new(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{code}")]
pub struct SelectionError {
    pub code: String,
}

impl SelectionError {
    pub fn new(code: impl Into<String>) -> Self {
        Self { code: code.into() }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum RoutingError {
    #[error("{0}")]
    Validation(#[from] ValidationError),
    #[error("{0}")]
    Refusal(#[from] Refusal),
    #[error("{0}")]
    Selection(#[from] SelectionError),
    #[error("{0}")]
    Incompatibility(String),
    #[error("{0}")]
    Invalid(String),
}

impl RoutingError {
    pub fn invalid(message: impl Into<String>) -> Self {
        Self::Invalid(message.into())
    }

    pub fn validation(field: impl Into<String>, message: impl Into<String>) -> Self {
        Self::Validation(ValidationError::new(field, message))
    }

    pub fn refusal(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self::Refusal(Refusal::new(code, message))
    }

    pub fn selection(code: impl Into<String>) -> Self {
        Self::Selection(SelectionError::new(code))
    }
}

impl From<olp_domain::agent::AgentValidationError> for RoutingError {
    fn from(err: olp_domain::agent::AgentValidationError) -> Self {
        Self::Invalid(err.to_string())
    }
}

impl From<olp_domain::code::Refusal> for RoutingError {
    fn from(err: olp_domain::code::Refusal) -> Self {
        Self::Refusal(Refusal::new(err.code, err.code))
    }
}

impl From<olp_domain::problem::Problem> for RoutingError {
    fn from(err: olp_domain::problem::Problem) -> Self {
        Self::Invalid(err.detail.into_owned())
    }
}

impl From<olp_guardrails::GuardrailError> for RoutingError {
    fn from(err: olp_guardrails::GuardrailError) -> Self {
        Self::Invalid(err.to_string())
    }
}

impl From<olp_protocols::operations::OperationError> for RoutingError {
    fn from(err: olp_protocols::operations::OperationError) -> Self {
        Self::Incompatibility(err.to_string())
    }
}
