use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, CursorPage, PageCursor, ProjectAccess, RawReply, Reply,
    RequestMeta, advance_authority, check_if_match,
};
use olp_domain::problem::Problem;
use olp_platform::database::{is_foreign_key_violation, is_unique_violation};
use serde::Serialize;
use serde_json::{Map, Value};
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::state::IdentityState;

use super::orgs::verify_organization_project;
use super::validation::{NameInput, page_by_key, validate_project_name};

const LIST_PROJECTS_SQL: &str = "\
SELECT jsonb_build_object( \
    'organization_id', p.organization_id, 'id', p.id, 'name', p.name, 'etag', p.etag, \
    'created_by', p.created_by, 'created_by_email', u.email, \
    'created_at', p.created_at, 'updated_at', p.updated_at, \
    'member_count', (SELECT count(*) FROM olp.project_members m WHERE m.project_id = p.id) \
) \
FROM olp.projects p JOIN olp.users u ON u.id = p.created_by \
WHERE p.id < $1 AND ($3::uuid IS NULL OR p.organization_id = $3) \
ORDER BY p.id DESC LIMIT $2";

const GET_PROJECT_SQL: &str = "\
SELECT jsonb_build_object( \
    'organization_id', p.organization_id, 'id', p.id, 'name', p.name, 'etag', p.etag, \
    'created_by', p.created_by, 'created_by_email', u.email, \
    'created_at', p.created_at, 'updated_at', p.updated_at, \
    'member_count', (SELECT count(*) FROM olp.project_members m WHERE m.project_id = p.id) \
), p.etag::text \
FROM olp.projects p JOIN olp.users u ON u.id = p.created_by \
WHERE p.id = $1";

const READ_PROJECT_SQL: &str = "\
SELECT jsonb_build_object( \
    'organization_id', p.organization_id, 'id', p.id, 'name', p.name, 'etag', p.etag, \
    'created_by', p.created_by, 'created_by_email', u.email, \
    'created_at', p.created_at, 'updated_at', p.updated_at, \
    'member_count', (SELECT count(*) FROM olp.project_members m WHERE m.project_id = p.id) \
) \
FROM olp.projects p JOIN olp.users u ON u.id = p.created_by \
WHERE p.id = $1";

#[derive(Serialize)]
struct DeleteProjectKey {
    project_id: String,
}

fn map_project_name_err(err: sqlx::Error) -> AccessError {
    if is_unique_violation(&err, &["projects_name"]) {
        Problem::fail(
            409,
            "project_name_taken",
            "A project with this name already exists.",
        )
        .into()
    } else {
        err.into()
    }
}

pub async fn create_project_row(
    tx: &mut Transaction<'_, Postgres>,
    name: &str,
    creator: &str,
) -> Result<(String, String), AccessError> {
    let id = Uuid::now_v7();
    let etag = Uuid::now_v7();
    let creator_uuid = Uuid::parse_str(creator).map_err(|_| Problem::not_found())?;
    sqlx::query("INSERT INTO olp.projects(id, name, etag, created_by) VALUES($1, $2, $3, $4)")
        .bind(id)
        .bind(name)
        .bind(etag)
        .bind(creator_uuid)
        .execute(&mut **tx)
        .await
        .map_err(map_project_name_err)?;
    sqlx::query(
        "INSERT INTO olp.project_members(project_id, user_id, role, added_by) \
         VALUES($1, $2, 'manager', $3)",
    )
    .bind(id)
    .bind(creator_uuid)
    .bind(creator_uuid)
    .execute(&mut **tx)
    .await?;
    Ok((id.to_string(), etag.to_string()))
}

pub async fn create_project_in_organization(
    tx: &mut Transaction<'_, Postgres>,
    name: &str,
    creator: &str,
    organization: Option<Uuid>,
) -> Result<(String, String), AccessError> {
    let Some(org_uuid) = organization else {
        return create_project_row(tx, name, creator).await;
    };
    let id = Uuid::now_v7();
    let etag = Uuid::now_v7();
    let creator_uuid = Uuid::parse_str(creator).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.projects(id, name, etag, created_by, organization_id) \
         VALUES($1, $2, $3, $4, $5)",
    )
    .bind(id)
    .bind(name)
    .bind(etag)
    .bind(creator_uuid)
    .bind(org_uuid)
    .execute(&mut **tx)
    .await
    .map_err(map_project_name_err)?;
    advance_authority(tx).await?;
    Ok((id.to_string(), etag.to_string()))
}

pub(crate) async fn lock_project_etag(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<String, AccessError> {
    let etag: String =
        sqlx::query_scalar("SELECT etag::text FROM olp.projects WHERE id = $1 FOR UPDATE")
            .bind(id)
            .fetch_one(&mut **tx)
            .await?;
    Ok(etag)
}

pub(crate) async fn list_projects(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
    org_raw: Option<String>,
) -> Result<Reply<CursorPage<Map<String, Value>>>, AccessError> {
    let org_uuid = verify_organization_project(
        state.access().pool(),
        &principal,
        org_raw.as_deref(),
        None,
        ProjectAccess::View,
    )
    .await?;
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<Value> = sqlx::query_scalar(LIST_PROJECTS_SQL)
        .bind(before)
        .bind(cursor.query_limit_plus_one())
        .bind(org_uuid)
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(page_by_key(rows, cursor.limit, "id")?))
}

