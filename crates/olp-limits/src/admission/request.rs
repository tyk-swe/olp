use std::time::Duration;

use sqlx::PgPool;

use crate::scripts::Usage;
use crate::types::{CostBudget, LimitsError, MAX_COUNTER, valid_lookup};

const OUTAGE_POLICY_SETTING: &str = "limits.valkey_unavailable";

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub enum OutagePolicy {
    #[default]
    FailClosed,
    FailOpen,
}

impl OutagePolicy {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::FailClosed => "fail_closed",
            Self::FailOpen => "fail_open",
        }
    }
}

pub async fn load_outage_policy(pool: &PgPool) -> Result<OutagePolicy, LimitsError> {
    let value: String = sqlx::query_scalar("SELECT value FROM olp.settings WHERE key=$1")
        .bind(OUTAGE_POLICY_SETTING)
        .fetch_one(pool)
        .await?;
    match value.as_str() {
        "fail_open" => Ok(OutagePolicy::FailOpen),
        "fail_closed" => Ok(OutagePolicy::FailClosed),
        other => Err(LimitsError::invalid(format!(
            "limits: setting {OUTAGE_POLICY_SETTING} holds unknown value {other:?}"
        ))),
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Membership {
    pub member: String,
    pub generation: i64,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Share {
    pub class: String,
    pub percent: i64,
    pub saturation_percent: i64,
}

impl Share {
    pub const fn divides(&self) -> bool {
        !self.class.is_empty()
    }

    pub fn is_valid(&self) -> bool {
        self.class.len() <= 16
            && self.class.bytes().all(|b| b.is_ascii_lowercase())
            && (0..=100).contains(&self.percent)
            && (1..=100).contains(&self.saturation_percent)
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct RateLimits {
    pub requests_per_minute: Option<i64>,
    pub tokens_per_minute: Option<i64>,
    pub input_tokens_per_minute: Option<i64>,
    pub output_tokens_per_minute: Option<i64>,
    pub max_concurrency: Option<i64>,
    pub track_concurrency: bool,
    pub tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub report: bool,
    pub share: Share,
    pub credit_combined: bool,
}

impl RateLimits {
    pub const fn is_limited(&self) -> bool {
        self.requests_per_minute.is_some()
            || self.tokens_per_minute.is_some()
            || self.input_tokens_per_minute.is_some()
            || self.output_tokens_per_minute.is_some()
            || self.max_concurrency.is_some()
    }

    pub const fn is_split(&self) -> bool {
        self.input_tokens_per_minute.is_some() || self.output_tokens_per_minute.is_some()
    }

    pub const fn is_token_limited(&self) -> bool {
        self.tokens_per_minute.is_some() || self.is_split()
    }

    pub const fn applies(&self) -> bool {
        self.is_limited() || self.track_concurrency
    }

    pub const fn reports(&self) -> bool {
        self.report && (self.requests_per_minute.is_some() || self.tokens_per_minute.is_some())
    }

    pub fn validate(&self) -> Result<(), LimitsError> {
        for (value, name) in [
            (self.requests_per_minute, "requests per minute"),
            (self.tokens_per_minute, "tokens per minute"),
            (self.input_tokens_per_minute, "input tokens per minute"),
            (self.output_tokens_per_minute, "output tokens per minute"),
            (self.max_concurrency, "max concurrency"),
        ] {
            let Some(v) = value else {
                continue;
            };
            if v < 1 {
                return Err(LimitsError::invalid(format!("{name} must be positive")));
            }
            if v > MAX_COUNTER {
                return Err(LimitsError::invalid(format!(
                    "{name} exceeds the Valkey Lua integer range"
                )));
            }
        }
        if self.tokens < 0 {
            return Err(LimitsError::invalid("requested tokens cannot be negative"));
        }
        if self.tokens > MAX_COUNTER {
            return Err(LimitsError::invalid(
                "requested tokens exceed the Valkey Lua integer range",
            ));
        }
        if self.input_tokens < 0 || self.output_tokens < 0 {
            return Err(LimitsError::invalid(
                "requested input and output tokens cannot be negative",
            ));
        }
        if self.input_tokens > MAX_COUNTER || self.output_tokens > MAX_COUNTER {
            return Err(LimitsError::invalid(
                "requested input and output tokens exceed the Valkey Lua integer range",
            ));
        }
        if self.is_token_limited() && self.tokens < 1 {
            return Err(LimitsError::invalid(
                "requested tokens must be positive when a token limit applies",
            ));
        }
        if self.is_split() && (self.input_tokens > self.tokens || self.output_tokens > self.tokens)
        {
            return Err(LimitsError::invalid(
                "requested input and output tokens cannot exceed the requested tokens when a split token limit applies",
            ));
        }
        if self.share.divides() && !self.share.is_valid() {
            return Err(LimitsError::invalid(
                "a share names a lowercase class, a percent from 0 to 100 and a saturation from 1 to 100",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Request {
    pub lookup: String,
    pub lease_ttl: Duration,
    pub rate: RateLimits,
    pub cost: Option<CostBudget>,
    pub membership: Option<Membership>,
}

impl Request {
    pub const fn has_hard_limits(&self) -> bool {
        self.rate.is_limited() || self.cost.is_some()
    }

    pub fn validate(&self) -> Result<(), LimitsError> {
        if !valid_lookup(&self.lookup) {
            return Err(LimitsError::invalid(
                "lookup ID must be 8-40 ASCII letters, digits, or underscores",
            ));
        }
        if self.lease_ttl.as_millis() < 1 {
            return Err(LimitsError::invalid(
                "lease TTL must be at least one millisecond",
            ));
        }
        self.rate.validate()?;
        if let Some(m) = &self.membership
            && (m.member.is_empty()
                || m.member.len() > 128
                || !(0..=MAX_COUNTER).contains(&m.generation))
        {
            return Err(LimitsError::invalid(
                "membership needs a member of at most 128 characters and a non-negative generation",
            ));
        }
        if let Some(cost) = &self.cost {
            cost.validate()?;
        }
        Ok(())
    }
}

#[derive(Debug, Clone)]
pub struct QuotaProbe {
    pub lookup: String,
    pub requests_per_minute: Option<i64>,
    pub tokens_per_minute: Option<i64>,
    pub input_tokens_per_minute: Option<i64>,
    pub output_tokens_per_minute: Option<i64>,
    pub max_concurrency: Option<i64>,
}

impl QuotaProbe {
    #[allow(clippy::cast_precision_loss)]
    pub(crate) fn headroom(&self, usage: Usage) -> f64 {
        let mut fraction = 1.0_f64;
        for (limit, used) in [
            (self.requests_per_minute, usage.requests_this_minute),
            (self.tokens_per_minute, usage.tokens_this_minute),
            (self.input_tokens_per_minute, usage.input_tokens_this_minute),
            (
                self.output_tokens_per_minute,
                usage.output_tokens_this_minute,
            ),
            (self.max_concurrency, usage.concurrent_requests),
        ] {
            if let Some(cap) = limit
                && cap > 0
            {
                let remaining = (cap - used) as f64 / cap as f64;
                fraction = fraction.min(remaining.max(0.0));
            }
        }
        fraction
    }
}

#[derive(Debug, Clone)]
pub struct CapProbe {
    pub owner_id: String,
    pub daily: Option<String>,
    pub monthly: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CapState {
    Unknown,
    Available,
    Exhausted,
}

#[derive(Debug, Default, Clone, Copy, PartialEq)]
pub struct Headroom {
    pub fraction: f64,
    pub known: bool,
}
