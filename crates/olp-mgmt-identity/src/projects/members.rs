use std::sync::Arc;

use http::StatusCode;
use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, CursorPage, PageCursor, ProjectAccess, RawReply, Reply,
    RequestMeta, advance_authority, check_if_match,
};
use olp_domain::problem::Problem;
use serde::Serialize;
use serde_json::{Map, Value};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::shared::ensure_usable_owner;
use crate::state::IdentityState;

use super::crud::lock_project_etag;
use super::orgs::verify_organization_project;
use super::validation::{RoleInput, page_by_key, parse_uuids, validate_member_role};

const LIST_ORG_MEMBERS_SQL: &str = "\
SELECT jsonb_build_object( \
    'user_id', u.id, 'email', u.email, 'display_name', u.display_name, \
    'role', m.role, 'installation_role', u.role, 'active', u.active \
) \
FROM olp.organization_members m JOIN olp.users u ON u.id = m.user_id \
WHERE m.organization_id = $1 AND m.user_id < $2 \
ORDER BY m.user_id DESC LIMIT $3";

const LIST_PROJECT_MEMBERS_SQL: &str = "\
SELECT jsonb_build_object( \
    'user_id', m.user_id, 'project_role', m.role, 'email', u.email, \
    'display_name', u.display_name, 'role', u.role, 'active', u.active, \
    'added_by', m.added_by, 'added_by_email', a.email, 'created_at', m.created_at \
) \
FROM olp.project_members m \
JOIN olp.users u ON u.id = m.user_id \
JOIN olp.users a ON a.id = m.added_by \
WHERE m.project_id = $1 AND m.user_id < $2 \
ORDER BY m.user_id DESC LIMIT $3";

const READ_PROJECT_MEMBER_SQL: &str = "\
SELECT jsonb_build_object( \
    'user_id', m.user_id, 'project_role', m.role, 'email', u.email, \
    'display_name', u.display_name, 'role', u.role, 'active', u.active, \
    'added_by', m.added_by, 'added_by_email', a.email, 'created_at', m.created_at \
) \
FROM olp.project_members m \
JOIN olp.users u ON u.id = m.user_id \
JOIN olp.users a ON a.id = m.added_by \
WHERE m.project_id = $1 AND m.user_id = $2";

#[derive(Debug, Serialize)]
pub struct ProjectMembershipItem {
    pub id: String,
    pub name: String,
    pub role: String,
}

#[derive(Debug, Serialize)]
pub struct ProjectMembershipsResponse {
    pub items: Vec<ProjectMembershipItem>,
}

pub(crate) async fn list_organization_members(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: Uuid,
    cursor: PageCursor,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    principal.require_organization(&id.to_string(), ProjectAccess::View)?;
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<Value> = sqlx::query_scalar(LIST_ORG_MEMBERS_SQL)
        .bind(id)
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(page_by_key(rows, cursor.limit, "user_id")?))
}

pub(crate) async fn put_organization_member(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    org_id: Uuid,
    user_id: Uuid,
    input: RoleInput,
) -> Result<RawReply, AccessError> {
    validate_member_role(&input.role)?;
    write_organization_member(state, meta, org_id, user_id, Some(input.role)).await
}

pub(crate) async fn delete_organization_member(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    org_id: Uuid,
    user_id: Uuid,
) -> Result<RawReply, AccessError> {
    write_organization_member(state, meta, org_id, user_id, None).await
}

async fn write_organization_member(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    org_id: Uuid,
    user_id: Uuid,
    role: Option<String>,
) -> Result<RawReply, AccessError> {
    let org_str = org_id.to_string();
    let org_for_lock = org_str.clone();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    principal.require_organization(&org_for_lock, ProjectAccess::Change)?;
                    let etag: String = sqlx::query_scalar(
                        "SELECT etag::text FROM olp.organizations WHERE id = $1 FOR UPDATE",
                    )
                    .bind(org_id)
                    .fetch_one(&mut **tx)
                    .await?;
                    Ok(etag)
                })
            },
            move |tx, principal, etag| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    apply_org_member_change(
                        tx,
                        org_id,
                        user_id,
                        principal.user_id(),
                        role.as_deref(),
                    )
                    .await?;
                    ensure_org_has_manager(tx, org_id).await?;
                    let next_etag = Uuid::now_v7();
                    sqlx::query(
                        "UPDATE olp.organizations SET etag = $2, updated_at = now() WHERE id = $1",
                    )
                    .bind(org_id)
                    .bind(next_etag)
                    .execute(&mut **tx)
                    .await?;
                    advance_authority(tx).await?;
                    let action = if role.is_none() {
                        "organization.member.remove"
                    } else {
                        "organization.member.assign"
                    };
                    Ok((
                        Reply::no_content().with_etag(next_etag.to_string()),
                        AuditEvent::success(action, "organization", &org_str),
                    ))
                })
            },
        )
        .await
}

