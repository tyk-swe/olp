use std::collections::BTreeMap;

use olp_access::{AccessError, Operation, Principal, ProjectAccess};
use olp_domain::attribution;
use olp_domain::authority::{
    AdmissionLimits, AttributionBudgets, BudgetPolicy, EndUserPolicy, KeyPolicy, LimitTemplates,
};
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_limits::{
    aggregate_budget_id, attribution_budget_id, end_user_key_id, end_user_project_id,
    key_route_budget_id, valid_budget_boundary,
};
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct BudgetTarget {
    #[serde(default)]
    pub kind: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub route: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub end_user_digest: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub label: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub value: String,
}

#[derive(Debug, Clone)]
pub struct ResolvedTarget {
    pub owner: String,
    pub project: Option<String>,
    pub policy: Option<BudgetPolicy>,
}

pub fn validate_budget_target(target: &BudgetTarget) -> Result<BudgetTarget, Problem> {
    if !valid_budget_boundary(&target.kind) {
        return Err(Problem::invalid(
            "target.kind",
            "Choose a supported budget boundary.",
        ));
    }
    let id = if target.kind != "installation" {
        ids::parse(&target.id)
            .map_err(|_| Problem::invalid("target.id", "A resource UUID is required."))?
    } else if !target.id.is_empty() {
        return Err(Problem::invalid(
            "target.id",
            "Installation targets have no resource ID.",
        ));
    } else {
        String::new()
    };
    if (target.kind == "key_route" && !ids::valid_route_slug(&target.route))
        || (target.kind != "key_route" && !target.route.is_empty())
    {
        return Err(Problem::invalid(
            "target.route",
            "Supply a route only for a key-route budget.",
        ));
    }
    let identified = matches!(target.kind.as_str(), "key_end_user" | "project_end_user");
    if (identified && !attribution::valid_end_user_digest(&target.end_user_digest))
        || (!identified && !target.end_user_digest.is_empty())
    {
        return Err(Problem::invalid(
            "target.end_user_digest",
            "Supply a digest only for an end-user budget.",
        ));
    }
    if target.kind == "attribution" {
        if !attribution::valid_key(&target.label) || !attribution::valid_value(&target.value) {
            return Err(Problem::invalid(
                "target",
                "Supply a valid attribution label and value.",
            ));
        }
    } else if !target.label.is_empty() || !target.value.is_empty() {
        return Err(Problem::invalid(
            "target",
            "Labels belong only to attribution budgets.",
        ));
    }
    Ok(BudgetTarget {
        kind: target.kind.clone(),
        id,
        route: target.route.clone(),
        end_user_digest: target.end_user_digest.clone(),
        label: target.label.clone(),
        value: target.value.clone(),
    })
}

pub fn cap_for_window<'a>(policy: Option<&'a BudgetPolicy>, window: &str) -> Option<&'a str> {
    let policy = policy?;
    match window {
        "day" => policy.daily_cost_limit.as_deref(),
        "week" => policy.weekly_cost_limit.as_deref(),
        "month" => policy.monthly_cost_limit.as_deref(),
        _ => None,
    }
}

pub fn budget_increase_scope(
    principal: &Principal,
    target: &BudgetTarget,
    project: Option<&str>,
    access: ProjectAccess,
) -> Result<(), Problem> {
    if target.kind == "organization" {
        return principal.require_organization(&target.id, access);
    }
    principal.require_project(project, access)
}

fn costs(limits: &AdmissionLimits) -> BudgetPolicy {
    BudgetPolicy {
        daily_cost_limit: limits.daily_cost_limit.clone(),
        weekly_cost_limit: limits.weekly_cost_limit.clone(),
        monthly_cost_limit: limits.monthly_cost_limit.clone(),
        cost_basis: String::new(),
    }
}

fn key_admission_limits(policy: &KeyPolicy) -> AdmissionLimits {
    AdmissionLimits {
        requests_per_minute: policy.requests_per_minute,
        tokens_per_minute: policy.tokens_per_minute,
        max_concurrency: policy.max_concurrency,
        daily_cost_limit: policy.daily_cost_limit.clone(),
        monthly_cost_limit: policy.monthly_cost_limit.clone(),
        weekly_cost_limit: policy.weekly_cost_limit.clone(),
        cost_basis: policy.cost_basis.clone(),
    }
}

