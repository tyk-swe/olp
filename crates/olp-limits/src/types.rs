use std::fmt;
use std::str::FromStr;
use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_domain::authority::CostBasis;
use olp_domain::pricing;
use olp_platform::coordination::CommandError;
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use thiserror::Error;

pub use crate::budget::{Boundary, CostBudget, Estimate, Installed, Snapshot, Windows};

pub const MAX_COUNTER: i64 = (1_i64 << 53) - 1;

#[derive(
    Debug, Default, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize,
)]
#[serde(rename_all = "snake_case")]
pub enum Basis {
    #[default]
    Cost,
    Charge,
}

impl Basis {
    pub const fn normalized(self) -> Self {
        self
    }

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Cost => "cost",
            Self::Charge => "charge",
        }
    }

    pub fn parse_opt(raw: &str) -> Option<Self> {
        match raw {
            "" | "cost" => Some(Self::Cost),
            "charge" => Some(Self::Charge),
            _ => None,
        }
    }

    pub const fn pick<'a>(self, cost: &'a str, charge: &'a str) -> &'a str {
        match self {
            Self::Cost => cost,
            Self::Charge => charge,
        }
    }
}

impl From<CostBasis> for Basis {
    fn from(value: CostBasis) -> Self {
        match value {
            CostBasis::Cost => Self::Cost,
            CostBasis::Charge => Self::Charge,
        }
    }
}

impl From<Basis> for CostBasis {
    fn from(value: Basis) -> Self {
        match value {
            Basis::Cost => Self::Cost,
            Basis::Charge => Self::Charge,
        }
    }
}

impl fmt::Display for Basis {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Dimension {
    Requests,
    Tokens,
    InputTokens,
    OutputTokens,
    Concurrency,
    DailyCost,
    WeeklyCost,
    MonthlyCost,
}

impl Dimension {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Requests => "requests",
            Self::Tokens => "tokens",
            Self::InputTokens => "input_tokens",
            Self::OutputTokens => "output_tokens",
            Self::Concurrency => "concurrency",
            Self::DailyCost => "daily_cost",
            Self::WeeklyCost => "weekly_cost",
            Self::MonthlyCost => "monthly_cost",
        }
    }
}

impl fmt::Display for Dimension {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct RateState {
    pub request_limit: i64,
    pub token_limit: i64,
    pub request_remaining: i64,
    pub token_remaining: i64,
    pub reset_after: Duration,
    pub reset_at: Option<DateTime<Utc>>,
}

impl RateState {
    pub const fn is_limited(&self) -> bool {
        self.request_limit > 0 || self.token_limit > 0
    }

    pub const fn limits_requests(&self) -> bool {
        self.request_limit > 0
    }

    pub const fn limits_tokens(&self) -> bool {
        self.token_limit > 0
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ExceededError {
    pub dimension: Dimension,
    pub basis: Basis,
    pub retry_after: Duration,
    pub estimate: bool,
    pub rate: RateState,
}

impl fmt::Display for ExceededError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "{} limit exceeded, retry after {:?}",
            self.dimension, self.retry_after
        )
    }
}

impl std::error::Error for ExceededError {}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ServiceError {
    pub ambiguous: bool,
    pub message: String,
}

impl ServiceError {
    pub fn from_command(err: &CommandError) -> Self {
        Self {
            ambiguous: err.is_ambiguous(),
            message: err.to_string(),
        }
    }

    pub fn definite(message: impl Into<String>) -> Self {
        Self {
            ambiguous: false,
            message: message.into(),
        }
    }

    pub fn ambiguous_failure(message: impl Into<String>) -> Self {
        Self {
            ambiguous: true,
            message: message.into(),
        }
    }

    pub const fn is_ambiguous(&self) -> bool {
        self.ambiguous
    }
}

impl fmt::Display for ServiceError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "distributed limit service failed: {}", self.message)
    }
}

impl std::error::Error for ServiceError {}

