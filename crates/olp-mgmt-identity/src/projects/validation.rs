use std::collections::BTreeMap;

use olp_access::{AccessError, CursorPage};
use olp_domain::attribution;
use olp_domain::authority::{AdmissionLimits, BudgetPolicy, EndUserPolicy};
use olp_domain::patch::Patch;
use olp_domain::problem::{Problem, validate_text};
use olp_limits::LimitsError;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use serde_json::{Map, Value};
use uuid::Uuid;

pub const MAX_ENTITY_NAME_LEN: usize = 100;

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct NameInput {
    #[serde(default)]
    pub name: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RoleInput {
    #[serde(default)]
    pub role: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RawPolicyBody {
    #[serde(default)]
    pub policy: Patch<Box<RawValue>>,
}

#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StrictBudgetPolicy {
    #[serde(default)]
    pub daily_cost_limit: Option<String>,
    #[serde(default)]
    pub monthly_cost_limit: Option<String>,
    #[serde(default)]
    pub weekly_cost_limit: Option<String>,
    #[serde(default)]
    pub cost_basis: Option<String>,
}

impl From<StrictBudgetPolicy> for BudgetPolicy {
    fn from(value: StrictBudgetPolicy) -> Self {
        Self {
            daily_cost_limit: value.daily_cost_limit,
            monthly_cost_limit: value.monthly_cost_limit,
            weekly_cost_limit: value.weekly_cost_limit,
            cost_basis: value.cost_basis.unwrap_or_default(),
        }
    }
}

#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StrictAdmissionLimits {
    #[serde(default)]
    pub requests_per_minute: Option<i64>,
    #[serde(default)]
    pub tokens_per_minute: Option<i64>,
    #[serde(default)]
    pub max_concurrency: Option<i64>,
    #[serde(default)]
    pub daily_cost_limit: Option<String>,
    #[serde(default)]
    pub monthly_cost_limit: Option<String>,
    #[serde(default)]
    pub weekly_cost_limit: Option<String>,
    #[serde(default)]
    pub cost_basis: Option<String>,
}

impl From<StrictAdmissionLimits> for AdmissionLimits {
    fn from(value: StrictAdmissionLimits) -> Self {
        Self {
            requests_per_minute: value.requests_per_minute,
            tokens_per_minute: value.tokens_per_minute,
            max_concurrency: value.max_concurrency,
            daily_cost_limit: value.daily_cost_limit,
            monthly_cost_limit: value.monthly_cost_limit,
            weekly_cost_limit: value.weekly_cost_limit,
            cost_basis: value.cost_basis.unwrap_or_default(),
        }
    }
}

#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StrictAttributionPolicy {
    #[serde(default)]
    pub required_attribution_keys: Option<Vec<String>>,
    #[serde(default)]
    pub attribution_defaults: Option<BTreeMap<String, String>>,
}

impl From<StrictAttributionPolicy> for attribution::Policy {
    fn from(value: StrictAttributionPolicy) -> Self {
        Self {
            required_attribution_keys: value.required_attribution_keys.unwrap_or_default(),
            attribution_defaults: value.attribution_defaults.unwrap_or_default(),
        }
    }
}

#[derive(Debug, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct StrictEndUserPolicy {
    #[serde(default)]
    pub limit_template: Option<String>,
    #[serde(default)]
    pub defaults: Option<StrictAdmissionLimits>,
    #[serde(default)]
    pub overrides: Option<BTreeMap<String, StrictAdmissionLimits>>,
    #[serde(default)]
    pub blocked: Option<Vec<String>>,
}

impl From<StrictEndUserPolicy> for EndUserPolicy {
    fn from(value: StrictEndUserPolicy) -> Self {
        Self {
            limit_template: value.limit_template,
            defaults: value
                .defaults
                .map(AdmissionLimits::from)
                .unwrap_or_default(),
            overrides: value
                .overrides
                .unwrap_or_default()
                .into_iter()
                .map(|(k, v)| (k, AdmissionLimits::from(v)))
                .collect(),
            blocked: value.blocked.unwrap_or_default(),
        }
    }
}

pub fn normalize_entity_name(raw: &str) -> Result<String, Problem> {
    let trimmed = raw.trim();
    validate_text("name", trimmed, MAX_ENTITY_NAME_LEN)?;
    Ok(trimmed.to_owned())
}

pub fn validate_project_name(raw: &str) -> Result<String, Problem> {
    normalize_entity_name(raw)
}

pub fn validate_organization_name(raw: &str) -> Result<String, Problem> {
    normalize_entity_name(raw)
}

pub fn validate_member_role(role: &str) -> Result<(), Problem> {
    if role != "manager" && role != "viewer" {
        return Err(Problem::invalid("role", "Use manager or viewer."));
    }
    Ok(())
}

pub fn decode_policy_patch<T, U>(
    patch: Patch<Box<RawValue>>,
    invalid_detail: &'static str,
) -> Result<Option<U>, Problem>
where
    T: serde::de::DeserializeOwned + Into<U>,
{
    match patch {
        Patch::Missing => Err(Problem::invalid(
            "policy",
            "A policy or explicit null is required.",
        )),
        Patch::Null => Ok(None),
        Patch::Value(raw) => serde_json::from_str::<T>(raw.get())
            .map(|parsed| Some(parsed.into()))
            .map_err(|_| Problem::invalid("policy", invalid_detail)),
    }
}

pub(crate) fn json_objects(rows: Vec<Value>) -> Result<Vec<Map<String, Value>>, AccessError> {
    rows.into_iter()
        .map(|row| match row {
            Value::Object(map) => Ok(map),
            _ => Err(AccessError::Unexpected("query_row_not_object")),
        })
        .collect()
}

pub(crate) fn page_by_key(
    rows: Vec<Value>,
    limit: usize,
    key: &str,
) -> Result<CursorPage<Map<String, Value>>, AccessError> {
    let items = json_objects(rows)?;
    Ok(CursorPage::from_rows(items, limit, |item| {
        item.get(key)
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned()
    }))
}

pub(crate) fn parse_uuids(ids: &[String]) -> Vec<Uuid> {
    ids.iter()
        .filter_map(|id| Uuid::parse_str(id).ok())
        .collect()
}

pub(crate) fn map_limits_err(_err: LimitsError) -> AccessError {
    AccessError::Unexpected("budget_ledger_failed")
}