fn resolve_template_limits(
    templates: &LimitTemplates,
    name: Option<&str>,
    local: &AdmissionLimits,
) -> Result<AdmissionLimits, Problem> {
    let Some(name) = name else {
        return Ok(local.clone());
    };
    let Some(base) = templates.get(name) else {
        return Err(Problem::invalid(
            "limit_template",
            "The referenced template must exist in the same project.",
        ));
    };
    let normalized_local = local.normalized()?;
    let normalized_base = base.normalized()?;
    Ok(normalized_local.intersect(&normalized_base))
}

fn resolve_end_user_policy(
    templates: &LimitTemplates,
    policy: Option<&EndUserPolicy>,
) -> Result<Option<EndUserPolicy>, Problem> {
    let Some(policy) = policy else {
        return Ok(None);
    };
    if policy.limit_template.is_none() {
        return Ok(Some(policy.clone()));
    }
    let defaults = resolve_template_limits(
        templates,
        policy.limit_template.as_deref(),
        &policy.defaults,
    )?;
    let mut overrides = BTreeMap::new();
    for (digest, local) in &policy.overrides {
        let resolved = resolve_template_limits(templates, policy.limit_template.as_deref(), local)?;
        overrides.insert(digest.clone(), resolved);
    }
    Ok(Some(EndUserPolicy {
        limit_template: policy.limit_template.clone(),
        defaults,
        overrides,
        blocked: policy.blocked.clone(),
    }))
}

fn bind_key_policy_templates(
    project_id: Option<&str>,
    policy: &KeyPolicy,
    templates: &LimitTemplates,
) -> Result<KeyPolicy, Problem> {
    let uses_templates = policy.limit_template.is_some()
        || policy
            .end_user_policy
            .as_ref()
            .is_some_and(|p| p.limit_template.is_some());
    if !uses_templates {
        return Ok(policy.clone());
    }
    if project_id.is_none() {
        return Err(Problem::invalid(
            "limit_template",
            "Templates require a project.",
        ));
    }
    let resolved_limits = resolve_template_limits(
        templates,
        policy.limit_template.as_deref(),
        &key_admission_limits(policy),
    )?;
    let resolved_end_user = resolve_end_user_policy(templates, policy.end_user_policy.as_ref())?;
    Ok(KeyPolicy {
        requests_per_minute: resolved_limits.requests_per_minute,
        tokens_per_minute: resolved_limits.tokens_per_minute,
        max_concurrency: resolved_limits.max_concurrency,
        daily_cost_limit: resolved_limits.daily_cost_limit,
        monthly_cost_limit: resolved_limits.monthly_cost_limit,
        weekly_cost_limit: resolved_limits.weekly_cost_limit,
        cost_basis: resolved_limits.cost_basis,
        end_user_policy: resolved_end_user,
        ..policy.clone()
    })
}

pub async fn resolve_target(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    installation: &str,
    raw_target: &BudgetTarget,
) -> Result<ResolvedTarget, AccessError> {
    let target = validate_budget_target(raw_target)?;
    if target.kind == "installation" {
        principal.authorize(Operation::Settings)?;
        let policy: Option<Json<BudgetPolicy>> =
            sqlx::query_scalar("SELECT budget_policy FROM olp.installation WHERE singleton")
                .fetch_one(&mut **tx)
                .await?;
        return Ok(ResolvedTarget {
            owner: aggregate_budget_id("installation", installation),
            project: None,
            policy: policy.map(|j| j.0),
        });
    }
    if target.kind == "organization" {
        principal.authorize(Operation::ManageOrganization)?;
        principal.require_organization(&target.id, ProjectAccess::Change)?;
        let org_uuid = Uuid::parse_str(&target.id).map_err(|_| Problem::not_found())?;
        let policy: Option<Json<BudgetPolicy>> =
            sqlx::query_scalar("SELECT budget_policy FROM olp.organizations WHERE id = $1")
                .bind(org_uuid)
                .fetch_one(&mut **tx)
                .await?;
        return Ok(ResolvedTarget {
            owner: aggregate_budget_id("organization", &target.id),
            project: None,
            policy: policy.map(|j| j.0),
        });
    }
    principal.authorize(Operation::Keys)?;
    match target.kind.as_str() {
        "project" | "project_end_user" | "attribution" => {
            project_budget_target(tx, principal, &target).await
        }
        "budget_group" => budget_group_target(tx, principal, &target).await,
        _ => key_budget_target(tx, principal, &target).await,
    }
}