#[derive(Debug, Error)]
pub enum LimitsError {
    #[error("distributed limit state is malformed")]
    MalformedState,
    #[error("distributed limit script returned an unexpected response")]
    UnexpectedResponse,
    #[error("cost state awaits PostgreSQL reconciliation for the current UTC window")]
    UninitializedCost,
    #[error("durable debit projection is missing")]
    DurableMissing,
    #[error("shared quota membership is stale")]
    StaleMembership,
    #[error("{0}")]
    InvalidRequest(String),
    #[error(transparent)]
    Exceeded(#[from] Box<ExceededError>),
    #[error(transparent)]
    Service(#[from] ServiceError),
    #[error("execution debit identity or evidence conflicts")]
    Conflict,
    #[error("execution debit transition refused")]
    State,
    #[error("execution debit authority unavailable")]
    Authority,
    #[error("database error: {0}")]
    Database(String),
}

impl LimitsError {
    pub fn invalid(reason: impl Into<String>) -> Self {
        Self::InvalidRequest(reason.into())
    }

    pub fn exceeded(err: ExceededError) -> Self {
        Self::Exceeded(Box::new(err))
    }

    pub const fn is_uninitialized_cost(&self) -> bool {
        matches!(self, Self::UninitializedCost | Self::DurableMissing)
    }

    pub const fn is_service_error(&self) -> bool {
        matches!(self, Self::Service(_))
    }

    pub const fn is_ambiguous(&self) -> bool {
        match self {
            Self::Service(err) => err.is_ambiguous(),
            _ => true,
        }
    }

    pub fn as_exceeded(&self) -> Option<&ExceededError> {
        match self {
            Self::Exceeded(err) => Some(err.as_ref()),
            _ => None,
        }
    }
}

impl From<sqlx::Error> for LimitsError {
    fn from(err: sqlx::Error) -> Self {
        Self::Database(err.to_string())
    }
}

impl From<CommandError> for LimitsError {
    fn from(err: CommandError) -> Self {
        Self::Service(ServiceError::from_command(&err))
    }
}

pub const fn valid_request_limit(value: Option<i64>) -> bool {
    match value {
        None => true,
        Some(v) => v > 0 && v <= i32::MAX as i64,
    }
}

pub const fn valid_token_limit(value: Option<i64>) -> bool {
    match value {
        None => true,
        Some(v) => v > 0 && v <= MAX_COUNTER,
    }
}

pub fn valid_cost_limit(value: &str) -> bool {
    pricing::valid_amount(value) && value.bytes().any(|b| matches!(b, b'1'..=b'9'))
}

pub fn valid_decimal(value: &str) -> bool {
    if value.is_empty() || value.len() > 96 {
        return false;
    }
    match value.split_once('.') {
        Some((integer, fraction)) => {
            !integer.is_empty()
                && (1..=12).contains(&fraction.len())
                && integer.bytes().all(|b| b.is_ascii_digit())
                && fraction.bytes().all(|b| b.is_ascii_digit())
        }
        None => value.bytes().all(|b| b.is_ascii_digit()),
    }
}

pub fn valid_lookup(lookup: &str) -> bool {
    (8..=40).contains(&lookup.len())
        && lookup
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'_')
}

pub fn within_bound(bound: &str, observed: &str, amount: &str) -> bool {
    let (Ok(limit), Ok(total), Ok(added)) = (
        Decimal::from_str(bound),
        Decimal::from_str(observed),
        Decimal::from_str(amount),
    ) else {
        return false;
    };
    total.checked_add(added).is_some_and(|sum| sum <= limit)
}

pub fn amount_equal(left: &str, right: &str) -> bool {
    matches!(
        (Decimal::from_str(left), Decimal::from_str(right)),
        (Ok(a), Ok(b)) if a == b
    )
}

pub fn max_decimal_amount<'a>(estimate: &'a str, actual: &'a str) -> &'a str {
    match (Decimal::from_str(estimate), Decimal::from_str(actual)) {
        (Ok(est), Ok(act)) => {
            if act > est {
                actual
            } else {
                estimate
            }
        }
        (Ok(_) | Err(_), Err(_)) => estimate,
        (Err(_), Ok(_)) => actual,
    }
}

pub fn valid_budget_boundary(boundary: &str) -> bool {
    matches!(
        boundary,
        "api_key"
            | "budget_group"
            | "key_route"
            | "key_end_user"
            | "project_end_user"
            | "attribution"
            | "project"
            | "organization"
            | "installation"
    )
}
