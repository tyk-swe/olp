use std::collections::BTreeSet;

use chrono::{DateTime, Datelike, Utc};
use serde::{Deserialize, Serialize};

use super::Refusal;

pub const MAX_ALLOWANCE_WINDOWS: usize = 128;
pub const MAX_ALLOWANCE_CHARGE_BYTES: usize = 4096;
const MAX_SAFE_INT: i64 = (1_i64 << 53) - 1;
const MAX_RESET_UNIX: i64 = 253_402_300_800;

pub const ALLOWANCE_WINDOW_NAMES: [&str; 5] =
    ["primary", "secondary", "five_hour", "weekly", "monthly"];

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AllowanceUnit {
    Percent,
    Count,
    Credits,
    Cents,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum AllowanceEvidence {
    Passive,
    Active,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CountObservation {
    pub resets_at: Option<DateTime<Utc>>,
    pub observed_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AllowanceWindow {
    pub limit_id: String,
    pub window: String,
    pub unit: AllowanceUnit,
    pub evidence: AllowanceEvidence,
    pub used_percent: f64,
    pub remaining_percent: f64,
    pub used_value: Option<f64>,
    pub remaining_value: Option<f64>,
    pub window_minutes: Option<i64>,
    pub resets_at: Option<DateTime<Utc>>,
    pub observed_at: DateTime<Utc>,
}

impl AllowanceWindow {
    pub fn validate(&self) -> Result<(), &'static str> {
        if !valid_limit_id(&self.limit_id)
            || !ALLOWANCE_WINDOW_NAMES.contains(&self.window.as_str())
            || self
                .window_minutes
                .is_some_and(|m| !(0..=MAX_SAFE_INT).contains(&m))
            || self
                .resets_at
                .is_some_and(|t| t.timestamp() <= 0 || t.timestamp() >= MAX_RESET_UNIX)
        {
            return Err("invalid provider allowance window");
        }
        match self.unit {
            AllowanceUnit::Percent => {
                let expected = (100.0 - self.used_percent).max(0.0);
                if self.used_value.is_some()
                    || self.remaining_value.is_some()
                    || !self.used_percent.is_finite()
                    || self.used_percent < 0.0
                    || (self.remaining_percent - expected).abs() > f64::EPSILON
                {
                    return Err("invalid provider allowance window");
                }
            }
            AllowanceUnit::Count | AllowanceUnit::Credits | AllowanceUnit::Cents => {
                if self.used_percent != 0.0 || self.remaining_percent != 0.0 {
                    return Err("invalid provider allowance window");
                }
                for val in [self.used_value, self.remaining_value]
                    .into_iter()
                    .flatten()
                {
                    if !val.is_finite() || val < 0.0 {
                        return Err("invalid provider allowance window");
                    }
                }
            }
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Credits {
    pub has_credits: bool,
    pub unlimited: bool,
    pub balance: Option<String>,
    pub observed_at: DateTime<Utc>,
}

impl Credits {
    pub fn validate(&self) -> Result<(), &'static str> {
        if self
            .balance
            .as_deref()
            .is_some_and(|b| !valid_credit_balance(b))
        {
            return Err("invalid provider credits");
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Allowance {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub windows: Vec<AllowanceWindow>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credits: Option<Credits>,
    pub remaining_tokens: Option<i64>,
    pub remaining_requests: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub token_observation: Option<CountObservation>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub request_observation: Option<CountObservation>,
    pub observed_at: DateTime<Utc>,
}

impl Allowance {
    pub fn validate(&self) -> Result<(), &'static str> {
        for (remaining, obs) in [
            (self.remaining_tokens, self.token_observation.as_ref()),
            (self.remaining_requests, self.request_observation.as_ref()),
        ] {
            if remaining.is_some() != obs.is_some() {
                return Err("invalid provider count observation");
            }
            if let Some(o) = obs
                && o.observed_at > self.observed_at
            {
                return Err("invalid provider count observation");
            }
            if remaining.is_some_and(|n| !(0..=MAX_SAFE_INT).contains(&n)) {
                return Err("invalid provider allowance");
            }
        }
        if self.windows.len() > MAX_ALLOWANCE_WINDOWS {
            return Err("too many provider allowance windows");
        }
        let mut seen = BTreeSet::new();
        for w in &self.windows {
            if w.observed_at > self.observed_at
                || !seen.insert((w.limit_id.as_str(), w.window.as_str(), w.evidence))
            {
                return Err("invalid provider allowance observation");
            }
            w.validate()?;
        }
        if let Some(credits) = &self.credits {
            if credits.observed_at > self.observed_at {
                return Err("invalid provider credits observation");
            }
            credits.validate()?;
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HealthObservation {
    pub status: String,
    pub observed_at: DateTime<Utc>,
    pub retry_at: Option<DateTime<Utc>>,
}

impl HealthObservation {
    pub fn validate(&self) -> Result<(), Refusal> {
        if !matches!(
            self.status.as_str(),
            "healthy" | "unavailable" | "quota_limited"
        ) {
            return Err(Refusal::new(400, "code_health_invalid"));
        }
        if let Some(retry_at) = self.retry_at
            && (self.status == "healthy" || !(1..=9999).contains(&retry_at.year()))
        {
            return Err(Refusal::new(400, "code_health_invalid"));
        }
        Ok(())
    }
}

pub fn normalize_limit_id(raw: &str) -> Option<String> {
    let id = raw.trim().to_ascii_lowercase().replace('-', "_");
    valid_limit_id(&id).then_some(id)
}

pub fn validate_allowance_charge(charge: &[u8]) -> Result<(), &'static str> {
    let trimmed = charge.trim_ascii();
    if trimmed.len() < 2
        || trimmed.len() > MAX_ALLOWANCE_CHARGE_BYTES
        || trimmed[0] != b'{'
        || trimmed[trimmed.len() - 1] != b'}'
        || serde_json::from_slice::<serde_json::Value>(trimmed).is_err()
    {
        return Err("invalid allowance charge");
    }
    Ok(())
}

fn valid_limit_id(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=100).contains(&bytes.len())
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'_' | b'.'))
}

fn valid_credit_balance(value: &str) -> bool {
    let body = value.strip_prefix('-').unwrap_or(value);
    match body.split_once('.') {
        Some((int_part, frac_part)) => {
            (1..=20).contains(&int_part.len())
                && (1..=12).contains(&frac_part.len())
                && int_part.bytes().all(|b| b.is_ascii_digit())
                && frac_part.bytes().all(|b| b.is_ascii_digit())
        }
        None => (1..=20).contains(&body.len()) && body.bytes().all(|b| b.is_ascii_digit()),
    }
}