pub(crate) async fn get_project(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
    org_raw: Option<String>,
) -> Result<Reply<Value>, AccessError> {
    let _ = verify_organization_project(
        state.access().pool(),
        &principal,
        org_raw.as_deref(),
        Some(project_id),
        ProjectAccess::View,
    )
    .await?;
    let (data, etag): (Value, String) = sqlx::query_as(GET_PROJECT_SQL)
        .bind(project_id)
        .fetch_one(state.access().pool())
        .await?;
    Ok(Reply::detail(data, etag))
}

pub(crate) async fn create_project_handler(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: NameInput,
    org_raw: Option<String>,
) -> Result<RawReply, AccessError> {
    let raw_name = input.name.clone();
    state
        .access()
        .mutate(
            &meta,
            &input,
            move |tx, principal| {
                Box::pin(async move {
                    verify_organization_project(
                        &mut **tx,
                        principal,
                        org_raw.as_deref(),
                        None,
                        ProjectAccess::Change,
                    )
                    .await
                })
            },
            move |tx, principal, org_uuid| {
                Box::pin(async move {
                    let name = validate_project_name(&raw_name)?;
                    let (id, etag) =
                        create_project_in_organization(tx, &name, principal.user_id(), org_uuid)
                            .await?;
                    let id_uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
                    let data: Value = sqlx::query_scalar(READ_PROJECT_SQL)
                        .bind(id_uuid)
                        .fetch_one(&mut **tx)
                        .await?;
                    let reply = Reply::created(data)
                        .with_etag(etag)
                        .with_location(format!("/api/v1/projects/{id}"));
                    Ok((reply, AuditEvent::success("project.create", "project", &id)))
                })
            },
        )
        .await
}

pub(crate) async fn update_project(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    input: NameInput,
    org_raw: Option<String>,
) -> Result<RawReply, AccessError> {
    let name = validate_project_name(&input.name)?;
    let id_str = project_id.to_string();
    let headers = meta.headers.clone();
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
            move |tx, _principal, etag| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    let next_etag = Uuid::now_v7();
                    sqlx::query(
                        "UPDATE olp.projects SET name = $2, etag = $3, updated_at = now() \
                         WHERE id = $1",
                    )
                    .bind(project_id)
                    .bind(&name)
                    .bind(next_etag)
                    .execute(&mut **tx)
                    .await
                    .map_err(map_project_name_err)?;
                    let data: Value = sqlx::query_scalar(READ_PROJECT_SQL)
                        .bind(project_id)
                        .fetch_one(&mut **tx)
                        .await?;
                    Ok((
                        Reply::detail(data, next_etag.to_string()),
                        AuditEvent::success("project.update", "project", &id_str),
                    ))
                })
            },
        )
        .await
}

pub(crate) async fn delete_project(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
) -> Result<RawReply, AccessError> {
    let id_str = project_id.to_string();
    let key = DeleteProjectKey {
        project_id: id_str.clone(),
    };
    let headers = meta.headers.clone();
    state
        .access()
        .remove(
            &meta,
            &key,
            move |tx, _principal| Box::pin(async move { lock_project_etag(tx, project_id).await }),
            move |tx, _principal, etag| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    ensure_project_unused(tx, project_id).await?;
                    sqlx::query(
                        "UPDATE olp.scim_groups g SET etag = uuidv7(), updated_at = now() \
                         WHERE EXISTS(SELECT 1 FROM olp.scim_group_projects m \
                                      WHERE m.group_id = g.id AND m.project_id = $1)",
                    )
                    .bind(project_id)
                    .execute(&mut **tx)
                    .await?;
                    sqlx::query("DELETE FROM olp.projects WHERE id = $1")
                        .bind(project_id)
                        .execute(&mut **tx)
                        .await
                        .map_err(|err| {
                            if is_foreign_key_violation(&err, &[]) {
                                project_in_use_problem().into()
                            } else {
                                AccessError::from(err)
                            }
                        })?;
                    advance_authority(tx).await?;
                    Ok((
                        Reply::no_content(),
                        AuditEvent::success("project.delete", "project", &id_str),
                    ))
                })
            },
        )
        .await
}

async fn ensure_project_unused(
    tx: &mut Transaction<'_, Postgres>,
    project_id: Uuid,
) -> Result<(), AccessError> {
    let used: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.providers WHERE project_id = $1) \
             OR EXISTS(SELECT 1 FROM olp.routes WHERE project_id = $1) \
             OR EXISTS(SELECT 1 FROM olp.route_drafts WHERE project_id = $1) \
             OR EXISTS(SELECT 1 FROM olp.api_keys WHERE project_id = $1)",
    )
    .bind(project_id)
    .fetch_one(&mut **tx)
    .await?;
    if used {
        return Err(project_in_use_problem().into());
    }
    Ok(())
}

fn project_in_use_problem() -> Problem {
    Problem::fail(
        409,
        "project_in_use",
        "Project still has resources or retained accounting history.",
    )
}
