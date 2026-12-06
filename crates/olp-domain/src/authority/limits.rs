use std::collections::{BTreeMap, BTreeSet};
use std::str::FromStr;

use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};

use crate::attribution;
use crate::ids;
use crate::pricing;
use crate::problem::Problem;

const MAX_REQUEST_LIMIT: i64 = i32::MAX as i64;
const MAX_TOKEN_LIMIT: i64 = (1_i64 << 53) - 1;

pub const fn valid_request_limit(value: Option<i64>) -> bool {
    match value {
        None => true,
        Some(n) => n >= 1 && n <= MAX_REQUEST_LIMIT,
    }
}

pub const fn valid_token_limit(value: Option<i64>) -> bool {
    match value {
        None => true,
        Some(n) => n >= 1 && n <= MAX_TOKEN_LIMIT,
    }
}

pub fn valid_end_user_identifier(identifier: &str) -> bool {
    let bytes = identifier.as_bytes();
    (1..=128).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-'))
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CostBasis {
    #[default]
    Cost,
    Charge,
}

impl CostBasis {
    pub fn parse_opt(raw: &str) -> Result<Self, Problem> {
        match raw {
            "" | "cost" => Ok(Self::Cost),
            "charge" => Ok(Self::Charge),
            _ => Err(Problem::invalid(
                "cost_basis",
                r#"The cost basis must be "cost" or "charge"."#,
            )),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OwnerKind {
    Key,
    Group,
    Aggregate,
    EndUser,
    Supply,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WorkflowBounds {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_iterations: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_tool_calls: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_cost: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_duration_seconds: Option<i32>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct BudgetPolicy {
    pub daily_cost_limit: Option<String>,
    pub monthly_cost_limit: Option<String>,
    pub weekly_cost_limit: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cost_basis: String,
}

impl BudgetPolicy {
    pub fn basis(&self) -> CostBasis {
        if self.cost_basis == "charge" {
            CostBasis::Charge
        } else {
            CostBasis::Cost
        }
    }

    pub const fn is_limited(&self) -> bool {
        self.daily_cost_limit.is_some()
            || self.monthly_cost_limit.is_some()
            || self.weekly_cost_limit.is_some()
    }

    pub fn normalized(&self) -> Result<Self, Problem> {
        let normalized = AdmissionLimits {
            daily_cost_limit: self.daily_cost_limit.clone(),
            monthly_cost_limit: self.monthly_cost_limit.clone(),
            weekly_cost_limit: self.weekly_cost_limit.clone(),
            cost_basis: self.cost_basis.clone(),
            ..AdmissionLimits::default()
        }
        .normalized()?;
        Ok(Self {
            daily_cost_limit: normalized.daily_cost_limit,
            monthly_cost_limit: normalized.monthly_cost_limit,
            weekly_cost_limit: normalized.weekly_cost_limit,
            cost_basis: self.cost_basis.clone(),
        })
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AdmissionLimits {
    pub requests_per_minute: Option<i64>,
    pub tokens_per_minute: Option<i64>,
    pub max_concurrency: Option<i64>,
    pub daily_cost_limit: Option<String>,
    pub monthly_cost_limit: Option<String>,
    pub weekly_cost_limit: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cost_basis: String,
}

impl AdmissionLimits {
    pub const fn is_limited(&self) -> bool {
        self.requests_per_minute.is_some()
            || self.tokens_per_minute.is_some()
            || self.max_concurrency.is_some()
            || self.is_cost_budgeted()
    }

    pub const fn is_cost_budgeted(&self) -> bool {
        self.daily_cost_limit.is_some()
            || self.monthly_cost_limit.is_some()
            || self.weekly_cost_limit.is_some()
    }

    pub fn normalized(&self) -> Result<Self, Problem> {
        if !valid_request_limit(self.requests_per_minute) {
            return Err(Problem::invalid(
                "requests_per_minute",
                "Use a positive integer of at most 2147483647.",
            ));
        }
        if !valid_request_limit(self.max_concurrency) {
            return Err(Problem::invalid(
                "max_concurrency",
                "Use a positive integer of at most 2147483647.",
            ));
        }
        if !valid_token_limit(self.tokens_per_minute) {
            return Err(Problem::invalid(
                "tokens_per_minute",
                "Use a positive integer of at most 9007199254740991.",
            ));
        }
        let _ = CostBasis::parse_opt(&self.cost_basis)?;
        Ok(Self {
            requests_per_minute: self.requests_per_minute,
            tokens_per_minute: self.tokens_per_minute,
            max_concurrency: self.max_concurrency,
            daily_cost_limit: normalize_cost_limit(
                "daily_cost_limit",
                self.daily_cost_limit.as_deref(),
            )?,
            monthly_cost_limit: normalize_cost_limit(
                "monthly_cost_limit",
                self.monthly_cost_limit.as_deref(),
            )?,
            weekly_cost_limit: normalize_cost_limit(
                "weekly_cost_limit",
                self.weekly_cost_limit.as_deref(),
            )?,
            cost_basis: self.cost_basis.clone(),
        })
    }

    pub fn intersect(&self, ceiling: &Self) -> Self {
        let cost_basis = if self.cost_basis.is_empty() {
            ceiling.cost_basis.clone()
        } else {
            self.cost_basis.clone()
        };
        Self {
            requests_per_minute: min_opt_i64(self.requests_per_minute, ceiling.requests_per_minute),
            tokens_per_minute: min_opt_i64(self.tokens_per_minute, ceiling.tokens_per_minute),
            max_concurrency: min_opt_i64(self.max_concurrency, ceiling.max_concurrency),
            daily_cost_limit: min_opt_money(
                self.daily_cost_limit.as_deref(),
                ceiling.daily_cost_limit.as_deref(),
            ),
            monthly_cost_limit: min_opt_money(
                self.monthly_cost_limit.as_deref(),
                ceiling.monthly_cost_limit.as_deref(),
            ),
            weekly_cost_limit: min_opt_money(
                self.weekly_cost_limit.as_deref(),
                ceiling.weekly_cost_limit.as_deref(),
            ),
            cost_basis,
        }
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EndUserPolicy {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limit_template: Option<String>,
    #[serde(default)]
    pub defaults: AdmissionLimits,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub overrides: BTreeMap<String, AdmissionLimits>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub blocked: Vec<String>,
}

impl EndUserPolicy {
    pub fn limits(&self, digest: &str) -> &AdmissionLimits {
        self.overrides.get(digest).unwrap_or(&self.defaults)
    }

    pub fn blocks(&self, digest: &str) -> bool {
        self.blocked.iter().any(|d| d == digest)
    }

    pub fn normalized(&self) -> Result<Self, Problem> {
        validate_template_name(self.limit_template.as_deref())?;
        if self.overrides.len() > 256 || self.blocked.len() > 256 {
            return Err(Problem::invalid(
                "end_user_policy",
                "At most 256 overrides and 256 blocked digests are supported.",
            ));
        }
        let defaults = self.defaults.normalized()?;
        let mut overrides = BTreeMap::new();
        for (digest, policy) in &self.overrides {
            if !attribution::valid_end_user_digest(digest) {
                return Err(Problem::invalid(
                    "end_user_policy.overrides",
                    "Use project-scoped SHA-256 digests as override keys.",
                ));
            }
            overrides.insert(digest.clone(), policy.normalized()?);
        }
        let mut seen = BTreeSet::new();
        for digest in &self.blocked {
            if !attribution::valid_end_user_digest(digest) || !seen.insert(digest.as_str()) {
                return Err(Problem::invalid(
                    "end_user_policy.blocked",
                    "Use unique project-scoped SHA-256 digests.",
                ));
            }
        }
        Ok(Self {
            limit_template: self.limit_template.clone(),
            defaults,
            overrides,
            blocked: self.blocked.clone(),
        })
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RegionalRateLimits {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub requests_per_minute: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tokens_per_minute: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_concurrency: Option<i64>,
}

pub type RouteLimits = BTreeMap<String, AdmissionLimits>;
pub type RegionalLimits = BTreeMap<String, RegionalRateLimits>;
pub type LimitTemplates = BTreeMap<String, AdmissionLimits>;
pub type RouteGroups = BTreeMap<String, Vec<String>>;
pub type AttributionBudgets = BTreeMap<String, BTreeMap<String, BudgetPolicy>>;

pub fn normalize_route_limits(policies: &RouteLimits) -> Result<RouteLimits, Problem> {
    if policies.len() > 100 {
        return Err(Problem::invalid("route_limits", "Use at most 100 routes."));
    }
    policies
        .iter()
        .map(|(route, policy)| {
            if !ids::valid_route_slug(route) {
                return Err(Problem::invalid(
                    "route_limits",
                    "Each entry must name a route slug.",
                ));
            }
            Ok((route.clone(), policy.normalized()?))
        })
        .collect()
}

pub fn validate_regional_limits(regions: &RegionalLimits) -> Result<(), Problem> {
    if regions.len() > 64 {
        return Err(Problem::invalid(
            "regional_limits",
            "Use at most 64 regions.",
        ));
    }
    for (region, policy) in regions {
        if !ids::valid_route_slug(region) {
            return Err(Problem::invalid(
                "regional_limits",
                "Use valid region names.",
            ));
        }
        let _ = AdmissionLimits {
            requests_per_minute: policy.requests_per_minute,
            tokens_per_minute: policy.tokens_per_minute,
            max_concurrency: policy.max_concurrency,
            ..AdmissionLimits::default()
        }
        .normalized()?;
    }
    Ok(())
}

pub fn validate_template_name(name: Option<&str>) -> Result<(), Problem> {
    if name.is_some_and(|n| !ids::valid_route_slug(n)) {
        return Err(Problem::invalid(
            "limit_template",
            "Use a valid template name or null.",
        ));
    }
    Ok(())
}

pub fn validate_route_groups(groups: &RouteGroups) -> Result<(), Problem> {
    if groups.len() > 64 {
        return Err(Problem::invalid(
            "groups",
            "Use at most 64 route groups per project.",
        ));
    }
    for (name, routes) in groups {
        if !ids::valid_route_slug(name) || routes.len() > 100 {
            return Err(Problem::invalid(
                "groups",
                "Use group names and route slugs of 1\u{2013}100 lowercase letters, numbers, dots, underscores or hyphens, and at most 100 routes per group.",
            ));
        }
        let mut seen = BTreeSet::new();
        for route in routes {
            if !ids::valid_route_slug(route) || !seen.insert(route.as_str()) {
                return Err(Problem::invalid(
                    "groups",
                    "Each group must contain unique valid route slugs.",
                ));
            }
        }
    }
    Ok(())
}

fn normalize_cost_limit(
    field: &'static str,
    value: Option<&str>,
) -> Result<Option<String>, Problem> {
    let Some(raw) = value else {
        return Ok(None);
    };
    let trimmed = raw.trim();
    if !pricing::valid_amount(trimmed) || !trimmed.bytes().any(|b| matches!(b, b'1'..=b'9')) {
        return Err(Problem::invalid(
            field,
            "Use a positive decimal amount with at most 12 integer and 12 fractional digits.",
        ));
    }
    Ok(Some(trimmed.to_owned()))
}

fn min_opt_i64(a: Option<i64>, b: Option<i64>) -> Option<i64> {
    match (a, b) {
        (Some(x), Some(y)) => Some(x.min(y)),
        (Some(x), None) | (None, Some(x)) => Some(x),
        (None, None) => None,
    }
}

fn min_opt_money(a: Option<&str>, b: Option<&str>) -> Option<String> {
    match (a, b) {
        (Some(x), Some(y)) => {
            let pick_y = matches!(
                (Decimal::from_str(x), Decimal::from_str(y)),
                (Ok(dx), Ok(dy)) if dy < dx
            );
            Some(if pick_y { y } else { x }.to_owned())
        }
        (Some(x), None) | (None, Some(x)) => Some(x.to_owned()),
        (None, None) => None,
    }
}
