use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, CursorPage, Operation, PageCursor, Principal,
    ProjectAccess, RawReply, Reply, RequestMeta, advance_authority, audit_record,
};
use olp_domain::authority::BudgetPolicy;
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_limits::aggregate_budget_id;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use sqlx::types::Json;
use sqlx::{FromRow, Postgres, Transaction};
use uuid::Uuid;

use crate::budgets::groups::{json_rows_to_page, parse_uuid_list};
use crate::budgets::increases::{
    check_active_increase_limit, lock_budget_window, truncate_to_millis, validate_increase_terms,
};
use crate::budgets::targets::{BudgetTarget, cap_for_window};
use crate::state::IdentityState;

const LIST_REQUESTS_SQL: &str = "\
SELECT to_jsonb(q) || jsonb_build_object('amount', q.amount::text, 'base_cap', q.base_cap::text, \
       'status', CASE WHEN q.status = 'pending' AND q.window_ends_at <= now() THEN 'expired' ELSE q.status END) \
FROM olp.budget_increase_requests q \
WHERE q.id < $1 AND ($2 OR q.project_id = ANY($3::uuid[])) \
ORDER BY q.id DESC LIMIT $4";

const GET_REQUEST_SQL: &str = "\
SELECT to_jsonb(q) || jsonb_build_object('amount', q.amount::text, 'base_cap', q.base_cap::text, \
       'status', CASE WHEN q.status = 'pending' AND q.window_ends_at <= now() THEN 'expired' ELSE q.status END), \
       q.project_id::text, q.etag::text \
FROM olp.budget_increase_requests q WHERE q.id = $1";

const READ_REQUEST_JSON_SQL: &str = "\
SELECT to_jsonb(q) || jsonb_build_object('amount', q.amount::text, 'base_cap', q.base_cap::text, \
       'status', CASE WHEN q.status = 'pending' AND q.window_ends_at <= now() THEN 'expired' ELSE q.status END) \
FROM olp.budget_increase_requests q WHERE q.id = $1";

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CreateIncreaseRequestInput {
    #[serde(default)]
    pub project_id: String,
    #[serde(default)]
    pub window: String,
    #[serde(default)]
    pub amount: String,
    #[serde(default)]
    pub reason: String,
}

#[derive(FromRow)]
struct IncreaseRequestRow {
    id: Uuid,
    project_id: String,
    owner_id: String,
    window_kind: String,
    window_id: i64,
    window_ends_at: DateTime<Utc>,
    base_cap: String,
    amount: String,
    reason: String,
    status: String,
    etag: String,
}

struct IncreaseRequestDecision {
    request: IncreaseRequestRow,
    policy: Option<BudgetPolicy>,
}

pub async fn list_increase_requests(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let project_ids = parse_uuid_list(&principal.project_ids());
    let rows: Vec<Value> = sqlx::query_scalar(LIST_REQUESTS_SQL)
        .bind(before)
        .bind(principal.all_projects)
        .bind(&project_ids)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(json_rows_to_page(rows, cursor.limit)?))
}

pub async fn get_increase_request(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: Uuid,
) -> Result<Reply<Value>, AccessError> {
    let (data, project, etag): (Value, String, String) = sqlx::query_as(GET_REQUEST_SQL)
        .bind(id)
        .fetch_one(state.access().pool())
        .await?;
    principal.require_project(Some(&project), ProjectAccess::View)?;
    Ok(Reply::detail(data, etag))
}

