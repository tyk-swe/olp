use std::sync::Arc;

use chrono::Utc;
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, CursorPage, PageCursor, Principal, ProjectAccess,
    RawReply, Reply, RequestMeta, advance_authority, check_if_match, unlocked,
};
use olp_domain::authority::BudgetPolicy;
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_limits::debits::bump_owner_versions_tx;
use olp_limits::ledger::reconcile_aggregate_budget;
use serde_json::{Map, Value};
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::state::IdentityState;

use super::validation::{
    NameInput, map_limits_err, page_by_key, parse_uuids, validate_organization_name,
};

const LIST_ORGANIZATIONS_SQL: &str = "\
SELECT jsonb_build_object( \
    'id', o.id, 'name', o.name, 'etag', o.etag, 'created_by', o.created_by, \
    'created_at', o.created_at, 'updated_at', o.updated_at, \
    'project_count', (SELECT count(*) FROM olp.projects p WHERE p.organization_id = o.id) \
) \
FROM olp.organizations o \
WHERE o.id < $1 AND ($2 OR o.id = ANY($3::uuid[])) \
ORDER BY o.id DESC LIMIT $4";

const GET_ORGANIZATION_SQL: &str = "\
SELECT jsonb_build_object( \
    'id', o.id, 'name', o.name, 'etag', o.etag, 'created_by', o.created_by, \
    'created_at', o.created_at, 'updated_at', o.updated_at, \
    'project_count', (SELECT count(*) FROM olp.projects p WHERE p.organization_id = o.id) \
), o.etag::text \
FROM olp.organizations o WHERE o.id = $1";

const READ_ORGANIZATION_SQL: &str = "\
SELECT jsonb_build_object( \
    'id', o.id, 'name', o.name, 'etag', o.etag, 'created_by', o.created_by, \
    'created_at', o.created_at, 'updated_at', o.updated_at, \
    'project_count', (SELECT count(*) FROM olp.projects p WHERE p.organization_id = o.id) \
) \
FROM olp.organizations o WHERE o.id = $1";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OrganizationBudget {
    pub name: String,
    pub budget: Option<BudgetPolicy>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LockedOrganization {
    pub id: String,
    pub budget: Option<BudgetPolicy>,
}

pub async fn create_organization(
    tx: &mut Transaction<'_, Postgres>,
    name: &str,
    creator: &str,
) -> Result<(String, String), AccessError> {
    let id = Uuid::now_v7();
    let etag = Uuid::now_v7();
    let creator_uuid = Uuid::parse_str(creator).map_err(|_| Problem::not_found())?;
    sqlx::query("INSERT INTO olp.organizations(id, name, etag, created_by) VALUES($1, $2, $3, $4)")
        .bind(id)
        .bind(name)
        .bind(etag)
        .bind(creator_uuid)
        .execute(&mut **tx)
        .await?;
    sqlx::query(
        "INSERT INTO olp.organization_members(organization_id, user_id, role, added_by) \
         VALUES($1, $2, 'manager', $3)",
    )
    .bind(id)
    .bind(creator_uuid)
    .bind(creator_uuid)
    .execute(&mut **tx)
    .await?;
    Ok((id.to_string(), etag.to_string()))
}

pub async fn assign_organization(
    tx: &mut Transaction<'_, Postgres>,
    project: &str,
    organization: &str,
) -> Result<(), AccessError> {
    let project_uuid = Uuid::parse_str(project).map_err(|_| Problem::not_found())?;
    let org_uuid = Uuid::parse_str(organization).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.projects SET organization_id = $2, etag = $3, updated_at = now() WHERE id = $1",
    )
    .bind(project_uuid)
    .bind(org_uuid)
    .bind(Uuid::now_v7())
    .execute(&mut **tx)
    .await?;
    let snapshots = reconcile_aggregate_budget(tx, "organization", organization, Utc::now())
        .await
        .map_err(map_limits_err)?;
    if let Some(first) = snapshots.first() {
        bump_owner_versions_tx(tx, std::slice::from_ref(&first.owner_id))
            .await
            .map_err(map_limits_err)?;
    }
    advance_authority(tx).await?;
    Ok(())
}

pub async fn read_organization_budgets<'e, E>(
    executor: E,
) -> Result<Vec<OrganizationBudget>, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<(String, Option<Json<BudgetPolicy>>)> =
        sqlx::query_as("SELECT name, budget_policy FROM olp.organizations")
            .fetch_all(executor)
            .await?;
    Ok(rows
        .into_iter()
        .map(|(name, budget)| OrganizationBudget {
            name,
            budget: budget.map(|j| j.0),
        })
        .collect())
}

pub async fn lock_organization_by_name(
    tx: &mut Transaction<'_, Postgres>,
    name: &str,
) -> Result<Option<LockedOrganization>, AccessError> {
    let row: Option<(String, Option<Json<BudgetPolicy>>)> = sqlx::query_as(
        "SELECT id::text, budget_policy FROM olp.organizations \
         WHERE lower(name) = lower($1) FOR UPDATE",
    )
    .bind(name)
    .fetch_optional(&mut **tx)
    .await?;
    Ok(row.map(|(id, budget)| LockedOrganization {
        id,
        budget: budget.map(|j| j.0),
    }))
}

