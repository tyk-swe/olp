use std::collections::{BTreeSet, HashMap, HashSet};
use std::time::Instant;

use chrono::{DateTime, Utc};
use olp_domain::attribution;
use olp_domain::authority::{
    AdmissionLimits, AttributionBudgets, Authority, BudgetPolicy, EndUserPolicy, KeyPolicy,
    LimitTemplates, RouteGroups,
};
use sqlx::{Postgres, Row, Transaction};
use uuid::Uuid;

use crate::authority::{AuthorityState, KeyRecord, WorkloadIssuer, WorkloadIssuerConfig};
use crate::authority_resources::{
    load_agent_resource_authority, load_key_overlaps, load_mcp_tool_authority,
};
use crate::credentials::read_ineligible;
use crate::error::RuntimeError;

#[allow(
    clippy::too_many_arguments,
    reason = "loads full authority snapshot in one repeatable-read transaction"
)]
pub async fn load_authority_state(
    tx: &mut Transaction<'_, Postgres>,
    installation: &str,
    region: &str,
    id: String,
    sequence: i64,
    read_at_monotonic: Instant,
    read_at_utc: DateTime<Utc>,
) -> Result<AuthorityState, RuntimeError> {
    let mut state = AuthorityState {
        loaded: true,
        read_at_monotonic,
        read_at_utc: Some(read_at_utc),
        id,
        sequence,
        ..AuthorityState::default()
    };
    load_authority_budgets(tx, &mut state).await?;
    load_authority_keys(tx, installation, region, &mut state).await?;
    load_workload_issuers(tx, installation, region, &mut state).await?;
    bind_route_groups_and_templates(tx, &mut state).await?;
    for record in state.keys.values() {
        if record.authority.workload_issuer_id.is_some() {
            state.workload_principals.insert(
                record.authority.workload_digest.clone(),
                record.authority.clone(),
            );
        }
    }
    load_key_overlaps(tx, &mut state).await?;
    state.ineligible = read_ineligible(&mut **tx, None).await?;
    for record in state.keys.values() {
        state
            .agent_principals
            .insert(record.authority.id.clone(), record.authority.clone());
    }
    state.agent_resources = load_agent_resource_authority(tx).await?;
    state.mcp_tools = load_mcp_tool_authority(tx).await?;
    Ok(state)
}

async fn load_authority_budgets(
    tx: &mut Transaction<'_, Postgres>,
    state: &mut AuthorityState,
) -> Result<(), RuntimeError> {
    let inst_raw: Option<String> =
        sqlx::query_scalar("SELECT budget_policy::text FROM olp.installation WHERE singleton")
            .fetch_one(&mut **tx)
            .await?;
    state.installation_budget = inst_raw.map(|s| serde_json::from_str(&s)).transpose()?;

    let inc_rows = sqlx::query(
        "SELECT owner_kind, owner_id::text AS owner_id, period_key, amount::text AS amount \
         FROM olp.budget_increases",
    )
    .fetch_all(&mut **tx)
    .await?;
    for row in inc_rows {
        let kind: String = row.try_get("owner_kind")?;
        let owner_id: String = row.try_get("owner_id")?;
        let period: String = row.try_get("period_key")?;
        let amount: String = row.try_get("amount")?;
        state
            .budget_increases
            .insert(format!("{kind}:{owner_id}:{period}"), amount);
    }

    let proj_rows = sqlx::query(
        "SELECT p.id::text AS id, p.budget_policy::text AS p_budget, \
                p.attribution_budgets::text AS attr_budgets, \
                p.organization_id::text AS org_id, o.budget_policy::text AS o_budget \
         FROM olp.projects p LEFT JOIN olp.organizations o ON o.id = p.organization_id \
         WHERE p.organization_id IS NOT NULL OR p.budget_policy IS NOT NULL OR p.attribution_budgets <> '{}'::jsonb",
    )
    .fetch_all(&mut **tx)
    .await?;
    for row in proj_rows {
        let project: String = row.try_get("id")?;
        let p_budget: Option<BudgetPolicy> = row
            .try_get::<Option<String>, _>("p_budget")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?;
        let attr: AttributionBudgets = row
            .try_get::<Option<String>, _>("attr_budgets")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?
            .unwrap_or_default();
        let org_id: Option<String> = row.try_get("org_id")?;
        let o_budget: Option<BudgetPolicy> = row
            .try_get::<Option<String>, _>("o_budget")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?;
        if let Some(org) = org_id {
            state
                .project_organizations
                .insert(project.clone(), org.clone());
            state.organization_budgets.insert(org, o_budget);
        }
        state.project_budgets.insert(project.clone(), p_budget);
        state.project_attribution_budgets.insert(project, attr);
    }
    Ok(())
}