pub async fn create_increase_request(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    raw: CreateIncreaseRequestInput,
) -> Result<RawReply, AccessError> {
    let project_id = ids::parse(raw.project_id.trim())
        .map_err(|_| Problem::invalid("project_id", "A project UUID is required."))?;
    let input = CreateIncreaseRequestInput {
        project_id: project_id.clone(),
        window: raw.window,
        amount: raw.amount.trim().to_owned(),
        reason: raw.reason.trim().to_owned(),
    };
    validate_increase_terms(&input.window, &input.amount, &input.reason)?;
    let project_uuid = Uuid::parse_str(&project_id).map_err(|_| Problem::not_found())?;
    let payload = input.clone();
    state
        .access()
        .mutate(
            &meta,
            &input,
            move |tx, principal| {
                Box::pin(async move {
                    principal.require_project(Some(&project_id), ProjectAccess::View)?;
                    let policy: Option<Json<BudgetPolicy>> = sqlx::query_scalar(
                        "SELECT budget_policy FROM olp.projects WHERE id = $1 FOR UPDATE",
                    )
                    .bind(project_uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                    Ok(policy.map(|j| j.0))
                })
            },
            move |tx, principal, policy| {
                Box::pin(async move {
                    insert_increase_request(
                        tx,
                        principal.user_id(),
                        project_uuid,
                        &payload,
                        policy.as_ref(),
                    )
                    .await
                })
            },
        )
        .await
}

async fn insert_increase_request(
    tx: &mut Transaction<'_, Postgres>,
    user_id: &str,
    project_uuid: Uuid,
    input: &CreateIncreaseRequestInput,
    policy: Option<&BudgetPolicy>,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let Some(base_cap) = cap_for_window(policy, &input.window).map(str::to_owned) else {
        return Err(Problem::invalid(
            "window",
            "This boundary has no permanent cap for the selected window.",
        )
        .into());
    };
    let (window_id, end): (i64, DateTime<Utc>) =
        sqlx::query_as("SELECT window_id, end_at FROM olp.budget_window($1, now())")
            .bind(&input.window)
            .fetch_one(&mut **tx)
            .await?;
    let id = Uuid::now_v7();
    let etag = Uuid::now_v7();
    let owner = aggregate_budget_id("project", &input.project_id);
    let user_uuid = Uuid::parse_str(user_id)
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(
        "INSERT INTO olp.budget_increase_requests(\
            id, project_id, owner_id, window_kind, window_id, window_ends_at, \
            base_cap, amount, reason, requested_by, etag\
        ) VALUES($1, $2, $3::uuid, $4, $5, $6, $7::text::numeric, $8::text::numeric, $9, $10, $11)",
    )
    .bind(id)
    .bind(project_uuid)
    .bind(&owner)
    .bind(&input.window)
    .bind(window_id)
    .bind(end)
    .bind(&base_cap)
    .bind(&input.amount)
    .bind(&input.reason)
    .bind(user_uuid)
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    let data = read_increase_request(tx, id).await?;
    let id_str = id.to_string();
    let reply = Reply::created(data)
        .with_etag(etag.to_string())
        .with_location(format!("/api/v1/budget-increase-requests/{id_str}"));
    Ok((
        reply,
        AuditEvent::success(
            "budget.increase_request.create",
            "budget_increase_request",
            id_str,
        )
        .with_project(Some(input.project_id.clone())),
    ))
}

pub async fn approve_increase_request(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
) -> Result<RawReply, AccessError> {
    decide_increase_request(state, meta, id, true).await
}

pub async fn decline_increase_request(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
) -> Result<RawReply, AccessError> {
    decide_increase_request(state, meta, id, false).await
}

async fn decide_increase_request(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
    approve: bool,
) -> Result<RawReply, AccessError> {
    let id_str = id.to_string();
    let meta_apply = meta.clone();
    state
        .access()
        .mutate(
            &meta,
            &id_str,
            move |tx, principal| {
                Box::pin(
                    async move { lock_increase_request_decision(tx, principal, id, approve).await },
                )
            },
            move |tx, principal, decision| {
                Box::pin(async move {
                    apply_increase_request_decision(&meta_apply, tx, principal, decision, approve)
                        .await
                })
            },
        )
        .await
}

async fn lock_increase_request_decision(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    id: Uuid,
    approve: bool,
) -> Result<IncreaseRequestDecision, AccessError> {
    let (project_id, owner_id, window_kind, requested_by): (String, String, String, String) =
        sqlx::query_as(
            "SELECT project_id::text, owner_id::text, window_kind, requested_by::text \
             FROM olp.budget_increase_requests WHERE id = $1",
        )
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    authorize_increase_request_reviewer(principal, &project_id, &requested_by, approve)?;
    lock_budget_window(tx, &owner_id, &window_kind).await?;
    let project_uuid = Uuid::parse_str(&project_id).map_err(|_| Problem::not_found())?;
    let policy: Option<Json<BudgetPolicy>> =
        sqlx::query_scalar("SELECT budget_policy FROM olp.projects WHERE id = $1 FOR UPDATE")
            .bind(project_uuid)
            .fetch_one(&mut **tx)
            .await?;
    let request: IncreaseRequestRow = sqlx::query_as(
        "SELECT id, project_id::text AS project_id, owner_id::text AS owner_id, window_kind, \
                window_id, window_ends_at, base_cap::text AS base_cap, amount::text AS amount, \
                reason, status, etag::text AS etag \
         FROM olp.budget_increase_requests WHERE id = $1 FOR UPDATE",
    )
    .bind(id)
    .fetch_one(&mut **tx)
    .await?;
    Ok(IncreaseRequestDecision {
        request,
        policy: policy.map(|j| j.0),
    })
}

fn authorize_increase_request_reviewer(
    principal: &Principal,
    project_id: &str,
    requested_by: &str,
    approve: bool,
) -> Result<(), Problem> {
    principal.authorize(Operation::Keys)?;
    principal.require_project(Some(project_id), ProjectAccess::Change)?;
    if approve && requested_by == principal.user_id() {
        return Err(Problem::fail(
            403,
            "budget_increase_request_self_approval",
            "You cannot approve your own budget increase request.",
        ));
    }
    Ok(())
}

async fn apply_increase_request_decision(
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    decision: IncreaseRequestDecision,
    approve: bool,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    if decision.request.status != "pending" {
        let same_outcome = (decision.request.status == "approved" && approve)
            || (decision.request.status == "declined" && !approve);
        if same_outcome {
            let data = read_increase_request(tx, decision.request.id).await?;
            return Ok((
                Reply::detail(data, decision.request.etag),
                AuditEvent::default(),
            ));
        }
        return Err(Problem::fail(
            409,
            "budget_increase_request_decided",
            "This budget increase request has already been decided.",
        )
        .into());
    }
    if !approve {
        return decline_pending_increase_request(tx, principal, &decision.request).await;
    }
    grant_pending_increase_request(meta, tx, principal, &decision).await
}

async fn decline_pending_increase_request(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    request: &IncreaseRequestRow,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let etag = Uuid::now_v7();
    let user_uuid = Uuid::parse_str(principal.user_id())
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(
        "UPDATE olp.budget_increase_requests \
         SET status = 'declined', decided_by = $2, decided_at = now(), etag = $3 \
         WHERE id = $1 AND status = 'pending'",
    )
    .bind(request.id)
    .bind(user_uuid)
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    let data = read_increase_request(tx, request.id).await?;
    Ok((
        Reply::detail(data, etag.to_string()),
        AuditEvent::success(
            "budget.increase_request.decline",
            "budget_increase_request",
            request.id.to_string(),
        )
        .with_project(Some(request.project_id.clone())),
    ))
}

async fn grant_pending_increase_request(
    meta: &RequestMeta,
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    decision: &IncreaseRequestDecision,
) -> Result<(Reply<Value>, AuditEvent), AccessError> {
    let request = &decision.request;
    check_increase_request_current(tx, decision).await?;
    check_active_increase_limit(tx, &request.owner_id, &request.window_kind).await?;
    let increase_id = Uuid::now_v7();
    let increase_etag = Uuid::now_v7();
    let request_etag = Uuid::now_v7();
    let target = BudgetTarget {
        kind: "project".to_owned(),
        id: request.project_id.clone(),
        ..BudgetTarget::default()
    };
    let encoded_target = serde_json::to_string(&target)
        .map_err(|_| AccessError::Unexpected("target_marshal_failed"))?;
    let project_uuid = Uuid::parse_str(&request.project_id).map_err(|_| Problem::not_found())?;
    let user_uuid = Uuid::parse_str(principal.user_id())
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(
        "INSERT INTO olp.budget_increases(\
            id, owner_id, project_id, target, window_kind, window_id, \
            amount, reason, starts_at, expires_at, window_ends_at, created_by, etag\
        ) VALUES($1, $2::uuid, $3, $4::text::jsonb, $5, $6, $7::text::numeric, $8, now(), $9, $10, $11, $12)",
    )
    .bind(increase_id)
    .bind(&request.owner_id)
    .bind(project_uuid)
    .bind(&encoded_target)
    .bind(&request.window_kind)
    .bind(request.window_id)
    .bind(&request.amount)
    .bind(&request.reason)
    .bind(truncate_to_millis(request.window_ends_at))
    .bind(request.window_ends_at)
    .bind(user_uuid)
    .bind(increase_etag)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "UPDATE olp.budget_increase_requests \
         SET status = 'approved', decided_by = $2, decided_at = now(), increase_id = $3, etag = $4 \
         WHERE id = $1 AND status = 'pending'",
    )
    .bind(request.id)
    .bind(user_uuid)
    .bind(increase_id)
    .bind(request_etag)
    .execute(&mut **tx)
    .await?;
    advance_authority(tx).await?;
    audit_record(
        tx,
        meta,
        &principal.actor(),
        "budget.increase.create",
        "budget_increase",
        &increase_id.to_string(),
        "success",
    )
    .await?;
    let data = read_increase_request(tx, request.id).await?;
    Ok((
        Reply::detail(data, request_etag.to_string()),
        AuditEvent::success(
            "budget.increase_request.approve",
            "budget_increase_request",
            request.id.to_string(),
        )
        .with_project(Some(request.project_id.clone())),
    ))
}

