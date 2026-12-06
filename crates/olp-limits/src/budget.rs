use chrono::{DateTime, Utc};
use uuid::Uuid;

use crate::owners::Owner;
use crate::types::{Basis, LimitsError, MAX_COUNTER, valid_cost_limit, valid_decimal};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Estimate {
    pub amount: String,
    pub request_id: String,
}

impl Estimate {
    pub fn validate(&self) -> Result<(), LimitsError> {
        if !valid_cost_limit(&self.amount) {
            return Err(LimitsError::invalid(
                "cost estimate must be a positive decimal with at most 12 integer and 12 fractional digits",
            ));
        }
        if Uuid::parse_str(&self.request_id).is_err() {
            return Err(LimitsError::invalid(
                "a cost estimate needs the request ID it will be accounted under",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostBudget {
    pub owner: Owner,
    pub daily: Option<String>,
    pub weekly: Option<String>,
    pub monthly: Option<String>,
    pub increases: String,
    pub estimate: Option<Estimate>,
}

impl CostBudget {
    pub fn new(
        owner: Owner,
        daily: Option<String>,
        weekly: Option<String>,
        monthly: Option<String>,
        increases: String,
    ) -> Option<Self> {
        if daily.is_none() && weekly.is_none() && monthly.is_none() {
            return None;
        }
        Some(Self {
            owner,
            daily,
            weekly,
            monthly,
            increases,
            estimate: None,
        })
    }

    pub fn validate(&self) -> Result<(), LimitsError> {
        if Uuid::parse_str(&self.owner.id).is_err() {
            return Err(LimitsError::invalid("cost owner ID must be a UUID"));
        }
        if self.daily.is_none() && self.weekly.is_none() && self.monthly.is_none() {
            return Err(LimitsError::invalid(
                "a cost budget needs a daily, weekly or monthly limit",
            ));
        }
        for (value, name) in [
            (self.daily.as_deref(), "daily"),
            (self.monthly.as_deref(), "monthly"),
            (self.weekly.as_deref(), "weekly"),
        ] {
            if let Some(raw) = value
                && !valid_cost_limit(raw)
            {
                return Err(LimitsError::invalid(format!(
                    "{name} cost limit must be a positive decimal with at most 12 integer and 12 fractional digits"
                )));
            }
        }
        if let Some(estimate) = &self.estimate {
            estimate.validate()?;
        }
        Ok(())
    }

    pub fn holding(&self, amount: &str, request_id: &str) -> Self {
        if amount.is_empty() {
            return self.clone();
        }
        Self {
            owner: self.owner.clone(),
            daily: self.daily.clone(),
            weekly: self.weekly.clone(),
            monthly: self.monthly.clone(),
            increases: self.increases.clone(),
            estimate: Some(Estimate {
                amount: amount.to_owned(),
                request_id: request_id.to_owned(),
            }),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Boundary {
    pub owner: Owner,
    pub budget: Option<CostBudget>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Windows {
    pub daily_start: DateTime<Utc>,
    pub daily_end: DateTime<Utc>,
    pub daily_id: i64,
    pub weekly_start: DateTime<Utc>,
    pub weekly_end: DateTime<Utc>,
    pub weekly_id: i64,
    pub monthly_start: DateTime<Utc>,
    pub monthly_end: DateTime<Utc>,
    pub monthly_id: i64,
}

impl Windows {
    pub fn validate(&self) -> Result<(), LimitsError> {
        for id in [self.daily_id, self.weekly_id, self.monthly_id] {
            if !(0..=MAX_COUNTER).contains(&id) {
                return Err(LimitsError::invalid(
                    "cost snapshot window IDs exceed the Valkey Lua integer range",
                ));
            }
        }
        for (start, end) in [
            (self.daily_start, self.daily_end),
            (self.monthly_start, self.monthly_end),
            (self.weekly_start, self.weekly_end),
        ] {
            if end <= start || start.timestamp_millis() < 0 || end.timestamp_millis() > MAX_COUNTER
            {
                return Err(LimitsError::invalid("invalid budget calendar bounds"));
            }
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Snapshot {
    pub owner_id: String,
    pub basis: Basis,
    pub windows: Windows,
    pub daily_accrued: String,
    pub weekly_accrued: String,
    pub monthly_accrued: String,
    pub unpriced_attempts: i64,
    pub request_id: String,
}

impl Snapshot {
    pub fn validate(&self) -> Result<(), LimitsError> {
        if Uuid::parse_str(&self.owner_id).is_err() {
            return Err(LimitsError::invalid(format!(
                "cost snapshot owner ID {:?} is not a UUID",
                self.owner_id
            )));
        }
        self.windows.validate()?;
        for (label, amount) in [
            ("weekly", &self.weekly_accrued),
            ("daily", &self.daily_accrued),
            ("monthly", &self.monthly_accrued),
        ] {
            if !valid_decimal(amount) {
                return Err(LimitsError::invalid(format!(
                    "{label} accrued cost {amount:?} is not a non-negative decimal with at most 12 fractional digits"
                )));
            }
        }
        if !(0..=MAX_COUNTER).contains(&self.unpriced_attempts) {
            return Err(LimitsError::invalid(format!(
                "unpriced attempt count {} exceeds the Valkey Lua integer range",
                self.unpriced_attempts
            )));
        }
        if !self.request_id.is_empty() && Uuid::parse_str(&self.request_id).is_err() {
            return Err(LimitsError::invalid(format!(
                "cost snapshot request ID {:?} is not a UUID",
                self.request_id
            )));
        }
        Ok(())
    }
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Installed {
    pub daily: bool,
    pub monthly: bool,
}
