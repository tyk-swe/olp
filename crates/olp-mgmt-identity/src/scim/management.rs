use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, CursorPage, Operation, PageCursor, PathParams, Principal, RawReply,
    Reply, RequestMeta, StrictJson, advance_authority, check_if_match, unlocked,
};
use olp_domain::problem::{Problem, validate_text};
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::scim::document::SCIM_PROBLEM_CODE_PREFIX;
use crate::scim::group_mappings::ScimGroupExtension;
use crate::scim::groups::{
    ParsedScimGroup, normalize_scim_group_extension, reconcile_scim_users, save_scim_group,
};
use crate::shared::{ensure_usable_owner, keep_scim_managers, scim_managed_projects};
use crate::state::IdentityState;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ScimGroupSummary {
    pub id: String,
    pub display_name: String,
    pub external_id: Option<String>,
    pub mapping: ScimGroupExtension,
    pub etag: String,
    pub member_count: i64,
}

#[derive(Debug, Deserialize)]
pub struct GroupMappingRequest {
    pub mapping: Option<ScimGroupExtension>,
}

type GroupSummaryRow = (
    String,
    String,
    Option<String>,
    Json<ScimGroupExtension>,
    String,
    i64,
);

fn summary_from_row(row: GroupSummaryRow) -> ScimGroupSummary {
    ScimGroupSummary {
        id: row.0,
        display_name: row.1,
        external_id: row.2,
        mapping: row.3.0,
        etag: row.4,
        member_count: row.5,
    }
}

const GROUP_SUMMARY_SELECT_BY_ID: &str = "\
SELECT g.id::text, g.document->>'displayName', g.document->>'externalId', \
       COALESCE(NULLIF(g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group','null'::jsonb),'{}'::jsonb) || \
       jsonb_build_object('projects',COALESCE((SELECT jsonb_agg(jsonb_build_object('value',m.project_id,'role',m.role) ORDER BY m.project_id) \
       FROM olp.scim_group_projects m WHERE m.group_id=g.id),'[]'::jsonb)), \
       g.etag::text, \
       (SELECT count(*) FROM olp.scim_group_members m \
        JOIN olp.users u ON u.id = m.user_id \
        WHERE m.group_id = g.id AND u.role_management = 'provisioned') \
FROM olp.scim_groups g WHERE g.id = $1";

const GROUP_SUMMARY_SELECT_PAGE: &str = "\
SELECT g.id::text, g.document->>'displayName', g.document->>'externalId', \
       COALESCE(NULLIF(g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group','null'::jsonb),'{}'::jsonb) || \
       jsonb_build_object('projects',COALESCE((SELECT jsonb_agg(jsonb_build_object('value',m.project_id,'role',m.role) ORDER BY m.project_id) \
       FROM olp.scim_group_projects m WHERE m.group_id=g.id),'[]'::jsonb)), \
       g.etag::text, \
       (SELECT count(*) FROM olp.scim_group_members m \
        JOIN olp.users u ON u.id = m.user_id \
        WHERE m.group_id = g.id AND u.role_management = 'provisioned') \
FROM olp.scim_groups g WHERE g.id < $1 ORDER BY g.id DESC LIMIT $2";

async fn read_scim_group_summary<'e, E>(
    executor: E,
    id: Uuid,
) -> Result<ScimGroupSummary, AccessError>
where
    E: PgExecutor<'e>,
{
    let row: GroupSummaryRow = sqlx::query_as(GROUP_SUMMARY_SELECT_BY_ID)
        .bind(id)
        .fetch_one(executor)
        .await?;
    Ok(summary_from_row(row))
}

async fn read_scim_group_header<'e, E>(
    executor: E,
    id: Uuid,
) -> Result<(String, String, String), AccessError>
where
    E: PgExecutor<'e>,
{
    let row: (String, String, String) = sqlx::query_as(
        "SELECT g.document->>'displayName', COALESCE(g.document->>'externalId', ''), g.etag::text \
         FROM olp.scim_groups g WHERE g.id = $1",
    )
    .bind(id)
    .fetch_one(executor)
    .await?;
    Ok(row)
}

async fn read_provisioned_group_members<'e, E>(
    executor: E,
    id: Uuid,
) -> Result<Vec<Uuid>, AccessError>
where
    E: PgExecutor<'e>,
{
    let members: Vec<Uuid> = sqlx::query_scalar(
        "SELECT u.id FROM olp.scim_group_members m \
         JOIN olp.users u ON u.id = m.user_id \
         JOIN olp.scim_users su ON su.user_id = u.id \
         WHERE m.group_id = $1 AND su.deleted_at IS NULL AND u.role_management = 'provisioned' \
         ORDER BY u.id",
    )
    .bind(id)
    .fetch_all(executor)
    .await?;
    Ok(members)
}

