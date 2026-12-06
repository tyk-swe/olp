use olp_access::{AccessError, Operation, Principal};
use olp_domain::attribution;
use olp_domain::authority::{
    AdmissionLimits, AttributionBudgets, BudgetPolicy, EndUserPolicy, LimitTemplates, RouteGroups,
};
use olp_domain::problem::Problem;
use olp_limits::ledger::ensure_aggregate_budget;
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use super::attribution_budgets::ensure_attribution_budget_accounts;
use super::validation::map_limits_err;

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Policies {
    pub end_user: Option<EndUserPolicy>,
    pub attribution: Option<attribution::Policy>,
    pub route_groups: RouteGroups,
    pub budget: Option<BudgetPolicy>,
    pub templates: LimitTemplates,
    pub attribution_budgets: AttributionBudgets,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PolicyImport {
    pub project_id: String,
    pub end_user_defaults: Option<AdmissionLimits>,
    pub end_user_template: Option<String>,
    pub attribution: Option<attribution::Policy>,
    pub route_groups: RouteGroups,
    pub budget: Option<BudgetPolicy>,
    pub templates: Option<LimitTemplates>,
    pub attribution_budgets: AttributionBudgets,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProjectPolicies {
    pub id: String,
    pub name: String,
    pub organization: Option<String>,
    pub policies: Policies,
}

type PoliciesLockRow = (
    Option<Json<EndUserPolicy>>,
    Option<Json<attribution::Policy>>,
    Json<RouteGroups>,
    Option<Json<BudgetPolicy>>,
    Json<LimitTemplates>,
    Json<AttributionBudgets>,
    String,
);

type ProjectPoliciesRow = (
    String,
    String,
    Option<String>,
    Option<Json<EndUserPolicy>>,
    Option<Json<attribution::Policy>>,
    Json<RouteGroups>,
    Option<Json<BudgetPolicy>>,
    Json<LimitTemplates>,
    Json<AttributionBudgets>,
);

const READ_POLICIES_SQL: &str = "\
SELECT end_user_policy, attribution_policy, route_groups, budget_policy, \
       limit_templates, attribution_budgets, etag::text \
FROM olp.projects WHERE id = $1 FOR UPDATE";

const WRITE_POLICIES_SQL: &str = "\
UPDATE olp.projects \
SET end_user_policy = NULLIF($2::jsonb, 'null'::jsonb), \
    etag = $3, \
    updated_at = now(), \
    attribution_policy = NULLIF($4::jsonb, 'null'::jsonb), \
    route_groups = $5::jsonb, \
    budget_policy = NULLIF($6::jsonb, 'null'::jsonb), \
    limit_templates = $7::jsonb, \
    attribution_budgets = $8::jsonb \
WHERE id = $1";

const READ_PROJECT_POLICIES_SQL: &str = "\
SELECT id::text, name, \
       (SELECT name FROM olp.organizations WHERE id = organization_id), \
       end_user_policy, attribution_policy, route_groups, budget_policy, \
       limit_templates, attribution_budgets \
FROM olp.projects";

pub async fn read_policies(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
) -> Result<(Policies, String), AccessError> {
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let row: PoliciesLockRow = sqlx::query_as(READ_POLICIES_SQL)
        .bind(uuid)
        .fetch_one(&mut **tx)
        .await?;
    let policies = Policies {
        end_user: row.0.map(|j| j.0),
        attribution: row.1.map(|j| j.0),
        route_groups: row.2.0,
        budget: row.3.map(|j| j.0),
        templates: row.4.0,
        attribution_budgets: row.5.0,
    };
    Ok((policies, row.6))
}

pub async fn write_policies(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    desired: &Policies,
) -> Result<String, AccessError> {
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    if desired
        .budget
        .as_ref()
        .is_some_and(BudgetPolicy::is_limited)
    {
        ensure_aggregate_budget(tx, "project", id)
            .await
            .map_err(map_limits_err)?;
    }
    ensure_attribution_budget_accounts(tx, id, &desired.attribution_budgets).await?;
    let etag = Uuid::now_v7();
    sqlx::query(WRITE_POLICIES_SQL)
        .bind(uuid)
        .bind(Json(&desired.end_user))
        .bind(etag)
        .bind(Json(&desired.attribution))
        .bind(Json(&desired.route_groups))
        .bind(Json(&desired.budget))
        .bind(Json(&desired.templates))
        .bind(Json(&desired.attribution_budgets))
        .execute(&mut **tx)
        .await?;
    Ok(etag.to_string())
}

pub fn imported_end_user_policy(
    existing: Option<&EndUserPolicy>,
    defaults: Option<&AdmissionLimits>,
    template: Option<&str>,
) -> Option<EndUserPolicy> {
    let has_existing_members =
        existing.is_some_and(|e| !e.overrides.is_empty() || !e.blocked.is_empty());
    if defaults.is_none() && template.is_none() && !has_existing_members {
        return None;
    }
    let values = defaults.cloned().unwrap_or_default();
    let limit_template = template.map(str::to_owned);
    match existing {
        None => Some(EndUserPolicy {
            limit_template,
            defaults: values,
            ..EndUserPolicy::default()
        }),
        Some(prev) => Some(EndUserPolicy {
            limit_template,
            defaults: values,
            overrides: prev.overrides.clone(),
            blocked: prev.blocked.clone(),
        }),
    }
}

impl PolicyImport {
    pub fn into_policies(&self, current: &Policies) -> Policies {
        let templates = self
            .templates
            .clone()
            .unwrap_or_else(|| current.templates.clone());
        Policies {
            end_user: imported_end_user_policy(
                current.end_user.as_ref(),
                self.end_user_defaults.as_ref(),
                self.end_user_template.as_deref(),
            ),
            attribution: self.attribution.clone(),
            route_groups: self.route_groups.clone(),
            budget: self.budget.clone(),
            templates,
            attribution_budgets: self.attribution_budgets.clone(),
        }
    }

    pub fn changes(&self, current: &Policies) -> bool {
        !policies_equal(current, &self.into_policies(current))
    }
}

pub fn policies_equal(current: &Policies, desired: &Policies) -> bool {
    current.attribution_budgets == desired.attribution_budgets
        && current.templates == desired.templates
        && current.end_user == desired.end_user
        && current.attribution == desired.attribution
        && route_groups_equal(&current.route_groups, &desired.route_groups)
        && current.budget == desired.budget
}

fn route_groups_equal(left: &RouteGroups, right: &RouteGroups) -> bool {
    if left.len() != right.len() {
        return false;
    }
    left.iter().all(|(k, a)| {
        right
            .get(k)
            .is_some_and(|b| a.len() == b.len() && a.iter().all(|slug| b.contains(slug)))
    })
}

pub async fn apply_policies(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    changes: &[PolicyImport],
) -> Result<bool, AccessError> {
    let mut any_changed = false;
    for change in changes {
        let (current, _) = read_policies(tx, &change.project_id).await?;
        let desired = change.into_policies(&current);
        if policies_equal(&current, &desired) {
            continue;
        }
        principal.authorize(Operation::Keys)?;
        let _ = write_policies(tx, &change.project_id, &desired).await?;
        any_changed = true;
    }
    Ok(any_changed)
}

pub async fn read_project_policies<'e, E>(executor: E) -> Result<Vec<ProjectPolicies>, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<ProjectPoliciesRow> = sqlx::query_as(READ_PROJECT_POLICIES_SQL)
        .fetch_all(executor)
        .await?;
    Ok(rows
        .into_iter()
        .map(|row| ProjectPolicies {
            id: row.0,
            name: row.1,
            organization: row.2,
            policies: Policies {
                end_user: row.3.map(|j| j.0),
                attribution: row.4.map(|j| j.0),
                route_groups: row.5.0,
                budget: row.6.map(|j| j.0),
                templates: row.7.0,
                attribution_budgets: row.8.0,
            },
        })
        .collect())
}