async fn load_authority_keys(
    tx: &mut Transaction<'_, Postgres>,
    installation: &str,
    region: &str,
    state: &mut AuthorityState,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT k.id::text AS id, k.lookup_id, k.created_by::text AS issuer, \
                k.project_id::text AS project_id, k.digest, k.policy::text AS policy, \
                k.expires_at, k.revoked_at, k.budget_group_id::text AS bg_id, \
                g.daily_cost_limit::text AS bg_daily, g.monthly_cost_limit::text AS bg_monthly, \
                g.weekly_cost_limit::text AS bg_weekly, p.end_user_policy::text AS eu_policy, \
                COALESCE(p.attribution_policy::text, '{}') AS attr_policy, \
                COALESCE(k.limit_lookup_id, k.lookup_id) AS limit_lookup_id, \
                g.limit_template AS bg_template, g.requests_per_minute AS bg_rpm, \
                g.tokens_per_minute AS bg_tpm, g.max_concurrency AS bg_conc, \
                COALESCE(g.cost_basis, 'cost') AS bg_basis, \
                k.workload_issuer_id::text AS wl_issuer, \
                COALESCE(k.workload_digest, '') AS wl_digest, \
                COALESCE(k.workload_mapping, '') AS wl_mapping, k.paused_at \
         FROM olp.api_keys k \
         LEFT JOIN olp.budget_groups g ON g.id = k.budget_group_id \
         LEFT JOIN olp.projects p ON p.id = k.project_id",
    )
    .fetch_all(&mut **tx)
    .await?;

    for row in rows {
        let policy_raw: String = row.try_get("policy")?;
        let policy: KeyPolicy = serde_json::from_str::<KeyPolicy>(&policy_raw)?.in_region(region);
        let project_id: Option<String> = row.try_get("project_id")?;
        let eu_policy: Option<EndUserPolicy> = row
            .try_get::<Option<String>, _>("eu_policy")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?;
        let attr_raw: String = row.try_get("attr_policy")?;
        let attr_policy: attribution::Policy = serde_json::from_str(&attr_raw)?;

        let mut auth = Authority {
            id: row.try_get("id")?,
            issuer: row.try_get("issuer")?,
            lookup_id: row.try_get("lookup_id")?,
            limit_lookup_id: row.try_get("limit_lookup_id")?,
            installation_id: installation.to_owned(),
            project_id: project_id.clone(),
            policy,
            expires_at: row.try_get("expires_at")?,
            revoked_at: row.try_get("revoked_at")?,
            paused_at: row.try_get("paused_at")?,
            snapshot_id: state.id.clone(),
            workload_issuer_id: row.try_get("wl_issuer")?,
            workload_digest: row.try_get("wl_digest")?,
            workload_mapping: row.try_get("wl_mapping")?,
            budget_increases: state.budget_increases.clone(),
            installation_budget: state.installation_budget.clone(),
            project_attribution_policy: attr_policy,
            project_end_user_policy: eu_policy,
            budget_group_id: row.try_get("bg_id")?,
            budget_group_template: row.try_get("bg_template")?,
            budget_group_rpm: row.try_get("bg_rpm")?,
            budget_group_tpm: row.try_get("bg_tpm")?,
            budget_group_concurrency: row.try_get("bg_conc")?,
            budget_group_cost_basis: row.try_get("bg_basis")?,
            budget_group_daily_cost_limit: row.try_get("bg_daily")?,
            budget_group_weekly_cost_limit: row.try_get("bg_weekly")?,
            budget_group_monthly_cost_limit: row.try_get("bg_monthly")?,
            ..Authority::default()
        };
        if let Some(pid) = &project_id {
            if let Some(org) = state.project_organizations.get(pid) {
                auth.organization_id = Some(org.clone());
                auth.organization_budget = state.organization_budgets.get(org).cloned().flatten();
            }
            auth.project_budget = state.project_budgets.get(pid).cloned().flatten();
            auth.project_attribution_budgets = state
                .project_attribution_budgets
                .get(pid)
                .cloned()
                .unwrap_or_default();
        }
        let lookup = auth.lookup_id.clone();
        let digest: Vec<u8> = row.try_get("digest")?;
        state.keys.insert(
            lookup,
            KeyRecord {
                expires_at: None,
                authority: auth,
                digest,
            },
        );
    }
    Ok(())
}