async fn apply_org_member_change(
    tx: &mut Transaction<'_, Postgres>,
    org_id: Uuid,
    user_id: Uuid,
    actor_user_id: &str,
    role: Option<&str>,
) -> Result<(), AccessError> {
    if let Some(role) = role {
        ensure_user_exists(tx, user_id).await?;
        let actor_uuid = Uuid::parse_str(actor_user_id).map_err(|_| Problem::not_found())?;
        sqlx::query(
            "INSERT INTO olp.organization_members(organization_id, user_id, role, added_by) \
             VALUES($1, $2, $3, $4) \
             ON CONFLICT(organization_id, user_id) DO UPDATE SET role = excluded.role",
        )
        .bind(org_id)
        .bind(user_id)
        .bind(role)
        .bind(actor_uuid)
        .execute(&mut **tx)
        .await?;
        return Ok(());
    }
    let deleted = sqlx::query(
        "DELETE FROM olp.organization_members WHERE organization_id = $1 AND user_id = $2",
    )
    .bind(org_id)
    .bind(user_id)
    .execute(&mut **tx)
    .await?;
    if deleted.rows_affected() == 0 {
        return Err(Problem::not_found().into());
    }
    Ok(())
}

async fn ensure_org_has_manager(
    tx: &mut Transaction<'_, Postgres>,
    org_id: Uuid,
) -> Result<(), AccessError> {
    let has_manager: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.organization_members \
         WHERE organization_id = $1 AND role = 'manager')",
    )
    .bind(org_id)
    .fetch_one(&mut **tx)
    .await?;
    if !has_manager {
        return Err(Problem::fail(
            409,
            "last_organization_manager",
            "Keep at least one organization manager.",
        )
        .into());
    }
    Ok(())
}

pub(crate) async fn list_project_members(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
    cursor: PageCursor,
    org_raw: Option<String>,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let _ = verify_organization_project(
        state.access().pool(),
        &principal,
        org_raw.as_deref(),
        Some(project_id),
        ProjectAccess::View,
    )
    .await?;
    let exists: bool =
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.projects WHERE id = $1)")
            .bind(project_id)
            .fetch_one(state.access().pool())
            .await?;
    if !exists {
        return Err(Problem::not_found().into());
    }
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<Value> = sqlx::query_scalar(LIST_PROJECT_MEMBERS_SQL)
        .bind(project_id)
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(page_by_key(rows, cursor.limit, "user_id")?))
}

