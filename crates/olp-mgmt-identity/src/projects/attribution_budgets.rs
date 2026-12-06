use std::collections::BTreeMap;
use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match, unlocked,
};
use olp_domain::attribution;
use olp_domain::authority::{AttributionBudgets, BudgetPolicy};
use olp_domain::problem::Problem;
use olp_limits::ledger::{attribution_budgets_sql, ensure_attribution_budget};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use sqlx::{AssertSqlSafe, PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::state::IdentityState;

use super::policies::{Policies, read_policies, write_policies};
use super::validation::{StrictBudgetPolicy, map_limits_err};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PutAttributionBudgetsInput {
    #[serde(default)]
    pub budgets: Option<BTreeMap<String, BTreeMap<String, StrictBudgetPolicy>>>,
}

#[derive(Debug, Serialize)]
pub(crate) struct AttributionBudgetsReply {
    pub budgets: Value,
    pub usage: Value,
    pub etag: String,
}

pub fn normalize_attribution_budgets(
    budgets: &AttributionBudgets,
) -> Result<AttributionBudgets, Problem> {
    let normalized: AttributionBudgets = budgets
        .iter()
        .map(|(key, values)| {
            if !attribution::valid_key(key) || values.is_empty() {
                return Err(Problem::invalid(
                    "budgets",
                    "Use valid label keys with at least one budgeted value.",
                ));
            }
            let norm_values: BTreeMap<String, BudgetPolicy> = values
                .iter()
                .map(|(value, policy)| {
                    if !attribution::valid_value(value) || !policy.is_limited() {
                        return Err(Problem::invalid(
                            "budgets",
                            "Use machine-token values with at least one positive cost cap.",
                        ));
                    }
                    Ok((value.clone(), policy.normalized()?))
                })
                .collect::<Result<_, _>>()?;
            Ok((key.clone(), norm_values))
        })
        .collect::<Result<_, _>>()?;
    let pair_count: usize = normalized.values().map(BTreeMap::len).sum();
    if pair_count > 64 {
        return Err(Problem::invalid(
            "budgets",
            "Configure at most 64 label/value budgets per project.",
        ));
    }
    Ok(normalized)
}

pub async fn ensure_attribution_budget_accounts(
    tx: &mut Transaction<'_, Postgres>,
    project_id: &str,
    budgets: &AttributionBudgets,
) -> Result<(), AccessError> {
    for (key, values) in budgets {
        for value in values.keys() {
            ensure_attribution_budget(tx, project_id, key, value)
                .await
                .map_err(map_limits_err)?;
        }
    }
    Ok(())
}

async fn read_attribution_budgets<'e, E>(
    executor: E,
    project_id: Uuid,
) -> Result<Reply<AttributionBudgetsReply>, AccessError>
where
    E: PgExecutor<'e>,
{
    let query = format!(
        "SELECT attribution_budgets, etag::text, {} FROM olp.projects p WHERE id = $1",
        attribution_budgets_sql("p")
    );
    let (budgets, etag, usage): (Value, String, Value) = sqlx::query_as(AssertSqlSafe(query))
        .bind(project_id)
        .fetch_one(executor)
        .await?;
    Ok(Reply::detail(
        AttributionBudgetsReply {
            budgets,
            usage,
            etag: etag.clone(),
        },
        etag,
    ))
}

pub(crate) async fn get_project_attribution_budgets(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
) -> Result<Reply<AttributionBudgetsReply>, AccessError> {
    let id_str = project_id.to_string();
    principal.require_project(Some(&id_str), ProjectAccess::View)?;
    read_attribution_budgets(state.access().pool(), project_id).await
}

pub(crate) async fn put_project_attribution_budgets(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    input: PutAttributionBudgetsInput,
) -> Result<RawReply, AccessError> {
    let Some(raw_budgets) = input.budgets else {
        return Err(Problem::invalid(
            "budgets",
            "Supply a budget map; an empty object clears caps without resetting spend.",
        )
        .into());
    };
    let converted: AttributionBudgets = raw_budgets
        .into_iter()
        .map(|(k, values)| {
            let mapped = values
                .into_iter()
                .map(|(v, policy)| (v, BudgetPolicy::from(policy)))
                .collect();
            (k, mapped)
        })
        .collect();
    let normalized = normalize_attribution_budgets(&converted)?;
    let id_str = project_id.to_string();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                principal.require_project(Some(&id_str), ProjectAccess::Change)?;
                let (current, etag) = read_policies(tx, &id_str).await?;
                check_if_match(&headers, &etag)?;
                let _ = write_policies(
                    tx,
                    &id_str,
                    &Policies {
                        attribution_budgets: normalized,
                        ..current
                    },
                )
                .await?;
                advance_authority(tx).await?;
                let reply = read_attribution_budgets(&mut **tx, project_id).await?;
                Ok((
                    reply,
                    AuditEvent::success("project.attribution_budgets.update", "project", &id_str),
                ))
            })
        })
        .await
}
