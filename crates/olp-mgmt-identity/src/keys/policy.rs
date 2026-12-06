use std::collections::{BTreeMap, HashSet};
use std::net::IpAddr;

use chrono::{DateTime, Utc};
use ipnet::IpNet;
use olp_domain::attribution::{self, DELEGATION_PAIR_KEY, Policy as AttributionPolicy};
use olp_domain::authority::{
    AdmissionLimits, EndUserPolicy, KeyPolicy, MAX_KEY_CIDRS, RegionalLimits, RouteLimits,
    normalize_route_limits, validate_regional_limits, validate_template_name,
};
use olp_domain::ids;
use olp_domain::priority::Priority;
use olp_domain::problem::{Problem, validate_text};
use olp_limits::WorkflowBounds;
use olp_platform::secrets::random_token;
use serde::{Deserialize, Serialize};

use crate::workload::consumer_scopes;

const MAX_ATTRIBUTION_KEYS: usize = 8;

#[allow(clippy::unnecessary_wraps)] // serde default callback must return Option<Vec<String>> to distinguish omission from explicit null
fn default_some_scopes() -> Option<Vec<String>> {
    Some(vec!["inference".to_owned()])
}

#[allow(clippy::unnecessary_wraps)] // serde default callback must return Option<Vec<String>> to distinguish omission from explicit null
const fn default_some_empty_vec() -> Option<Vec<String>> {
    Some(Vec::new())
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StoredKeyPolicy {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run_limits: Option<WorkflowBounds>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_toolsets: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_agents: Vec<String>,
    #[serde(default)]
    pub forbid_response_cache: bool,
    pub limit_template: Option<String>,
    #[serde(default)]
    pub route_limits: RouteLimits,
    #[serde(default)]
    pub regional_limits: RegionalLimits,
    pub rotation_interval_days: Option<i32>,
    #[serde(default)]
    pub allowed_route_groups: Vec<String>,
    #[serde(default)]
    pub required_attribution_keys: Vec<String>,
    #[serde(default)]
    pub attribution_defaults: BTreeMap<String, String>,
    #[serde(default = "default_some_scopes")]
    pub scopes: Option<Vec<String>>,
    #[serde(default = "default_some_empty_vec")]
    pub allowed_routes: Option<Vec<String>>,
    #[serde(default)]
    pub allowed_cidrs: Vec<String>,
    #[serde(default)]
    pub allowed_attribution_keys: Vec<String>,
    pub requests_per_minute: Option<i64>,
    pub tokens_per_minute: Option<i64>,
    pub max_concurrency: Option<i64>,
    pub daily_cost_limit: Option<String>,
    pub monthly_cost_limit: Option<String>,
    pub weekly_cost_limit: Option<String>,
    pub expires_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cost_basis: String,
    #[serde(default)]
    pub allow_provider_state: bool,
    #[serde(default)]
    pub response_metadata: bool,
    pub end_user_source: Option<String>,
    pub end_user_policy: Option<EndUserPolicy>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_priority: Option<String>,
}

impl Default for StoredKeyPolicy {
    fn default() -> Self {
        Self {
            run_limits: None,
            allowed_toolsets: Vec::new(),
            allowed_agents: Vec::new(),
            forbid_response_cache: false,
            limit_template: None,
            route_limits: RouteLimits::new(),
            regional_limits: RegionalLimits::new(),
            rotation_interval_days: None,
            allowed_route_groups: Vec::new(),
            required_attribution_keys: Vec::new(),
            attribution_defaults: BTreeMap::new(),
            scopes: default_some_scopes(),
            allowed_routes: default_some_empty_vec(),
            allowed_cidrs: Vec::new(),
            allowed_attribution_keys: Vec::new(),
            requests_per_minute: None,
            tokens_per_minute: None,
            max_concurrency: None,
            daily_cost_limit: None,
            monthly_cost_limit: None,
            weekly_cost_limit: None,
            expires_at: None,
            cost_basis: String::new(),
            allow_provider_state: false,
            response_metadata: false,
            end_user_source: None,
            end_user_policy: None,
            priority: None,
            max_priority: None,
        }
    }
}

impl StoredKeyPolicy {
    pub fn admission_limits(&self) -> AdmissionLimits {
        AdmissionLimits {
            requests_per_minute: self.requests_per_minute,
            tokens_per_minute: self.tokens_per_minute,
            max_concurrency: self.max_concurrency,
            daily_cost_limit: self.daily_cost_limit.clone(),
            monthly_cost_limit: self.monthly_cost_limit.clone(),
            weekly_cost_limit: self.weekly_cost_limit.clone(),
            cost_basis: self.cost_basis.clone(),
        }
    }

    pub fn attribution_policy(&self) -> AttributionPolicy {
        AttributionPolicy {
            required_attribution_keys: self.required_attribution_keys.clone(),
            attribution_defaults: self.attribution_defaults.clone(),
        }
    }

    pub fn default_priority(&self) -> &str {
        self.priority.as_deref().unwrap_or("normal")
    }

    pub fn priority_ceiling(&self) -> &str {
        self.max_priority
            .as_deref()
            .unwrap_or_else(|| self.default_priority())
    }

    pub fn to_agent_resources_policy(&self) -> KeyPolicy {
        KeyPolicy {
            allowed_toolsets: self.allowed_toolsets.clone(),
            allowed_agents: self.allowed_agents.clone(),
            ..KeyPolicy::default()
        }
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct KeyInput {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub project_id: Option<String>,
    #[serde(default)]
    pub budget_group_id: Option<String>,
    #[serde(flatten)]
    pub policy: StoredKeyPolicy,
}

pub fn generate_api_key_secret() -> (String, String) {
    let lookup = random_token();
    let secret = format!("olp_{lookup}_{}", random_token());
    (lookup, secret)
}

pub fn validate_key_cidrs(cidrs: &[String]) -> Result<(), Problem> {
    if cidrs.len() > MAX_KEY_CIDRS {
        return Err(Problem::invalid(
            "allowed_cidrs",
            "Use at most 64 CIDR ranges.",
        ));
    }
    let mut seen: HashSet<IpNet> = HashSet::with_capacity(cidrs.len());
    for value in cidrs {
        let Ok(prefix) = value.parse::<IpNet>() else {
            return Err(Problem::invalid(
                "allowed_cidrs",
                "Use IPv4 or IPv6 CIDR ranges; express IPv4-mapped addresses as IPv4.",
            ));
        };
        if matches!(prefix.addr(), IpAddr::V6(v6) if v6.to_ipv4_mapped().is_some()) {
            return Err(Problem::invalid(
                "allowed_cidrs",
                "Use IPv4 or IPv6 CIDR ranges; express IPv4-mapped addresses as IPv4.",
            ));
        }
        let masked = prefix.trunc();
        if !seen.insert(masked) {
            return Err(Problem::invalid("allowed_cidrs", "Use unique CIDR ranges."));
        }
    }
    Ok(())
}

pub fn validate_resource_allowlist(field: &'static str, allowed: &[String]) -> Result<(), Problem> {
    if allowed.len() > 100 {
        return Err(Problem::invalid(
            field,
            "Use at most 100 unique resource UUIDs.",
        ));
    }
    let mut seen = HashSet::with_capacity(allowed.len());
    for raw in allowed {
        if !ids::valid(raw) || !seen.insert(raw.as_str()) {
            return Err(Problem::invalid(
                field,
                "Use unique canonical resource UUIDs.",
            ));
        }
    }
    Ok(())
}

fn validate_unique_items<F>(
    items: &[String],
    field: &'static str,
    min_len: usize,
    max_len: usize,
    valid: F,
    len_detail: &'static str,
    item_detail: &'static str,
) -> Result<(), Problem>
where
    F: Fn(&str) -> bool,
{
    if items.len() < min_len || items.len() > max_len {
        return Err(Problem::invalid(field, len_detail));
    }
    let mut seen = HashSet::with_capacity(items.len());
    for item in items {
        if !valid(item) || !seen.insert(item.as_str()) {
            return Err(Problem::invalid(field, item_detail));
        }
    }
    Ok(())
}

pub fn validate_and_normalize_key(
    input: KeyInput,
    expiration_changed: bool,
) -> Result<KeyInput, Problem> {
    validate_key_policy_fields(&input)?;
    let route_limits = normalize_route_limits(&input.policy.route_limits)?;
    validate_regional_limits(&input.policy.regional_limits)?;
    if input
        .policy
        .run_limits
        .as_ref()
        .is_some_and(|r| !r.is_valid())
    {
        return Err(Problem::invalid(
            "run_limits",
            "Use valid workflow run limits.",
        ));
    }
    validate_key_cidrs(&input.policy.allowed_cidrs)?;
    if input.policy.end_user_policy.is_some() && input.policy.end_user_source.is_none() {
        return Err(Problem::invalid(
            "end_user_source",
            "An end-user policy requires an identifier source.",
        ));
    }
    let end_user_policy = input
        .policy
        .end_user_policy
        .as_ref()
        .map(EndUserPolicy::normalized)
        .transpose()?;
    if input
        .policy
        .end_user_source
        .as_deref()
        .is_some_and(|src| src != "header" && src != "native")
    {
        return Err(Problem::invalid(
            "end_user_source",
            "Use header, native, or null to disable end-user identification.",
        ));
    }
    let normalized_limits = input.policy.admission_limits().normalized()?;
    validate_key_priorities(&input.policy)?;
    if expiration_changed && input.policy.expires_at.is_some_and(|exp| exp <= Utc::now()) {
        return Err(Problem::invalid("expires_at", "Choose a future expiry."));
    }
    let mut out = input;
    out.policy.route_limits = route_limits;
    out.policy.end_user_policy = end_user_policy;
    out.policy.daily_cost_limit = normalized_limits.daily_cost_limit;
    out.policy.monthly_cost_limit = normalized_limits.monthly_cost_limit;
    out.policy.weekly_cost_limit = normalized_limits.weekly_cost_limit;
    Ok(out)
}

fn validate_key_policy_fields(input: &KeyInput) -> Result<(), Problem> {
    if let Some(days) = input.policy.rotation_interval_days
        && !(1..=3650).contains(&days)
    {
        return Err(Problem::invalid(
            "rotation_interval_days",
            "Use a rotation interval of 1\u{2013}3650 days, or null.",
        ));
    }
    validate_unique_items(
        &input.policy.allowed_route_groups,
        "allowed_route_groups",
        0,
        64,
        ids::valid_route_slug,
        "Use at most 64 route groups.",
        "Use unique valid group names.",
    )?;
    attribution::validate_policy(Some(&input.policy.attribution_policy()))?;
    validate_template_name(input.policy.limit_template.as_deref())?;
    validate_text("name", &input.name, 100)?;
    let scopes_list = consumer_scopes();
    let scopes = input.policy.scopes.as_deref().unwrap_or(&[]);
    validate_unique_items(
        scopes,
        "scopes",
        1,
        scopes_list.len(),
        |s| scopes_list.iter().any(|allowed| allowed == s),
        "Select at least one unique scope.",
        "Use unique supported consumer scopes.",
    )?;
    validate_resource_allowlist("allowed_toolsets", &input.policy.allowed_toolsets)?;
    validate_resource_allowlist("allowed_agents", &input.policy.allowed_agents)?;
    let Some(routes) = input.policy.allowed_routes.as_deref() else {
        return Err(Problem::invalid(
            "allowed_routes",
            "This field cannot be null.",
        ));
    };
    validate_unique_items(
        routes,
        "allowed_routes",
        0,
        100,
        ids::valid_route_slug,
        "Use at most 100 route slugs.",
        "Use unique valid route slugs.",
    )?;
    validate_unique_items(
        &input.policy.allowed_attribution_keys,
        "allowed_attribution_keys",
        0,
        MAX_ATTRIBUTION_KEYS,
        |key| key != DELEGATION_PAIR_KEY && attribution::valid_key(key),
        "Use at most 8 attribution keys.",
        "Use unique valid attribution keys.",
    )
}

fn validate_key_priorities(policy: &StoredKeyPolicy) -> Result<(), Problem> {
    if let Some(p) = policy.priority.as_deref()
        && Priority::from_name(p).is_none()
    {
        return Err(Problem::invalid(
            "priority",
            "Use critical, high, normal or low.",
        ));
    }
    if let Some(p) = policy.max_priority.as_deref()
        && Priority::from_name(p).is_none()
    {
        return Err(Problem::invalid(
            "max_priority",
            "Use critical, high, normal or low.",
        ));
    }
    let default_rank = Priority::from_name(policy.default_priority()).map_or(2, Priority::rank);
    let ceiling_rank = Priority::from_name(policy.priority_ceiling()).map_or(2, Priority::rank);
    if default_rank < ceiling_rank {
        return Err(Problem::invalid(
            "priority",
            "The default priority cannot exceed max_priority.",
        ));
    }
    Ok(())
}