pub(crate) async fn list_project_memberships(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<ProjectMembershipsResponse>, AccessError> {
    let project_ids = parse_uuids(&principal.project_ids());
    let rows: Vec<(String, String)> = sqlx::query_as(
        "SELECT id::text, name FROM olp.projects \
         WHERE $1 OR id = ANY($2::uuid[]) \
         ORDER BY lower(name), id",
    )
    .bind(principal.all_projects)
    .bind(&project_ids)
    .fetch_all(state.access().pool())
    .await?;
    let items = rows
        .into_iter()
        .map(|(id, name)| {
            let role = if principal.all_projects {
                "manager".to_owned()
            } else {
                principal.projects.get(&id).cloned().unwrap_or_default()
            };
            ProjectMembershipItem { id, name, role }
        })
        .collect();
    Ok(Reply::ok(ProjectMembershipsResponse { items }))
}

pub(crate) async fn put_project_member(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    user_id: Uuid,
    input: RoleInput,
    org_raw: Option<String>,
) -> Result<RawReply, AccessError> {
    validate_member_role(&input.role)?;
    write_project_member(state, meta, project_id, user_id, Some(input.role), org_raw).await
}

pub(crate) async fn delete_project_member(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    user_id: Uuid,
    org_raw: Option<String>,
) -> Result<RawReply, AccessError> {
    write_project_member(state, meta, project_id, user_id, None, org_raw).await
}

async fn write_project_member(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    user_id: Uuid,
    role: Option<String>,
    org_raw: Option<String>,
) -> Result<RawReply, AccessError> {
    let project_str = project_id.to_string();
    let headers = meta.headers.clone();
    let local_login_disabled = state.access().local_login_disabled();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    let _ = verify_organization_project(
                        &mut **tx,
                        principal,
                        org_raw.as_deref(),
                        Some(project_id),
                        ProjectAccess::Change,
                    )
                    .await?;
                    lock_project_etag(tx, project_id).await
                })
            },
            move |tx, principal, etag| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    apply_project_member_change(
                        tx,
                        project_id,
                        user_id,
                        principal.user_id(),
                        role.as_deref(),
                    )
                    .await?;
                    ensure_project_has_manager(tx, project_id).await?;
                    advance_authority(tx).await?;
                    ensure_usable_owner(tx, local_login_disabled).await?;
                    let next_etag = Uuid::now_v7();
                    sqlx::query(
                        "UPDATE olp.projects SET etag = $2, updated_at = now() WHERE id = $1",
                    )
                    .bind(project_id)
                    .bind(next_etag)
                    .execute(&mut **tx)
                    .await?;
                    if role.is_none() {
                        return Ok((
                            empty_value_reply(StatusCode::NO_CONTENT),
                            AuditEvent::success("project.member.remove", "project", &project_str),
                        ));
                    }
                    let data: Value = sqlx::query_scalar(READ_PROJECT_MEMBER_SQL)
                        .bind(project_id)
                        .bind(user_id)
                        .fetch_one(&mut **tx)
                        .await?;
                    Ok((
                        Reply::detail(data, next_etag.to_string()),
                        AuditEvent::success("project.member.assign", "project", &project_str),
                    ))
                })
            },
        )
        .await
}

async fn apply_project_member_change(
    tx: &mut Transaction<'_, Postgres>,
    project_id: Uuid,
    user_id: Uuid,
    actor_user_id: &str,
    role: Option<&str>,
) -> Result<(), AccessError> {
    ensure_user_exists(tx, user_id).await?;
    if let Some(role) = role {
        let actor_uuid = Uuid::parse_str(actor_user_id).map_err(|_| Problem::not_found())?;
        sqlx::query(
            "INSERT INTO olp.project_members(project_id, user_id, role, added_by) \
             VALUES($1, $2, $3, $4) \
             ON CONFLICT(project_id, user_id) DO UPDATE SET role = excluded.role",
        )
        .bind(project_id)
        .bind(user_id)
        .bind(role)
        .bind(actor_uuid)
        .execute(&mut **tx)
        .await?;
        return Ok(());
    }
    let deleted =
        sqlx::query("DELETE FROM olp.project_members WHERE project_id = $1 AND user_id = $2")
            .bind(project_id)
            .bind(user_id)
            .execute(&mut **tx)
            .await?;
    if deleted.rows_affected() == 0 {
        return Err(Problem::not_found().into());
    }
    Ok(())
}

async fn ensure_user_exists(
    tx: &mut Transaction<'_, Postgres>,
    user_id: Uuid,
) -> Result<(), AccessError> {
    let exists: bool = sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM olp.users WHERE id = $1)")
        .bind(user_id)
        .fetch_one(&mut **tx)
        .await?;
    if !exists {
        return Err(Problem::not_found().into());
    }
    Ok(())
}

async fn ensure_project_has_manager(
    tx: &mut Transaction<'_, Postgres>,
    project_id: Uuid,
) -> Result<(), AccessError> {
    let has_manager: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.effective_project_members \
         WHERE project_id = $1 AND role = 'manager')",
    )
    .bind(project_id)
    .fetch_one(&mut **tx)
    .await?;
    if !has_manager {
        return Err(Problem::fail(
            409,
            "last_project_manager",
            "Keep at least one project manager.",
        )
        .into());
    }
    Ok(())
}

const fn empty_value_reply(status: StatusCode) -> Reply<Value> {
    Reply {
        status,
        body: None,
        etag: None,
        location: None,
        parent_mutation: None,
        csrf: None,
        cookies: Vec::new(),
        disable_html_escaping: false,
    }
}