type ProjectTargetRow = (
    Option<Json<BudgetPolicy>>,
    Option<Json<EndUserPolicy>>,
    Json<LimitTemplates>,
    Json<AttributionBudgets>,
);

async fn project_budget_target(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    target: &BudgetTarget,
) -> Result<ResolvedTarget, AccessError> {
    principal.require_project(Some(&target.id), ProjectAccess::Change)?;
    let project_uuid = Uuid::parse_str(&target.id).map_err(|_| Problem::not_found())?;
    let (policy, end_user, templates, labels): ProjectTargetRow = sqlx::query_as(
        "SELECT budget_policy, end_user_policy, limit_templates, attribution_budgets \
         FROM olp.projects WHERE id = $1",
    )
    .bind(project_uuid)
    .fetch_one(&mut **tx)
    .await?;
    let project = Some(target.id.clone());
    match target.kind.as_str() {
        "project" => Ok(ResolvedTarget {
            owner: aggregate_budget_id("project", &target.id),
            project,
            policy: policy.map(|j| j.0),
        }),
        "attribution" => {
            let matched = labels
                .0
                .get(&target.label)
                .and_then(|values| values.get(&target.value))
                .cloned();
            Ok(ResolvedTarget {
                owner: attribution_budget_id(&target.id, &target.label, &target.value),
                project,
                policy: matched,
            })
        }
        _ => {
            let resolved = resolve_end_user_policy(&templates.0, end_user.as_ref().map(|j| &j.0))?;
            let policy = resolved
                .as_ref()
                .map(|p| costs(p.limits(&target.end_user_digest)));
            Ok(ResolvedTarget {
                owner: end_user_project_id(&target.id, &target.end_user_digest),
                project,
                policy,
            })
        }
    }
}

async fn budget_group_target(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    target: &BudgetTarget,
) -> Result<ResolvedTarget, AccessError> {
    let group_uuid = Uuid::parse_str(&target.id).map_err(|_| Problem::not_found())?;
    let (project, limits): (Option<String>, Json<AdmissionLimits>) = sqlx::query_as(
        "SELECT project_id::text, effective_limits FROM olp.budget_groups_with_limits WHERE id = $1",
    )
    .bind(group_uuid)
    .fetch_one(&mut **tx)
    .await?;
    principal.require_project(project.as_deref(), ProjectAccess::Change)?;
    Ok(ResolvedTarget {
        owner: target.id.clone(),
        project,
        policy: Some(costs(&limits.0)),
    })
}

