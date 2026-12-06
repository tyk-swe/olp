use std::collections::{BTreeMap, HashMap, HashSet};
use std::time::Instant;

use chrono::{DateTime, Utc};
use olp_domain::authority::{
    AdmissionLimits, AttributionBudgets, Authority, BudgetPolicy, KeyPolicy,
};
use olp_routing::Eligibility;
use serde::{Deserialize, Serialize};

use crate::replica::AUTHORITY_STALE_AFTER;

#[derive(Debug, Clone)]
pub struct AuthorityStatus {
    pub loaded: bool,
    pub id: String,
    pub sequence: i64,
    pub read_at: Option<DateTime<Utc>>,
    pub stale: bool,
}

#[derive(Debug, Clone)]
pub struct KeyRecord {
    pub expires_at: Option<DateTime<Utc>>,
    pub authority: Authority,
    pub digest: Vec<u8>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WorkloadIssuerConfig {
    pub issuer: String,
    #[serde(default)]
    pub jwks_url: String,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub mappings: Vec<WorkloadMapping>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct WorkloadMapping {
    pub name: String,
    pub project_id: String,
    #[serde(default)]
    pub scopes: Vec<String>,
    #[serde(default)]
    pub allowed_routes: Vec<String>,
    #[serde(default)]
    pub allowed_route_groups: Vec<String>,
    #[serde(default)]
    pub allowed_toolsets: Vec<String>,
    #[serde(default)]
    pub allowed_agents: Vec<String>,
    #[serde(default)]
    pub agent_principal: bool,
    #[serde(default)]
    pub limit_template: Option<String>,
}

#[derive(Debug, Clone)]
pub struct WorkloadIssuer {
    pub id: String,
    pub creator: String,
    pub revision: String,
    pub config: WorkloadIssuerConfig,
    pub bindings: HashMap<String, Authority>,
}

#[derive(Debug, Clone)]
pub struct AgentResourceAuthority {
    pub project_id: String,
    pub kind: String,
    pub revisions: HashSet<String>,
}

#[derive(Debug, Clone)]
pub struct McpToolAuthority {
    pub publication_id: String,
    pub revision_id: String,
    pub project_id: String,
    pub servers: HashMap<String, String>,
}

#[derive(Debug, Clone)]
pub struct AuthorityState {
    pub loaded: bool,
    pub read_at_monotonic: Instant,
    pub read_at_utc: Option<DateTime<Utc>>,
    pub id: String,
    pub sequence: i64,
    pub keys: HashMap<String, KeyRecord>,
    pub ineligible: HashMap<String, Eligibility>,
    pub budget_increases: BTreeMap<String, String>,
    pub installation_budget: Option<BudgetPolicy>,
    pub project_organizations: HashMap<String, String>,
    pub organization_budgets: HashMap<String, Option<BudgetPolicy>>,
    pub project_budgets: HashMap<String, Option<BudgetPolicy>>,
    pub project_attribution_budgets: HashMap<String, AttributionBudgets>,
    pub workload_issuers: HashMap<String, WorkloadIssuer>,
    pub workload_principals: HashMap<String, Authority>,
    pub agent_principals: HashMap<String, Authority>,
    pub agent_resources: HashMap<String, AgentResourceAuthority>,
    pub mcp_tools: HashMap<String, McpToolAuthority>,
}

impl Default for AuthorityState {
    fn default() -> Self {
        Self {
            loaded: false,
            read_at_monotonic: Instant::now(),
            read_at_utc: None,
            id: String::new(),
            sequence: 0,
            keys: HashMap::new(),
            ineligible: HashMap::new(),
            budget_increases: BTreeMap::new(),
            installation_budget: None,
            project_organizations: HashMap::new(),
            organization_budgets: HashMap::new(),
            project_budgets: HashMap::new(),
            project_attribution_budgets: HashMap::new(),
            workload_issuers: HashMap::new(),
            workload_principals: HashMap::new(),
            agent_principals: HashMap::new(),
            agent_resources: HashMap::new(),
            mcp_tools: HashMap::new(),
        }
    }
}

impl AuthorityState {
    pub fn is_stale(&self, now: Instant) -> bool {
        !self.loaded
            || now.saturating_duration_since(self.read_at_monotonic) > AUTHORITY_STALE_AFTER
    }

    pub fn status(&self, now: Instant) -> AuthorityStatus {
        AuthorityStatus {
            loaded: self.loaded,
            id: self.id.clone(),
            sequence: self.sequence,
            read_at: self.read_at_utc,
            stale: self.is_stale(now),
        }
    }

    pub fn has_hard_limits(&self) -> bool {
        for issuer in self.workload_issuers.values() {
            if !issuer.config.enabled {
                continue;
            }
            for auth in issuer.bindings.values() {
                if policy_has_limits(&auth.policy) || auth.project_end_user_policy.is_some() {
                    return true;
                }
            }
        }
        if self
            .installation_budget
            .as_ref()
            .is_some_and(budget_policy_limited)
            || self
                .project_attribution_budgets
                .values()
                .any(|p| !p.is_empty())
            || self
                .organization_budgets
                .values()
                .flatten()
                .any(budget_policy_limited)
            || self
                .project_budgets
                .values()
                .flatten()
                .any(budget_policy_limited)
        {
            return true;
        }
        self.keys.values().any(|record| {
            let auth = &record.authority;
            policy_has_limits(&auth.policy)
                || auth.project_end_user_policy.is_some()
                || auth.budget_group_rpm.is_some()
                || auth.budget_group_tpm.is_some()
                || auth.budget_group_concurrency.is_some()
                || auth.budget_group_daily_cost_limit.is_some()
                || auth.budget_group_weekly_cost_limit.is_some()
                || auth.budget_group_monthly_cost_limit.is_some()
        })
    }

    pub fn current_agent_principal(
        &self,
        auth: &Authority,
        scope: &str,
        id: &str,
        project: &str,
        now: DateTime<Utc>,
        allow_paused: bool,
    ) -> bool {
        let mut current = self.agent_principals.get(&auth.id).cloned();
        if !auth.workload_digest.is_empty() {
            let Some(principal) = self.workload_principals.get(&auth.workload_digest) else {
                return false;
            };
            if principal.id != auth.id
                || principal.workload_issuer_id.is_none()
                || principal.workload_issuer_id != auth.workload_issuer_id
                || principal.workload_mapping != auth.workload_mapping
                || principal.project_id.as_deref() != Some(project)
            {
                return false;
            }
            current = self.workload_issuers.values().find_map(|issuer| {
                if Some(issuer.id.as_str()) != principal.workload_issuer_id.as_deref() {
                    return None;
                }
                if !issuer.config.enabled || issuer.revision != auth.workload_revision {
                    return None;
                }
                let mut bound = issuer.bindings.get(&principal.workload_mapping)?.clone();
                bound.id.clone_from(&principal.id);
                bound.revoked_at = principal.revoked_at;
                bound.paused_at = principal.paused_at;
                Some(bound)
            });
        }
        let Some(mut resolved) = current else {
            return false;
        };
        if resolved.id != auth.id {
            return false;
        }
        if allow_paused {
            resolved.paused_at = None;
        }
        if !allows_resource(&resolved, scope, id, project, now) {
            return false;
        }
        if auth.delegation_agent_id.is_empty() {
            return true;
        }
        let Some(limits) = &auth.delegation_agent_limits else {
            return false;
        };
        if limits.id != auth.delegation_agent_id || limits.workload_digest.is_empty() {
            return false;
        }
        let delegated = Authority {
            id: auth.delegation_agent_id.clone(),
            workload_issuer_id: limits.workload_issuer_id.clone(),
            workload_digest: limits.workload_digest.clone(),
            workload_revision: limits.workload_revision.clone(),
            workload_mapping: limits.workload_mapping.clone(),
            ..Authority::default()
        };
        self.current_agent_principal(&delegated, scope, id, project, now, allow_paused)
    }
}

pub fn allows_resource(
    auth: &Authority,
    scope: &str,
    id: &str,
    project: &str,
    now: DateTime<Utc>,
) -> bool {
    if auth.project_id.as_deref() != Some(project)
        || auth.revoked_at.is_some()
        || auth.paused_at.is_some()
        || auth.expires_at.is_some_and(|exp| exp <= now)
    {
        return false;
    }
    if !auth.policy.scopes.iter().any(|s| s == scope) {
        return false;
    }
    match scope {
        "tools" => {
            auth.policy.allowed_toolsets.is_empty()
                || auth.policy.allowed_toolsets.iter().any(|t| t == id)
        }
        "agents" => {
            auth.policy.allowed_agents.is_empty()
                || auth.policy.allowed_agents.iter().any(|a| a == id)
        }
        _ => false,
    }
}

const fn budget_policy_limited(policy: &BudgetPolicy) -> bool {
    policy.daily_cost_limit.is_some()
        || policy.weekly_cost_limit.is_some()
        || policy.monthly_cost_limit.is_some()
}

const fn admission_limits_limited(limits: &AdmissionLimits) -> bool {
    limits.requests_per_minute.is_some()
        || limits.tokens_per_minute.is_some()
        || limits.max_concurrency.is_some()
        || limits.daily_cost_limit.is_some()
        || limits.weekly_cost_limit.is_some()
        || limits.monthly_cost_limit.is_some()
}

fn policy_has_limits(policy: &KeyPolicy) -> bool {
    policy.requests_per_minute.is_some()
        || policy.tokens_per_minute.is_some()
        || policy.max_concurrency.is_some()
        || policy.daily_cost_limit.is_some()
        || policy.weekly_cost_limit.is_some()
        || policy.monthly_cost_limit.is_some()
        || policy.end_user_policy.is_some()
        || policy.route_limits.values().any(admission_limits_limited)
}