async fn load_workload_issuers(
    tx: &mut Transaction<'_, Postgres>,
    installation: &str,
    region: &str,
    state: &mut AuthorityState,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT id::text AS id, created_by::text AS creator, document::text AS doc, etag::text AS etag \
         FROM olp.workload_issuers",
    )
    .fetch_all(&mut **tx)
    .await?;
    for row in rows {
        let doc_raw: String = row.try_get("doc")?;
        let config: WorkloadIssuerConfig = serde_json::from_str(&doc_raw)?;
        let issuer_id: String = row.try_get("id")?;
        let creator: String = row.try_get("creator")?;
        let revision: String = row.try_get("etag")?;
        let mut bindings = HashMap::new();
        if config.enabled {
            for mapping in &config.mappings {
                let mut auth = Authority {
                    issuer: creator.clone(),
                    project_id: Some(mapping.project_id.clone()),
                    installation_id: installation.to_owned(),
                    installation_budget: state.installation_budget.clone(),
                    project_budget: state
                        .project_budgets
                        .get(&mapping.project_id)
                        .cloned()
                        .flatten(),
                    project_attribution_budgets: state
                        .project_attribution_budgets
                        .get(&mapping.project_id)
                        .cloned()
                        .unwrap_or_default(),
                    budget_increases: state.budget_increases.clone(),
                    agent_principal: mapping.agent_principal,
                    policy: KeyPolicy {
                        scopes: mapping.scopes.clone(),
                        allowed_routes: mapping.allowed_routes.clone(),
                        allowed_route_groups: mapping.allowed_route_groups.clone(),
                        allowed_toolsets: mapping.allowed_toolsets.clone(),
                        allowed_agents: mapping.allowed_agents.clone(),
                        limit_template: mapping.limit_template.clone(),
                        ..KeyPolicy::default()
                    }
                    .in_region(region),
                    ..Authority::default()
                };
                if let Some(org) = state.project_organizations.get(&mapping.project_id) {
                    auth.organization_id = Some(org.clone());
                    auth.organization_budget =
                        state.organization_budgets.get(org).cloned().flatten();
                }
                bindings.insert(mapping.name.clone(), auth);
            }
        }
        state.workload_issuers.insert(
            config.issuer.clone(),
            WorkloadIssuer {
                id: issuer_id,
                creator,
                revision,
                config,
                bindings,
            },
        );
    }
    Ok(())
}

