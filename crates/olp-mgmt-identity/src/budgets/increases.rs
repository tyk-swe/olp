use std::sync::Arc;

use chrono::{DateTime, Timelike as _, Utc};
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, CursorPage, Operation, PageCursor, ProjectAccess,
    RawReply, Reply, RequestMeta, advance_authority, check_if_match,
};
use olp_domain::problem::Problem;
use olp_limits::valid_cost_limit;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::budgets::groups::{json_rows_to_page, parse_uuid_list};
use crate::budgets::targets::{
    BudgetTarget, budget_increase_scope, cap_for_window, resolve_target, validate_budget_target,
};
use crate::state::IdentityState;

const LIST_INCREASES_SQL: &str = "\
SELECT to_jsonb(i) || jsonb_build_object('amount', i.amount::text) \
FROM olp.budget_increases i \
WHERE i.id < $1 \
  AND ($2 OR i.project_id = ANY($3::uuid[]) OR i.organization_id = ANY($5::uuid[])) \
ORDER BY i.id DESC LIMIT $4";

const GET_INCREASE_SQL: &str = "\
SELECT to_jsonb(i) || jsonb_build_object('amount', i.amount::text), \
       project_id::text, etag::text, target \
FROM olp.budget_increases i WHERE id = $1";

const READ_INCREASE_JSON_SQL: &str = "\
SELECT to_jsonb(i) || jsonb_build_object('amount', i.amount::text) \
FROM olp.budget_increases i WHERE id = $1";

const INSERT_INCREASE_SQL: &str = "\
INSERT INTO olp.budget_increases(\
    id, owner_id, project_id, organization_id, target, window_kind, window_id, \
    amount, reason, starts_at, expires_at, window_ends_at, created_by, etag\
) VALUES(\
    $1, $2::uuid, $3, \
    CASE WHEN $4::text::jsonb->>'kind' = 'organization' THEN ($4::text::jsonb->>'id')::uuid ELSE NULL END, \
    $4::text::jsonb, $5, $6, $7::text::numeric, $8, $9, $10, $11, $12, $13\
)";

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CreateBudgetIncreaseInput {
    pub target: BudgetTarget,
    #[serde(default)]
    pub window: String,
    #[serde(default)]
    pub amount: String,
    #[serde(default)]
    pub reason: String,
    #[serde(default)]
    pub expires_at: Option<DateTime<Utc>>,
}

pub fn validate_increase_terms(window: &str, amount: &str, reason: &str) -> Result<(), Problem> {
    if !valid_cost_limit(amount) {
        return Err(Problem::invalid(
            "amount",
            "Use a positive USD decimal with at most 12 integer and 12 fractional digits.",
        ));
    }
    if reason.is_empty() || reason.chars().count() > 256 || reason.contains(['\0', '\r', '\n']) {
        return Err(Problem::invalid(
            "reason",
            "Give a single-line reason of 1\u{2013}256 characters.",
        ));
    }
    if !matches!(window, "day" | "week" | "month") {
        return Err(Problem::invalid("window", "Choose day, week or month."));
    }
    Ok(())
}

pub(crate) fn truncate_to_millis(ts: DateTime<Utc>) -> DateTime<Utc> {
    let truncated_nanos = (ts.nanosecond() / 1_000_000) * 1_000_000;
    ts.with_nanosecond(truncated_nanos).unwrap_or(ts)
}

pub(crate) async fn lock_budget_window(
    tx: &mut Transaction<'_, Postgres>,
    owner: &str,
    window: &str,
) -> Result<(), AccessError> {
    sqlx::query(
        "SELECT pg_advisory_xact_lock(hashtextextended('olp:budget-increase:' || $1 || ':' || $2, 0))",
    )
    .bind(owner)
    .bind(window)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub(crate) async fn check_active_increase_limit(
    tx: &mut Transaction<'_, Postgres>,
    owner: &str,
    window: &str,
) -> Result<(), AccessError> {
    let count: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM olp.budget_increases \
         WHERE owner_id = $1::uuid AND window_kind = $2 AND revoked_at IS NULL AND expires_at > now()",
    )
    .bind(owner)
    .bind(window)
    .fetch_one(&mut **tx)
    .await?;
    if count >= 8 {
        return Err(Problem::fail(
            409,
            "budget_increase_limit",
            "At most eight active increases may apply to one budget window.",
        )
        .into());
    }
    Ok(())
}

pub async fn list_budget_increases(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let project_ids = parse_uuid_list(&principal.project_ids());
    let org_ids = parse_uuid_list(&principal.organization_ids());
    let rows: Vec<Value> = sqlx::query_scalar(LIST_INCREASES_SQL)
        .bind(before)
        .bind(principal.all_projects)
        .bind(&project_ids)
        .bind(cursor.query_limit_plus_one())
        .bind(&org_ids)
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(json_rows_to_page(rows, cursor.limit)?))
}

pub async fn get_budget_increase(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: Uuid,
) -> Result<Reply<Value>, AccessError> {
    let (data, project, etag, target): (Value, Option<String>, String, Json<BudgetTarget>) =
        sqlx::query_as(GET_INCREASE_SQL)
            .bind(id)
            .fetch_one(state.access().pool())
            .await?;
    budget_increase_scope(
        &principal,
        &target.0,
        project.as_deref(),
        ProjectAccess::View,
    )?;
    Ok(Reply::detail(data, etag))
}

