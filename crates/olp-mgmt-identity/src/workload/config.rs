use std::collections::{BTreeMap, BTreeSet};

use olp_domain::authority::KeyPolicy;
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_platform::egress::check_identity_url;
use serde::{Deserialize, Serialize};
use thiserror::Error;
use url::Url;

pub const MAX_TOKEN_BYTES: usize = 32_768;

pub const SUPPORTED_ALGORITHMS: [&str; 3] = ["RS256", "ES256", "EdDSA"];

const CONSUMER_SCOPES: [&str; 7] = [
    "inference",
    "models_read",
    "guardrails",
    "tools",
    "agents",
    "traces_write",
    "delegate",
];

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum WorkloadError {
    #[error("workload token is invalid")]
    Token,
    #[error("workload verification keys are unavailable")]
    Keys,
    #[error("invalid workload issuer configuration")]
    InvalidConfig,
}

pub fn consumer_scopes() -> Vec<String> {
    CONSUMER_SCOPES.iter().map(|&s| s.to_owned()).collect()
}

pub const fn supported_algorithms() -> &'static [&'static str] {
    &SUPPORTED_ALGORITHMS
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Mapping {
    #[serde(default, skip_serializing_if = "is_false")]
    pub agent_principal: bool,
    pub name: String,
    #[serde(rename = "match")]
    pub match_claims: BTreeMap<String, String>,
    pub project_id: String,
    pub limit_template: String,
    pub route_groups: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_toolsets: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_agents: Vec<String>,
    pub scopes: Vec<String>,
    #[serde(default)]
    pub end_user_claim: Option<String>,
    #[serde(default)]
    pub allow_provider_state: bool,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Config {
    pub name: String,
    pub issuer: String,
    pub jwks_url: String,
    pub enabled: bool,
    pub audiences: Vec<String>,
    pub algorithms: Vec<String>,
    pub max_lifetime_seconds: i64,
    pub disabled_key_ids: Vec<String>,
    pub mappings: Vec<Mapping>,
}

#[allow(clippy::trivially_copy_pass_by_ref)] // serde skip_serializing_if passes &bool
const fn is_false(value: &bool) -> bool {
    !*value
}

impl Config {
    pub fn validate(&self) -> Result<(), WorkloadError> {
        if self.name.trim().is_empty()
            || self.name.len() > 100
            || !(60..=86_400).contains(&self.max_lifetime_seconds)
        {
            return Err(WorkloadError::InvalidConfig);
        }
        for raw in [&self.issuer, &self.jwks_url] {
            if !valid_endpoint_url(raw) {
                return Err(WorkloadError::InvalidConfig);
            }
        }
        if !unique_strings(&self.audiences, 1, 32, 256)
            || !unique_strings(&self.algorithms, 1, SUPPORTED_ALGORITHMS.len(), 16)
            || !unique_strings(&self.disabled_key_ids, 0, 64, 128)
            || self.mappings.is_empty()
            || self.mappings.len() > 32
        {
            return Err(WorkloadError::InvalidConfig);
        }
        if self
            .algorithms
            .iter()
            .any(|alg| !SUPPORTED_ALGORITHMS.contains(&alg.as_str()))
        {
            return Err(WorkloadError::InvalidConfig);
        }
        let mut names = BTreeSet::new();
        for mapping in &self.mappings {
            validate_mapping(mapping, &mut names)?;
        }
        Ok(())
    }
}

fn validate_mapping<'a>(
    mapping: &'a Mapping,
    names: &mut BTreeSet<&'a str>,
) -> Result<(), WorkloadError> {
    if !ids::valid_route_slug(&mapping.name)
        || !names.insert(mapping.name.as_str())
        || !ids::valid_route_slug(&mapping.limit_template)
        || mapping.match_claims.len() > 16
    {
        return Err(WorkloadError::InvalidConfig);
    }
    if mapping.agent_principal {
        let has_sub = mapping
            .match_claims
            .get("/sub")
            .is_some_and(|v| !v.is_empty());
        let has_client = ["/client_id", "/azp", "/appid"].iter().any(|key| {
            mapping
                .match_claims
                .get(*key)
                .is_some_and(|v| !v.is_empty())
        });
        if !has_sub || !has_client {
            return Err(WorkloadError::InvalidConfig);
        }
    }
    if !ids::valid_or_nil(&mapping.project_id) {
        return Err(WorkloadError::InvalidConfig);
    }
    if !unique_strings(&mapping.route_groups, 0, 64, 100)
        || !unique_strings(&mapping.scopes, 1, CONSUMER_SCOPES.len(), 32)
    {
        return Err(WorkloadError::InvalidConfig);
    }
    let needs_routes = mapping
        .scopes
        .iter()
        .any(|s| s == "inference" || s == "models_read");
    if mapping.route_groups.is_empty() && needs_routes {
        return Err(WorkloadError::InvalidConfig);
    }
    if mapping
        .route_groups
        .iter()
        .any(|g| !ids::valid_route_slug(g))
        || mapping
            .scopes
            .iter()
            .any(|s| !CONSUMER_SCOPES.contains(&s.as_str()))
    {
        return Err(WorkloadError::InvalidConfig);
    }
    for allowed in [&mapping.allowed_toolsets, &mapping.allowed_agents] {
        if !unique_strings(allowed, 0, 100, 36) || allowed.iter().any(|id| !ids::valid(id)) {
            return Err(WorkloadError::InvalidConfig);
        }
    }
    for (ptr, val) in &mapping.match_claims {
        if !claim_pointer(ptr) || val.is_empty() || val.len() > 1024 {
            return Err(WorkloadError::InvalidConfig);
        }
    }
    if mapping
        .end_user_claim
        .as_deref()
        .is_some_and(|ptr| !claim_pointer(ptr))
    {
        return Err(WorkloadError::InvalidConfig);
    }
    Ok(())
}

fn valid_endpoint_url(raw: &str) -> bool {
    if raw.len() > 2048 {
        return false;
    }
    let Ok(parsed) = Url::parse(raw) else {
        return false;
    };
    let scheme_ok = parsed.scheme() == "https" || parsed.scheme() == "http";
    scheme_ok
        && parsed.host_str().is_some_and(|h| !h.is_empty())
        && parsed.username().is_empty()
        && parsed.password().is_none()
        && parsed.fragment().is_none()
}

pub fn claim_pointer(pointer: &str) -> bool {
    pointer.starts_with('/') && pointer.len() <= 256
}

pub fn unique_strings(values: &[String], min: usize, max: usize, width: usize) -> bool {
    if values.len() < min || values.len() > max {
        return false;
    }
    let mut seen = BTreeSet::new();
    for item in values {
        if item.is_empty()
            || item.len() > width
            || item.contains(['\r', '\n', '\0'])
            || !seen.insert(item.as_str())
        {
            return false;
        }
    }
    true
}

pub fn workload_policy(mapping: &Mapping) -> KeyPolicy {
    KeyPolicy {
        scopes: mapping.scopes.clone(),
        allowed_toolsets: mapping.allowed_toolsets.clone(),
        allowed_agents: mapping.allowed_agents.clone(),
        allowed_routes: Vec::new(),
        allowed_attribution_keys: Vec::new(),
        allowed_route_groups: mapping.route_groups.clone(),
        limit_template: Some(mapping.limit_template.clone()),
        allow_provider_state: mapping.allow_provider_state,
        ..KeyPolicy::default()
    }
}

pub fn validate_workload_config(input: &Config) -> Result<(), Problem> {
    if input.validate().is_err() {
        return Err(Problem::invalid(
            "issuer",
            "Supply a bounded issuer, audiences, signature algorithms and explicit claim mappings.",
        ));
    }
    for raw in [&input.issuer, &input.jwks_url] {
        if check_identity_url(raw).is_err() {
            return Err(Problem::invalid(
                "issuer",
                "Use secure identity endpoint URLs.",
            ));
        }
    }
    Ok(())
}