pub async fn handle_scim_groups_list(
    state: Arc<IdentityState>,
    page: PageCursor,
) -> Result<Reply<CursorPage<ScimGroupSummary>>, AccessError> {
    let before = Uuid::parse_str(&page.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let rows: Vec<GroupSummaryRow> = sqlx::query_as(GROUP_SUMMARY_SELECT_PAGE)
        .bind(before)
        .bind(page.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    let items: Vec<ScimGroupSummary> = rows.into_iter().map(summary_from_row).collect();
    Ok(Reply::ok(CursorPage::from_rows(items, page.limit, |g| {
        g.id.clone()
    })))
}

pub async fn handle_scim_group_mapping(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    params: PathParams,
    StrictJson(input): StrictJson<GroupMappingRequest>,
) -> Result<RawReply, AccessError> {
    let id = params.uuid("scim_id")?;
    let Some(mapping) = input.mapping else {
        return Err(Problem::invalid("mapping", "Provide an explicit mapping object.").into());
    };
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    state
        .access()
        .transact(&meta, unlocked, move |tx, principal, ()| {
            Box::pin(async move {
                let (display_name, external_id, etag) =
                    read_scim_group_header(&mut **tx, id).await?;
                check_if_match(&meta_clone.headers, &etag)?;
                let members = read_provisioned_group_members(&mut **tx, id).await?;
                let extension = normalize_scim_group_extension(tx, mapping)
                    .await
                    .map_err(map_scim_validation_to_problem)?;
                let group = ParsedScimGroup {
                    display: display_name,
                    external: external_id,
                    extension,
                    members,
                };
                apply_group_mapping(
                    tx,
                    &meta_clone,
                    principal,
                    id,
                    &group,
                    false,
                    state_clone.access().local_login_disabled(),
                )
                .await?;
                let summary = read_scim_group_summary(&mut **tx, id).await?;
                let next_etag = summary.etag.clone();
                Ok((
                    Reply::detail(summary, next_etag),
                    AuditEvent::success("scim.group.mapping.update", "scim_group", id.to_string()),
                ))
            })
        })
        .await
}

pub async fn store_scim_mapping(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    principal: &Principal,
    name: &str,
    mapping: ScimGroupExtension,
    local_login_disabled: bool,
) -> Result<(), AccessError> {
    principal.authorize(Operation::Access)?;
    if validate_text("name", name, 100).is_err() {
        return Err(Problem::invalid(
            "scim_group_mappings",
            "Choose a nonempty group name up to 100 characters.",
        )
        .into());
    }
    let existing: Option<Uuid> = sqlx::query_scalar(
        "SELECT id FROM olp.scim_groups WHERE lower(document->>'displayName') = lower($1) FOR UPDATE",
    )
    .bind(name)
    .fetch_optional(&mut **tx)
    .await?;
    let extension = normalize_scim_group_extension(tx, mapping)
        .await
        .map_err(map_scim_validation_to_problem)?;
    let (id, group, create) = if let Some(id) = existing {
        let (display, external, _) = read_scim_group_header(&mut **tx, id).await?;
        let members = read_provisioned_group_members(&mut **tx, id).await?;
        (
            id,
            ParsedScimGroup {
                display,
                external,
                extension,
                members,
            },
            false,
        )
    } else {
        (
            Uuid::now_v7(),
            ParsedScimGroup {
                display: name.to_owned(),
                external: String::new(),
                extension,
                members: Vec::new(),
            },
            true,
        )
    };
    apply_group_mapping(
        tx,
        meta,
        principal,
        id,
        &group,
        create,
        local_login_disabled,
    )
    .await
}

async fn apply_group_mapping(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    principal: &Principal,
    id: Uuid,
    group: &ParsedScimGroup,
    create: bool,
    local_login_disabled: bool,
) -> Result<(), AccessError> {
    let managed = scim_managed_projects(tx).await?;
    let affected = save_scim_group(tx, id, group, create).await?;
    reconcile_scim_users(tx, meta, principal, &affected).await?;
    keep_scim_managers(tx, &managed).await?;
    ensure_usable_owner(tx, local_login_disabled).await?;
    let _ = advance_authority(tx).await?;
    Ok(())
}

fn map_scim_validation_to_problem(err: AccessError) -> AccessError {
    if let AccessError::Problem(problem) = &err
        && problem.code.starts_with(SCIM_PROBLEM_CODE_PREFIX)
        && problem.status == 400
    {
        return Problem::invalid("mapping", problem.detail.clone()).into();
    }
    err
}
