mod limits;

use std::collections::{BTreeMap, BTreeSet};
use std::net::IpAddr;

use chrono::{DateTime, Utc};
use ipnet::IpNet;
use serde::{Deserialize, Serialize};

use crate::attribution::{self, DELEGATION_PAIR_KEY};

pub use limits::{
    AdmissionLimits, AttributionBudgets, BudgetPolicy, CostBasis, EndUserPolicy, LimitTemplates,
    OwnerKind, RegionalLimits, RegionalRateLimits, RouteGroups, RouteLimits, WorkflowBounds,
    normalize_route_limits, valid_end_user_identifier, valid_request_limit, valid_token_limit,
    validate_regional_limits, validate_route_groups, validate_template_name,
};

pub const MAX_KEY_CIDRS: usize = 64;

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct KeyPolicy {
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
    #[serde(default)]
    pub scopes: Vec<String>,
    #[serde(default)]
    pub allowed_routes: Vec<String>,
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

impl KeyPolicy {
    pub fn default_priority(&self) -> &str {
        self.priority.as_deref().unwrap_or("normal")
    }

    pub fn priority_ceiling(&self) -> &str {
        self.max_priority
            .as_deref()
            .unwrap_or_else(|| self.default_priority())
    }

    pub fn in_region(&self, region: &str) -> Self {
        if region.is_empty() {
            return self.clone();
        }
        let Some(overrides) = self.regional_limits.get(region) else {
            return self.clone();
        };
        let mut next = self.clone();
        if overrides.requests_per_minute.is_some() {
            next.requests_per_minute = overrides.requests_per_minute;
        }
        if overrides.tokens_per_minute.is_some() {
            next.tokens_per_minute = overrides.tokens_per_minute;
        }
        if overrides.max_concurrency.is_some() {
            next.max_concurrency = overrides.max_concurrency;
        }
        next
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SecretOverlap {
    pub lookup_id: String,
    pub expires_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TaskCapability {
    pub digest: String,
    pub route_revisions: Vec<String>,
    pub toolset_revisions: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DelegationAgentLimits {
    pub id: String,
    pub lookup_id: String,
    pub workload_issuer_id: Option<String>,
    pub workload_digest: String,
    pub workload_revision: String,
    pub workload_mapping: String,
    pub limits: AdmissionLimits,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Authority {
    pub id: String,
    pub issuer: String,
    pub lookup_id: String,
    pub limit_lookup_id: String,
    pub installation_id: String,
    pub organization_id: Option<String>,
    pub project_id: Option<String>,
    pub policy: KeyPolicy,
    pub expires_at: Option<DateTime<Utc>>,
    pub revoked_at: Option<DateTime<Utc>>,
    pub paused_at: Option<DateTime<Utc>>,
    pub secret_overlap: Option<SecretOverlap>,
    pub task_capability: Option<TaskCapability>,
    pub delegation_agent_limits: Option<DelegationAgentLimits>,
    pub snapshot_id: String,
    pub agent_principal: bool,
    pub delegation_agent_id: String,
    pub delegation_member_id: String,
    pub delegation_pair_digest: String,
    pub delegation_token_digest: String,
    pub workload_issuer_id: Option<String>,
    pub workload_digest: String,
    pub workload_revision: String,
    pub workload_mapping: String,
    pub budget_increases: BTreeMap<String, String>,
    pub installation_budget: Option<BudgetPolicy>,
    pub organization_budget: Option<BudgetPolicy>,
    pub project_budget: Option<BudgetPolicy>,
    pub project_attribution_budgets: AttributionBudgets,
    pub project_attribution_policy: attribution::Policy,
    pub attribution: BTreeMap<String, String>,
    pub end_user_digest: String,
    pub project_end_user_policy: Option<EndUserPolicy>,
    pub budget_group_id: Option<String>,
    pub budget_group_template: Option<String>,
    pub budget_group_rpm: Option<i64>,
    pub budget_group_tpm: Option<i64>,
    pub budget_group_concurrency: Option<i64>,
    pub budget_group_cost_basis: String,
    pub budget_group_daily_cost_limit: Option<String>,
    pub budget_group_weekly_cost_limit: Option<String>,
    pub budget_group_monthly_cost_limit: Option<String>,
    pub allowed_group_routes: BTreeSet<String>,
}

impl Authority {
    pub fn limits_lookup(&self) -> &str {
        if self.limit_lookup_id.is_empty() {
            &self.lookup_id
        } else {
            &self.limit_lookup_id
        }
    }

    pub fn allows(
        &self,
        scope: &str,
        route: &str,
        project_id: Option<&str>,
        now: DateTime<Utc>,
    ) -> bool {
        if self.project_id.as_deref() != project_id {
            return false;
        }
        if !matches!(scope, "inference" | "models_read" | "guardrails") {
            return false;
        }
        if self.revoked_at.is_some()
            || self.paused_at.is_some()
            || self.expires_at.is_some_and(|exp| exp <= now)
        {
            return false;
        }
        self.policy.scopes.iter().any(|s| s == scope) && self.allows_route(route)
    }

    pub fn allows_route(&self, route: &str) -> bool {
        if self.policy.allowed_routes.is_empty() && self.policy.allowed_route_groups.is_empty() {
            return true;
        }
        self.policy.allowed_routes.iter().any(|r| r == route)
            || self.allowed_group_routes.contains(route)
    }

    pub fn allows_client_ip(&self, client_ip: &str) -> bool {
        if self.policy.allowed_cidrs.is_empty() {
            return true;
        }
        if self.policy.allowed_cidrs.len() > MAX_KEY_CIDRS || client_ip.contains('%') {
            return false;
        }
        let Ok(parsed) = client_ip.parse::<IpAddr>() else {
            return false;
        };
        let normalized_ip = unmap_ipv4_mapped(parsed);
        let mut allowed = false;
        for cidr in &self.policy.allowed_cidrs {
            let Ok(prefix) = cidr.parse::<IpNet>() else {
                return false;
            };
            if matches!(prefix.addr(), IpAddr::V6(v6) if v6.to_ipv4_mapped().is_some()) {
                return false;
            }
            allowed = allowed || prefix.contains(&normalized_ip);
        }
        allowed
    }

    pub fn allows_end_user(&self, digest: &str) -> bool {
        if self.policy.end_user_policy.is_none() && self.project_end_user_policy.is_none() {
            return true;
        }
        !digest.is_empty()
            && !self
                .policy
                .end_user_policy
                .as_ref()
                .is_some_and(|p| p.blocks(digest))
            && !self
                .project_end_user_policy
                .as_ref()
                .is_some_and(|p| p.blocks(digest))
    }

    pub fn budget_attribution(&self) -> BTreeMap<String, String> {
        if self.delegation_pair_digest.is_empty() {
            return self.attribution.clone();
        }
        let mut labels = self.attribution.clone();
        labels.insert(
            DELEGATION_PAIR_KEY.to_owned(),
            self.delegation_pair_digest.clone(),
        );
        labels
    }
}

fn unmap_ipv4_mapped(addr: IpAddr) -> IpAddr {
    match addr {
        IpAddr::V6(v6) => v6.to_ipv4_mapped().map_or(IpAddr::V6(v6), IpAddr::V4),
        IpAddr::V4(v4) => IpAddr::V4(v4),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::ids;

    #[test]
    fn enforces_client_ip_cidrs_and_fails_closed_on_invalid_cidr() {
        let mut auth = Authority::default();
        assert!(auth.allows_client_ip("203.0.113.10"));

        auth.policy.allowed_cidrs = vec!["203.0.113.0/24".to_owned()];
        assert!(auth.allows_client_ip("203.0.113.42"));
        assert!(auth.allows_client_ip("::ffff:203.0.113.42"));
        assert!(!auth.allows_client_ip("198.51.100.1"));
        assert!(!auth.allows_client_ip("not-an-ip"));

        auth.policy.allowed_cidrs.push("invalid-cidr".to_owned());
        assert!(!auth.allows_client_ip("203.0.113.42"));
    }

    #[test]
    fn checks_scope_route_expiry_and_limit_intersection() {
        let now = Utc::now();
        let project = ids::new_uuid_v7();
        let auth = Authority {
            project_id: Some(project.clone()),
            policy: KeyPolicy {
                scopes: vec!["inference".to_owned()],
                allowed_routes: vec!["chat-prod".to_owned()],
                ..KeyPolicy::default()
            },
            ..Authority::default()
        };
        assert!(auth.allows("inference", "chat-prod", Some(&project), now));
        assert!(!auth.allows("inference", "other-route", Some(&project), now));
        assert!(!auth.allows("models_read", "chat-prod", Some(&project), now));

        let local = AdmissionLimits {
            requests_per_minute: Some(100),
            daily_cost_limit: Some("50.00".to_owned()),
            ..AdmissionLimits::default()
        };
        let ceiling = AdmissionLimits {
            requests_per_minute: Some(60),
            daily_cost_limit: Some("25.50".to_owned()),
            ..AdmissionLimits::default()
        };
        let tight = local.intersect(&ceiling);
        assert_eq!(tight.requests_per_minute, Some(60));
        assert_eq!(tight.daily_cost_limit.as_deref(), Some("25.50"));
    }
}