async fn key_budget_target(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    target: &BudgetTarget,
) -> Result<ResolvedTarget, AccessError> {
    let key_uuid = Uuid::parse_str(&target.id).map_err(|_| Problem::not_found())?;
    let (project_id, raw_policy, templates): (Option<String>, Json<KeyPolicy>, Json<LimitTemplates>) =
        sqlx::query_as(
            "SELECT k.project_id::text, k.policy, COALESCE(p.limit_templates, '{}'::jsonb) \
             FROM olp.api_keys k LEFT JOIN olp.projects p ON p.id = k.project_id \
             WHERE k.id = $1 AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())",
        )
        .bind(key_uuid)
        .fetch_one(&mut **tx)
        .await?;
    principal.require_project(project_id.as_deref(), ProjectAccess::Change)?;
    let bound = bind_key_policy_templates(project_id.as_deref(), &raw_policy.0, &templates.0)?;
    match target.kind.as_str() {
        "api_key" => Ok(ResolvedTarget {
            owner: target.id.clone(),
            project: project_id,
            policy: Some(costs(&key_admission_limits(&bound))),
        }),
        "key_route" => Ok(ResolvedTarget {
            owner: key_route_budget_id(&target.id, &target.route),
            project: project_id,
            policy: bound.route_limits.get(&target.route).map(costs),
        }),
        _ => Ok(ResolvedTarget {
            owner: end_user_key_id(&target.id, &target.end_user_digest),
            project: project_id,
            policy: bound
                .end_user_policy
                .as_ref()
                .map(|p| costs(p.limits(&target.end_user_digest))),
        }),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_budget_targets() {
        let install = validate_budget_target(&BudgetTarget {
            kind: "installation".to_owned(),
            ..BudgetTarget::default()
        })
        .expect("installation target");
        assert_eq!(install.kind, "installation");
        assert_eq!(install.id, "");

        assert!(
            validate_budget_target(&BudgetTarget {
                kind: "installation".to_owned(),
                id: ids::new_uuid_v7(),
                ..BudgetTarget::default()
            })
            .is_err()
        );

        let key_id = ids::new_uuid_v7();
        let route_target = validate_budget_target(&BudgetTarget {
            kind: "key_route".to_owned(),
            id: key_id.to_uppercase(),
            route: "chat-prod".to_owned(),
            ..BudgetTarget::default()
        })
        .expect("key_route");
        assert_eq!(route_target.id, key_id);

        assert!(
            validate_budget_target(&BudgetTarget {
                kind: "api_key".to_owned(),
                id: key_id.clone(),
                route: "chat-prod".to_owned(),
                ..BudgetTarget::default()
            })
            .is_err()
        );

        let digest = "a".repeat(64);
        assert!(
            validate_budget_target(&BudgetTarget {
                kind: "project_end_user".to_owned(),
                id: key_id.clone(),
                end_user_digest: digest,
                ..BudgetTarget::default()
            })
            .is_ok()
        );

        assert!(
            validate_budget_target(&BudgetTarget {
                kind: "attribution".to_owned(),
                id: key_id,
                label: "team".to_owned(),
                value: "core".to_owned(),
                ..BudgetTarget::default()
            })
            .is_ok()
        );

        assert!(
            validate_budget_target(&BudgetTarget {
                kind: "guardrail".to_owned(),
                id: ids::new_uuid_v7(),
                ..BudgetTarget::default()
            })
            .is_err()
        );
    }

    #[test]
    fn binds_limit_templates_and_resolves_caps_by_window() {
        let templates = LimitTemplates::from([(
            "standard".to_owned(),
            AdmissionLimits {
                requests_per_minute: Some(60),
                daily_cost_limit: Some("25.00".to_owned()),
                weekly_cost_limit: Some("100.00".to_owned()),
                monthly_cost_limit: Some("300.00".to_owned()),
                cost_basis: "charge".to_owned(),
                ..AdmissionLimits::default()
            },
        )]);
        let digest = "b".repeat(64);
        let key_policy = KeyPolicy {
            limit_template: Some("standard".to_owned()),
            requests_per_minute: Some(120),
            daily_cost_limit: Some("10.00".to_owned()),
            monthly_cost_limit: Some("500.00".to_owned()),
            end_user_policy: Some(EndUserPolicy {
                limit_template: Some("standard".to_owned()),
                defaults: AdmissionLimits {
                    daily_cost_limit: Some("40.00".to_owned()),
                    ..AdmissionLimits::default()
                },
                overrides: BTreeMap::from([(
                    digest.clone(),
                    AdmissionLimits {
                        daily_cost_limit: Some("5.00".to_owned()),
                        ..AdmissionLimits::default()
                    },
                )]),
                blocked: Vec::new(),
            }),
            ..KeyPolicy::default()
        };
        let project_id = ids::new_uuid_v7();
        let bound =
            bind_key_policy_templates(Some(&project_id), &key_policy, &templates).expect("bind");
        assert_eq!(bound.requests_per_minute, Some(60));
        assert_eq!(bound.daily_cost_limit.as_deref(), Some("10.00"));
        assert_eq!(bound.weekly_cost_limit.as_deref(), Some("100.00"));
        assert_eq!(bound.monthly_cost_limit.as_deref(), Some("300.00"));
        assert_eq!(bound.cost_basis, "charge");

        let eu = bound.end_user_policy.as_ref().expect("end_user_policy");
        assert_eq!(eu.defaults.daily_cost_limit.as_deref(), Some("25.00"));
        assert_eq!(eu.limits(&digest).daily_cost_limit.as_deref(), Some("5.00"));

        let bp = costs(&key_admission_limits(&bound));
        assert_eq!(cap_for_window(Some(&bp), "day"), Some("10.00"));
        assert_eq!(cap_for_window(Some(&bp), "week"), Some("100.00"));
        assert_eq!(cap_for_window(Some(&bp), "month"), Some("300.00"));
        assert_eq!(cap_for_window(Some(&bp), "other"), None);
        assert_eq!(cap_for_window(None, "day"), None);

        assert!(bind_key_policy_templates(None, &key_policy, &templates).is_err());
        let missing = KeyPolicy {
            limit_template: Some("missing".to_owned()),
            ..KeyPolicy::default()
        };
        assert!(bind_key_policy_templates(Some(&project_id), &missing, &templates).is_err());
    }
}
