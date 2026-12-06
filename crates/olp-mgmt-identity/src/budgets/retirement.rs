use std::collections::BTreeMap;
use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, Principal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match,
};
use olp_domain::problem::Problem;
use sqlx::{PgPool, Postgres, Transaction};
use uuid::Uuid;

use crate::state::IdentityState;

const CHECK_GROUP_IN_USE_SQL: &str = "\
SELECT
  EXISTS(SELECT 1 FROM olp.api_keys WHERE budget_group_id = $1)
  OR EXISTS(SELECT 1 FROM olp.notification_rules WHERE subject_kind = 'budget_group' AND subject_id = $1)
  OR EXISTS(SELECT 1 FROM olp.requests WHERE budget_group_id = $1)
  OR EXISTS(SELECT 1 FROM olp.attempt_usage_facts WHERE budget_group_id = $1)
  OR EXISTS(SELECT 1 FROM olp.attempt_usage_hourly WHERE budget_group_id = $1)
  OR EXISTS(SELECT 1 FROM olp.budget_group_cost_windows WHERE budget_group_id = $1)";

const RETIRE_GROUP_SQL: &str = "\
UPDATE olp.budget_groups
SET retired_at = now(), updated_at = now(), etag = $2,
    limit_template = NULL, requests_per_minute = NULL, tokens_per_minute = NULL,
    max_concurrency = NULL, daily_cost_limit = NULL, weekly_cost_limit = NULL,
    monthly_cost_limit = NULL
WHERE id = $1";

pub async fn delete_budget_group(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    AuthPrincipal(caller): AuthPrincipal,
    id: Uuid,
) -> Result<RawReply, AccessError> {
    manages_group(state.access().pool(), &caller, id).await?;
    let id_str = id.to_string();
    let replay_input = BTreeMap::from([("budget_group_id", id_str.clone())]);
    let meta_lock = meta.clone();
    state
        .access()
        .remove(
            &meta,
            &replay_input,
            move |tx, principal| {
                Box::pin(async move {
                    let (etag, project_id): (String, Option<String>) = sqlx::query_as(
                        "SELECT etag::text, project_id::text FROM olp.budget_groups \
                         WHERE id = $1 AND retired_at IS NULL FOR UPDATE",
                    )
                    .bind(id)
                    .fetch_one(&mut **tx)
                    .await?;
                    principal.require_project(project_id.as_deref(), ProjectAccess::Change)?;
                    check_if_match(&meta_lock.headers, &etag)?;
                    Ok(project_id)
                })
            },
            move |tx, _principal, project_id| {
                Box::pin(async move {
                    retire_budget_group(tx, id).await?;
                    advance_authority(tx).await?;
                    Ok((
                        Reply::no_content(),
                        AuditEvent::success("budget_group.delete", "budget_group", id_str)
                            .with_project(project_id),
                    ))
                })
            },
        )
        .await
}

async fn manages_group(pool: &PgPool, caller: &Principal, id: Uuid) -> Result<(), AccessError> {
    let project_id: Option<String> =
        sqlx::query_scalar("SELECT project_id::text FROM olp.budget_groups WHERE id = $1")
            .bind(id)
            .fetch_one(pool)
            .await?;
    caller.require_project(project_id.as_deref(), ProjectAccess::Change)?;
    Ok(())
}

pub async fn retire_budget_group(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<(), AccessError> {
    let used: bool = sqlx::query_scalar(CHECK_GROUP_IN_USE_SQL)
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    if used {
        return Err(Problem::fail(
            409,
            "budget_group_in_use",
            "The budget group still has dependent resources or retained history.",
        )
        .into());
    }
    sqlx::query(RETIRE_GROUP_SQL)
        .bind(id)
        .bind(Uuid::now_v7())
        .execute(&mut **tx)
        .await?;
    Ok(())
}
