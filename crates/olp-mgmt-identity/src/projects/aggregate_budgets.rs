use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, Principal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match,
};
use olp_domain::authority::BudgetPolicy;
use olp_domain::problem::Problem;
use olp_limits::ledger::{
    ensure_aggregate_budget, installation_budget_sql, organization_budget_sql, project_budget_sql,
};
use serde::Serialize;
use serde_json::Value;
use sqlx::types::Json;
use sqlx::{AssertSqlSafe, Postgres, Transaction};
use uuid::Uuid;

use crate::settings::set_installation_budget;
use crate::state::IdentityState;

use super::policies::{Policies, read_policies, write_policies};
use super::validation::{RawPolicyBody, StrictBudgetPolicy, decode_policy_patch, map_limits_err};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum BudgetScope {
    Installation,
    Organization(Uuid),
    Project(Uuid),
}

#[derive(Debug, Clone)]
struct BudgetTarget {
    id: Uuid,
    id_str: String,
    table: &'static str,
    etag_column: &'static str,
    level: &'static str,
}

#[derive(Debug, Serialize)]
pub(crate) struct BudgetReadReply {
    pub policy: Value,
    pub etag: String,
    pub usage: Value,
}

#[derive(Debug, Serialize)]
pub(crate) struct BudgetWriteReply {
    pub policy: Option<BudgetPolicy>,
    pub etag: String,
    pub usage: Value,
}

pub fn normalize_budget_policy(
    policy: Option<&BudgetPolicy>,
) -> Result<Option<BudgetPolicy>, Problem> {
    let Some(policy) = policy else {
        return Ok(None);
    };
    let normalized = policy.normalized()?;
    if !normalized.is_limited() {
        return Ok(None);
    }
    Ok(Some(normalized))
}

pub async fn set_organization_budget(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    policy: Option<&BudgetPolicy>,
) -> Result<String, AccessError> {
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    if policy.is_some_and(BudgetPolicy::is_limited) {
        ensure_aggregate_budget(tx, "organization", id)
            .await
            .map_err(map_limits_err)?;
    }
    let etag = Uuid::now_v7();
    sqlx::query(
        "UPDATE olp.organizations \
         SET budget_policy = NULLIF($2::jsonb, 'null'::jsonb), etag = $3, updated_at = now() \
         WHERE id = $1",
    )
    .bind(uuid)
    .bind(Json(policy))
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    Ok(etag.to_string())
}

fn aggregate_report_sql(level: &str) -> String {
    match level {
        "organization" => organization_budget_sql("p"),
        "project" => project_budget_sql("p"),
        _ => installation_budget_sql("p"),
    }
}

fn resolve_target(
    state: &IdentityState,
    principal: &Principal,
    scope: BudgetScope,
    access: ProjectAccess,
) -> Result<BudgetTarget, AccessError> {
    match scope {
        BudgetScope::Installation => {
            let id_str = state.access().installation().to_owned();
            let id = Uuid::parse_str(&id_str)
                .map_err(|_| AccessError::Unexpected("invalid_installation_id"))?;
            Ok(BudgetTarget {
                id,
                id_str,
                table: "olp.installation",
                etag_column: "budget_etag",
                level: "installation",
            })
        }
        BudgetScope::Organization(id) => {
            let id_str = id.to_string();
            principal.require_organization(&id_str, access)?;
            Ok(BudgetTarget {
                id,
                id_str,
                table: "olp.organizations",
                etag_column: "etag",
                level: "organization",
            })
        }
        BudgetScope::Project(id) => {
            let id_str = id.to_string();
            principal.require_project(Some(&id_str), access)?;
            Ok(BudgetTarget {
                id,
                id_str,
                table: "olp.projects",
                etag_column: "etag",
                level: "project",
            })
        }
    }
}

pub(crate) async fn get_aggregate_budget(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    scope: BudgetScope,
) -> Result<Reply<BudgetReadReply>, AccessError> {
    let target = resolve_target(&state, &principal, scope, ProjectAccess::View)?;
    let query = format!(
        "SELECT COALESCE(budget_policy, 'null'::jsonb), {}::text, {} FROM {} p WHERE id = $1",
        target.etag_column,
        aggregate_report_sql(target.level),
        target.table,
    );
    let (policy, etag, usage): (Value, String, Value) = sqlx::query_as(AssertSqlSafe(query))
        .bind(target.id)
        .fetch_one(state.access().pool())
        .await?;
    Ok(Reply::detail(
        BudgetReadReply {
            policy,
            etag: etag.clone(),
            usage,
        },
        etag,
    ))
}

pub(crate) async fn put_aggregate_budget(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    scope: BudgetScope,
    body: RawPolicyBody,
) -> Result<RawReply, AccessError> {
    let parsed: Option<BudgetPolicy> = decode_policy_patch::<StrictBudgetPolicy, BudgetPolicy>(
        body.policy,
        "The budget policy is invalid.",
    )?;
    let stored = normalize_budget_policy(parsed.as_ref())?;
    let state_for_lock = Arc::clone(&state);
    let headers = meta.headers.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let target =
                        resolve_target(&state_for_lock, principal, scope, ProjectAccess::Change)?;
                    let lock_sql = format!(
                        "SELECT {}::text FROM {} WHERE id = $1 FOR UPDATE",
                        target.etag_column, target.table
                    );
                    let etag: String = sqlx::query_scalar(AssertSqlSafe(lock_sql))
                        .bind(target.id)
                        .fetch_one(&mut **tx)
                        .await?;
                    Ok((target, etag))
                })
            },
            move |tx, _principal, (target, etag)| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    let next_etag = write_target_budget(tx, &target, stored.clone()).await?;
                    advance_authority(tx).await?;
                    let usage_sql = format!(
                        "SELECT {} FROM {} p WHERE id = $1",
                        aggregate_report_sql(target.level),
                        target.table
                    );
                    let usage: Value = sqlx::query_scalar(AssertSqlSafe(usage_sql))
                        .bind(target.id)
                        .fetch_one(&mut **tx)
                        .await?;
                    let action = format!("{}.budget.update", target.level);
                    Ok((
                        Reply::detail(
                            BudgetWriteReply {
                                policy: stored,
                                etag: next_etag.clone(),
                                usage,
                            },
                            next_etag,
                        ),
                        AuditEvent::success(action, target.level, &target.id_str),
                    ))
                })
            },
        )
        .await
}

async fn write_target_budget(
    tx: &mut Transaction<'_, Postgres>,
    target: &BudgetTarget,
    stored: Option<BudgetPolicy>,
) -> Result<String, AccessError> {
    match target.level {
        "project" => {
            let (current, _) = read_policies(tx, &target.id_str).await?;
            write_policies(
                tx,
                &target.id_str,
                &Policies {
                    budget: stored,
                    ..current
                },
            )
            .await
        }
        "organization" => set_organization_budget(tx, &target.id_str, stored.as_ref()).await,
        _ => set_installation_budget(tx, &target.id_str, stored.as_ref()).await,
    }
}
