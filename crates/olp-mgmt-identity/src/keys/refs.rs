use olp_access::AccessError;
use olp_domain::authority::{KeyPolicy, RouteGroups, RouteLimits};
use olp_domain::problem::Problem;
use olp_limits::ledger::ensure_key_route_budget;
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use super::policy::StoredKeyPolicy;
use crate::projects::{check_limit_templates, validate_route_references};

pub fn added_key_agent_resources(policy: &KeyPolicy, previous: &KeyPolicy) -> KeyPolicy {
    let mut next = policy.clone();
    next.allowed_toolsets
        .retain(|id| !previous.allowed_toolsets.iter().any(|prev| prev == id));
    next.allowed_agents
        .retain(|id| !previous.allowed_agents.iter().any(|prev| prev == id));
    next
}

pub async fn check_key_agent_resources(
    tx: &mut Transaction<'_, Postgres>,
    policy: &KeyPolicy,
    project: Option<&str>,
) -> Result<(), AccessError> {
    for (field, ids_list, kind) in [
        ("allowed_toolsets", &policy.allowed_toolsets, "toolset"),
        ("allowed_agents", &policy.allowed_agents, "agent"),
    ] {
        if ids_list.is_empty() {
            continue;
        }
        let Some(project_id) = project else {
            return Err(
                Problem::invalid(field, "Consumer resources require an owning project.").into(),
            );
        };
        let project_uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
        let uuids: Vec<Uuid> = ids_list
            .iter()
            .map(|raw| Uuid::parse_str(raw))
            .collect::<Result<Vec<_>, _>>()
            .map_err(|_| Problem::invalid(field, "Use unique canonical resource UUIDs."))?;
        let count: i64 = sqlx::query_scalar(
            "SELECT count(*) FROM olp.agent_publications \
             WHERE id = ANY($1::uuid[]) AND project_id = $2 AND kind = $3 \
               AND NOT retired AND latest_revision_id IS NOT NULL",
        )
        .bind(&uuids)
        .bind(project_uuid)
        .bind(kind)
        .fetch_one(&mut **tx)
        .await?;
        let expected = i64::try_from(ids_list.len()).unwrap_or(i64::MAX);
        if count != expected {
            return Err(Problem::invalid(
                field,
                "Choose published resources in this key's project.",
            )
            .into());
        }
    }
    Ok(())
}

pub async fn check_route_group_names<'e, E>(
    executor: E,
    names: &[String],
    project_id: Option<&str>,
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    if names.is_empty() {
        return Ok(());
    }
    let Some(project_id) = project_id else {
        return Err(Problem::invalid(
            "allowed_route_groups",
            "Route groups require a project-scoped key.",
        )
        .into());
    };
    let uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
    let groups: Json<RouteGroups> =
        sqlx::query_scalar("SELECT route_groups FROM olp.projects WHERE id = $1")
            .bind(uuid)
            .fetch_one(executor)
            .await?;
    for name in names {
        if !groups.0.contains_key(name) {
            return Err(Problem::invalid(
                "allowed_route_groups",
                "Every referenced group must exist in the key's project.",
            )
            .into());
        }
    }
    Ok(())
}

pub async fn check_budget_group<'e, E>(
    executor: E,
    group_id: Option<&str>,
    project_id: Option<&str>,
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    let Some(group_id) = group_id else {
        return Ok(());
    };
    let group_uuid = Uuid::parse_str(group_id).map_err(|_| Problem::not_found())?;
    let group_project: Option<String> = sqlx::query_scalar(
        "SELECT project_id::text FROM olp.budget_groups WHERE id = $1 AND retired_at IS NULL",
    )
    .bind(group_uuid)
    .fetch_one(executor)
    .await?;
    if group_project.as_deref() != project_id {
        return Err(Problem::invalid(
            "budget_group_id",
            "Budget group must belong to the key's project.",
        )
        .into());
    }
    Ok(())
}

pub async fn check_key_references(
    tx: &mut Transaction<'_, Postgres>,
    policy: &StoredKeyPolicy,
    agent_resources: &KeyPolicy,
    project: Option<&str>,
) -> Result<(), AccessError> {
    let end_user_tpl = policy
        .end_user_policy
        .as_ref()
        .and_then(|p| p.limit_template.as_deref());
    check_limit_templates(
        &mut **tx,
        project,
        &[policy.limit_template.as_deref(), end_user_tpl],
    )
    .await?;
    check_route_group_names(&mut **tx, &policy.allowed_route_groups, project).await?;
    check_key_agent_resources(tx, agent_resources, project).await?;
    let routes = policy.allowed_routes.as_deref().unwrap_or(&[]);
    validate_route_references(&mut **tx, routes, project).await
}

pub async fn ensure_route_budget_accounts(
    tx: &mut Transaction<'_, Postgres>,
    key_id: &str,
    policies: &RouteLimits,
) -> Result<(), AccessError> {
    for (route, policy) in policies {
        if policy.is_cost_budgeted() {
            ensure_key_route_budget(&mut *tx, key_id, route)
                .await
                .map_err(|_| AccessError::Unexpected("route_budget_account_failed"))?;
        }
    }
    Ok(())
}