pub async fn create_budget_increase(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: CreateBudgetIncreaseInput,
) -> Result<RawReply, AccessError> {
    let target = validate_budget_target(&input.target)?;
    let amount = input.amount.trim().to_owned();
    let reason = input.reason.trim().to_owned();
    validate_increase_terms(&input.window, &amount, &reason)?;
    let normalized = CreateBudgetIncreaseInput {
        target: target.clone(),
        window: input.window,
        amount,
        reason,
        expires_at: input.expires_at,
    };
    let installation = state.access().installation().to_owned();
    let payload = normalized.clone();
    state
        .access()
        .mutate(
            &meta,
            &normalized,
            move |tx, principal| {
                Box::pin(async move { resolve_target(tx, principal, &installation, &target).await })
            },
            move |tx, principal, resolved| {
                Box::pin(async move {
                    apply_create_budget_increase(tx, principal.user_id(), &payload, &resolved).await
                })
            },
        )
        .await
}

async fn apply_create_budget_increase(
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    input: &CreateBudgetIncreaseInput,
    resolved: &crate::budgets::targets::ResolvedTarget,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    if cap_for_window(resolved.policy.as_ref(), &input.window).is_none() {
        return Err(Problem::invalid(
            "window",
            "This boundary has no permanent cap for the selected window.",
        )
        .into());
    }
    let (now, window_id, end): (DateTime<Utc>, i64, DateTime<Utc>) =
        sqlx::query_as("SELECT now(), window_id, end_at FROM olp.budget_window($1, now())")
            .bind(&input.window)
            .fetch_one(&mut **tx)
            .await?;
    let raw_expires = match input.expires_at {
        Some(exp) if exp < end => exp,
        _ => end,
    };
    let expires = truncate_to_millis(raw_expires);
    if expires <= now {
        return Err(Problem::invalid(
            "expires_at",
            "Expiry must be in the future, within the current budget window.",
        )
        .into());
    }
    lock_budget_window(tx, &resolved.owner, &input.window).await?;
    check_active_increase_limit(tx, &resolved.owner, &input.window).await?;
    let id = Uuid::now_v7();
    let etag = Uuid::now_v7();
    let encoded_target = serde_json::to_string(&input.target)
        .map_err(|_| AccessError::Unexpected("target_marshal_failed"))?;
    let project_uuid = resolved
        .project
        .as_deref()
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| AccessError::Unexpected("invalid_target_project_id"))?;
    let user_uuid = Uuid::parse_str(user_id)
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(INSERT_INCREASE_SQL)
        .bind(id)
        .bind(&resolved.owner)
        .bind(project_uuid)
        .bind(&encoded_target)
        .bind(&input.window)
        .bind(window_id)
        .bind(&input.amount)
        .bind(&input.reason)
        .bind(now)
        .bind(expires)
        .bind(end)
        .bind(user_uuid)
        .bind(etag)
        .execute(&mut **tx)
        .await?;
    advance_authority(tx).await?;
    let data: Value = sqlx::query_scalar(READ_INCREASE_JSON_SQL)
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    let id_str = id.to_string();
    let reply = Reply::created(data)
        .with_etag(etag.to_string())
        .with_location(format!("/api/v1/budget-increases/{id_str}"));
    Ok((
        reply,
        AuditEvent::success("budget.increase.create", "budget_increase", id_str),
    ))
}

pub async fn revoke_budget_increase(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
) -> Result<RawReply, AccessError> {
    let meta_lock = meta.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let (target, project, etag): (Json<BudgetTarget>, Option<String>, String) =
                        sqlx::query_as(
                            "SELECT target, project_id::text, etag::text \
                             FROM olp.budget_increases WHERE id = $1 FOR UPDATE",
                        )
                        .bind(id)
                        .fetch_one(&mut **tx)
                        .await?;
                    budget_increase_scope(
                        principal,
                        &target.0,
                        project.as_deref(),
                        ProjectAccess::Change,
                    )?;
                    let operation = match target.0.kind.as_str() {
                        "installation" => Operation::Settings,
                        "organization" => Operation::ManageOrganization,
                        _ => Operation::Keys,
                    };
                    principal.authorize(operation)?;
                    check_if_match(&meta_lock.headers, &etag)?;
                    Ok(())
                })
            },
            move |tx, principal, ()| {
                Box::pin(async move {
                    let user_uuid = Uuid::parse_str(principal.user_id())
                        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
                    sqlx::query(
                        "UPDATE olp.budget_increases \
                         SET revoked_at = COALESCE(revoked_at, now()), \
                             revoked_by = COALESCE(revoked_by, $2), etag = $3 \
                         WHERE id = $1",
                    )
                    .bind(id)
                    .bind(user_uuid)
                    .bind(Uuid::now_v7())
                    .execute(&mut **tx)
                    .await?;
                    advance_authority(tx).await?;
                    Ok((
                        Reply::no_content(),
                        AuditEvent::success(
                            "budget.increase.revoke",
                            "budget_increase",
                            id.to_string(),
                        ),
                    ))
                })
            },
        )
        .await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_increase_terms() {
        assert!(validate_increase_terms("day", "10.50", "incident burst").is_ok());
        assert!(validate_increase_terms("week", "0.000000000001", "min unit").is_ok());
        assert!(validate_increase_terms("month", "100", "month end").is_ok());

        assert!(validate_increase_terms("day", "0", "zero").is_err());
        assert!(validate_increase_terms("day", "-5", "neg").is_err());
        assert!(validate_increase_terms("year", "10", "bad window").is_err());
        assert!(validate_increase_terms("day", "10", "").is_err());
        assert!(validate_increase_terms("day", "10", "line1\nline2").is_err());
        assert!(validate_increase_terms("day", "10", &"x".repeat(257)).is_err());
    }
}