async fn bind_route_groups_and_templates(
    tx: &mut Transaction<'_, Postgres>,
    state: &mut AuthorityState,
) -> Result<(), RuntimeError> {
    let mut project_ids = Vec::new();
    let mut needed = HashSet::new();
    for record in state.keys.values() {
        let auth = &record.authority;
        if auth.workload_issuer_id.is_some() {
            continue;
        }
        let uses = !auth.policy.allowed_route_groups.is_empty()
            || auth.policy.limit_template.is_some()
            || auth.budget_group_template.is_some();
        if let Some(pid) = &auth.project_id
            && uses
            && needed.insert(pid.clone())
            && let Ok(parsed) = Uuid::parse_str(pid)
        {
            project_ids.push(parsed);
        }
    }
    if project_ids.is_empty() {
        return Ok(());
    }
    let rows = sqlx::query(
        "SELECT id::text AS id, COALESCE(route_groups::text, '{}') AS groups, \
                COALESCE(limit_templates::text, '{}') AS templates \
         FROM olp.projects WHERE id = ANY($1::uuid[])",
    )
    .bind(&project_ids)
    .fetch_all(&mut **tx)
    .await?;

    let mut groups_by_project: HashMap<String, RouteGroups> = HashMap::new();
    let mut templates_by_project: HashMap<String, LimitTemplates> = HashMap::new();
    for row in rows {
        let id: String = row.try_get("id")?;
        let groups_raw: String = row.try_get("groups")?;
        let templates_raw: String = row.try_get("templates")?;
        groups_by_project.insert(id.clone(), serde_json::from_str(&groups_raw)?);
        templates_by_project.insert(id, serde_json::from_str(&templates_raw)?);
    }

    for record in state.keys.values_mut() {
        let auth = &mut record.authority;
        if auth.workload_issuer_id.is_some() {
            continue;
        }
        let Some(pid) = auth.project_id.clone() else {
            continue;
        };
        if let Some(groups) = groups_by_project.get(&pid) {
            bind_route_groups(auth, groups)?;
        }
        if auth.revoked_at.is_some() {
            continue;
        }
        if let Some(templates) = templates_by_project.get(&pid) {
            bind_limit_templates(auth, templates)?;
        }
    }
    Ok(())
}

pub fn bind_route_groups(auth: &mut Authority, groups: &RouteGroups) -> Result<(), RuntimeError> {
    let mut resolved = BTreeSet::new();
    for group_name in &auth.policy.allowed_route_groups {
        let routes = groups
            .get(group_name)
            .ok_or_else(|| RuntimeError::invalid(format!("unknown route group {group_name:?}")))?;
        for slug in routes {
            resolved.insert(slug.clone());
        }
    }
    auth.allowed_group_routes = resolved;
    Ok(())
}

pub fn bind_limit_templates(
    auth: &mut Authority,
    templates: &LimitTemplates,
) -> Result<(), RuntimeError> {
    if let Some(name) = auth.policy.limit_template.clone() {
        let tpl = templates
            .get(&name)
            .ok_or_else(|| RuntimeError::invalid(format!("unknown limit template {name:?}")))?;
        apply_template_defaults(&mut auth.policy, tpl);
    }
    if let Some(name) = auth.budget_group_template.clone() {
        let tpl = templates.get(&name).ok_or_else(|| {
            RuntimeError::invalid(format!("unknown budget group limit template {name:?}"))
        })?;
        if auth.budget_group_rpm.is_none() {
            auth.budget_group_rpm = tpl.requests_per_minute;
        }
        if auth.budget_group_tpm.is_none() {
            auth.budget_group_tpm = tpl.tokens_per_minute;
        }
        if auth.budget_group_concurrency.is_none() {
            auth.budget_group_concurrency = tpl.max_concurrency;
        }
        if auth.budget_group_daily_cost_limit.is_none() {
            auth.budget_group_daily_cost_limit
                .clone_from(&tpl.daily_cost_limit);
        }
        if auth.budget_group_weekly_cost_limit.is_none() {
            auth.budget_group_weekly_cost_limit
                .clone_from(&tpl.weekly_cost_limit);
        }
        if auth.budget_group_monthly_cost_limit.is_none() {
            auth.budget_group_monthly_cost_limit
                .clone_from(&tpl.monthly_cost_limit);
        }
    }
    Ok(())
}

fn apply_template_defaults(policy: &mut KeyPolicy, tpl: &AdmissionLimits) {
    if policy.requests_per_minute.is_none() {
        policy.requests_per_minute = tpl.requests_per_minute;
    }
    if policy.tokens_per_minute.is_none() {
        policy.tokens_per_minute = tpl.tokens_per_minute;
    }
    if policy.max_concurrency.is_none() {
        policy.max_concurrency = tpl.max_concurrency;
    }
    if policy.daily_cost_limit.is_none() {
        policy.daily_cost_limit.clone_from(&tpl.daily_cost_limit);
    }
    if policy.weekly_cost_limit.is_none() {
        policy.weekly_cost_limit.clone_from(&tpl.weekly_cost_limit);
    }
    if policy.monthly_cost_limit.is_none() {
        policy
            .monthly_cost_limit
            .clone_from(&tpl.monthly_cost_limit);
    }
}