async fn check_increase_request_current(
    tx: &mut Transaction<'_, Postgres>,
    decision: &IncreaseRequestDecision,
) -> Result<(), AccessError> {
    let request = &decision.request;
    let current_cap = cap_for_window(decision.policy.as_ref(), &request.window_kind);
    let (same_window, same_cap): (bool, bool) = sqlx::query_as(
        "SELECT w.window_id = $2 AND w.end_at = $3, \
                COALESCE($4::text::numeric = $5::text::numeric, false) \
         FROM olp.budget_window($1, now()) w",
    )
    .bind(&request.window_kind)
    .bind(request.window_id)
    .bind(request.window_ends_at)
    .bind(&request.base_cap)
    .bind(current_cap)
    .fetch_one(&mut **tx)
    .await?;
    if !same_window {
        return Err(stale_request(
            "The budget window for this request has ended, so a new request is needed.",
        ));
    }
    if !same_cap {
        return Err(stale_request(
            "The base cap for this budget changed after the request was made, so a new request is needed.",
        ));
    }
    Ok(())
}

fn stale_request(detail: &'static str) -> AccessError {
    Problem::fail(409, "budget_increase_request_stale", detail).into()
}

async fn read_increase_request(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Value, AccessError> {
    let data: Value = sqlx::query_scalar(READ_REQUEST_JSON_SQL)
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
    Ok(data)
}