pub async fn organization_id_by_name<'e, E>(
    executor: E,
    name: &str,
) -> Result<Option<String>, AccessError>
where
    E: PgExecutor<'e>,
{
    let id: Option<String> =
        sqlx::query_scalar("SELECT id::text FROM olp.organizations WHERE lower(name) = lower($1)")
            .bind(name)
            .fetch_optional(executor)
            .await?;
    Ok(id)
}

pub async fn lock_project_organization(
    tx: &mut Transaction<'_, Postgres>,
    project: &str,
) -> Result<Option<String>, AccessError> {
    let project_uuid = Uuid::parse_str(project).map_err(|_| Problem::not_found())?;
    let org: Option<String> = sqlx::query_scalar(
        "SELECT organization_id::text FROM olp.projects WHERE id = $1 FOR UPDATE",
    )
    .bind(project_uuid)
    .fetch_one(&mut **tx)
    .await?;
    Ok(org)
}

pub(crate) async fn verify_organization_project<'e, E>(
    executor: E,
    principal: &Principal,
    org_raw: Option<&str>,
    project_id: Option<Uuid>,
    access: ProjectAccess,
) -> Result<Option<Uuid>, AccessError>
where
    E: PgExecutor<'e>,
{
    let Some(raw) = org_raw.filter(|s| !s.is_empty()) else {
        return Ok(None);
    };
    let org_id = ids::parse(raw)?;
    principal.require_organization(&org_id, access)?;
    let org_uuid = Uuid::parse_str(&org_id).map_err(|_| Problem::not_found())?;
    let matches: bool = sqlx::query_scalar(
        "SELECT EXISTS( \
             SELECT 1 FROM olp.organizations o \
             WHERE o.id = $1 \
               AND ($2::uuid IS NULL OR EXISTS( \
                   SELECT 1 FROM olp.projects p WHERE p.id = $2 AND p.organization_id = o.id \
               )) \
         )",
    )
    .bind(org_uuid)
    .bind(project_id)
    .fetch_one(executor)
    .await?;
    if !matches {
        return Err(Problem::not_found().into());
    }
    Ok(Some(org_uuid))
}

pub(crate) async fn list_organizations(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let org_ids = parse_uuids(&principal.organization_ids());
    let rows: Vec<Value> = sqlx::query_scalar(LIST_ORGANIZATIONS_SQL)
        .bind(before)
        .bind(principal.all_projects)
        .bind(&org_ids)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(page_by_key(rows, cursor.limit, "id")?))
}

pub(crate) async fn get_organization(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: Uuid,
) -> Result<Reply<Value>, AccessError> {
    let id_str = id.to_string();
    principal.require_organization(&id_str, ProjectAccess::View)?;
    let (data, etag): (Value, String) = sqlx::query_as(GET_ORGANIZATION_SQL)
        .bind(id)
        .fetch_one(state.access().pool())
        .await?;
    Ok(Reply::detail(data, etag))
}

pub(crate) async fn create_organization_handler(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: NameInput,
) -> Result<RawReply, AccessError> {
    let name = validate_organization_name(&input.name)?;
    let normalized = NameInput { name: name.clone() };
    state
        .access()
        .mutate(&meta, &normalized, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let (id, etag) = create_organization(tx, &name, principal.user_id()).await?;
                let id_uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
                let data: Value = sqlx::query_scalar(READ_ORGANIZATION_SQL)
                    .bind(id_uuid)
                    .fetch_one(&mut **tx)
                    .await?;
                let reply = Reply::created(data)
                    .with_etag(etag)
                    .with_location(format!("/api/v1/organizations/{id}"));
                Ok((
                    reply,
                    AuditEvent::success("organization.create", "organization", &id),
                ))
            })
        })
        .await
}

pub(crate) async fn update_organization(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    id: Uuid,
    input: NameInput,
) -> Result<RawReply, AccessError> {
    let name = validate_organization_name(&input.name)?;
    let id_str = id.to_string();
    let id_for_lock = id_str.clone();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    principal.require_organization(&id_for_lock, ProjectAccess::Change)?;
                    let etag: String = sqlx::query_scalar(
                        "SELECT etag::text FROM olp.organizations WHERE id = $1 FOR UPDATE",
                    )
                    .bind(id)
                    .fetch_one(&mut **tx)
                    .await?;
                    Ok(etag)
                })
            },
            move |tx, _principal, etag| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    let next_etag = Uuid::now_v7();
                    sqlx::query(
                        "UPDATE olp.organizations SET name = $2, etag = $3, updated_at = now() \
                         WHERE id = $1",
                    )
                    .bind(id)
                    .bind(&name)
                    .bind(next_etag)
                    .execute(&mut **tx)
                    .await?;
                    let data: Value = sqlx::query_scalar(READ_ORGANIZATION_SQL)
                        .bind(id)
                        .fetch_one(&mut **tx)
                        .await?;
                    Ok((
                        Reply::detail(data, next_etag.to_string()),
                        AuditEvent::success("organization.update", "organization", &id_str),
                    ))
                })
            },
        )
        .await
}
