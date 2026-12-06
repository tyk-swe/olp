use std::sync::Arc;

use olp_access::{
    AccessError, AuditEvent, AuthPrincipal, ProjectAccess, RawReply, Reply, RequestMeta,
    advance_authority, check_if_match,
};
use olp_domain::authority::{RouteGroups, validate_route_groups};
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use sqlx::PgExecutor;
use sqlx::types::Json;
use uuid::Uuid;

use crate::state::IdentityState;

use super::policies::{Policies, read_policies, write_policies};

const VALIDATE_ROUTE_REFERENCES_SQL: &str = "\
SELECT EXISTS( \
    SELECT 1 FROM ( \
        SELECT slug, project_id FROM olp.routes \
        UNION ALL \
        SELECT slug, project_id FROM olp.code_routes \
    ) r \
    WHERE slug = ANY($1::text[]) AND project_id IS DISTINCT FROM $2::uuid \
)";

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PutRouteGroupsInput {
    #[serde(default)]
    pub groups: Option<RouteGroups>,
}

#[derive(Debug, Serialize)]
pub(crate) struct RouteGroupsReply {
    pub groups: RouteGroups,
    pub etag: String,
}

pub fn validate_route_groups_input(groups: Option<&RouteGroups>) -> Result<&RouteGroups, Problem> {
    let Some(groups) = groups else {
        return Err(Problem::invalid(
            "groups",
            "Provide the group map; an empty object removes all groups.",
        ));
    };
    validate_route_groups(groups)?;
    Ok(groups)
}

pub async fn validate_route_references<'e, E>(
    executor: E,
    routes: &[String],
    project_id: Option<&str>,
) -> Result<(), AccessError>
where
    E: PgExecutor<'e>,
{
    if routes.is_empty() {
        return Ok(());
    }
    let project_uuid = project_id
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    let mismatched: bool = sqlx::query_scalar(VALIDATE_ROUTE_REFERENCES_SQL)
        .bind(routes)
        .bind(project_uuid)
        .fetch_one(executor)
        .await?;
    if mismatched {
        return Err(Problem::invalid(
            "allowed_routes",
            "Allowed routes must belong to the key's project.",
        )
        .into());
    }
    Ok(())
}

pub(crate) async fn get_project_route_groups(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    project_id: Uuid,
) -> Result<Reply<RouteGroupsReply>, AccessError> {
    let id_str = project_id.to_string();
    principal.require_project(Some(&id_str), ProjectAccess::View)?;
    let (Json(groups), etag): (Json<RouteGroups>, String) =
        sqlx::query_as("SELECT route_groups, etag::text FROM olp.projects WHERE id = $1")
            .bind(project_id)
            .fetch_one(state.access().pool())
            .await?;
    Ok(Reply::detail(
        RouteGroupsReply {
            groups,
            etag: etag.clone(),
        },
        etag,
    ))
}

pub(crate) async fn put_project_route_groups(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    project_id: Uuid,
    input: PutRouteGroupsInput,
) -> Result<RawReply, AccessError> {
    let groups = validate_route_groups_input(input.groups.as_ref())?.clone();
    let id_str = project_id.to_string();
    let id_for_lock = id_str.clone();
    let headers = meta.headers.clone();
    state
        .access()
        .transact(
            &meta,
            move |tx, principal| {
                Box::pin(async move {
                    principal.require_project(Some(&id_for_lock), ProjectAccess::Change)?;
                    read_policies(tx, &id_for_lock).await
                })
            },
            move |tx, _principal, (current, etag)| {
                Box::pin(async move {
                    check_if_match(&headers, &etag)?;
                    for routes in groups.values() {
                        validate_route_references(&mut **tx, routes, Some(&id_str)).await?;
                    }
                    let next_etag = write_policies(
                        tx,
                        &id_str,
                        &Policies {
                            route_groups: groups.clone(),
                            ..current
                        },
                    )
                    .await?;
                    advance_authority(tx).await?;
                    Ok((
                        Reply::detail(
                            RouteGroupsReply {
                                groups,
                                etag: next_etag.clone(),
                            },
                            next_etag,
                        ),
                        AuditEvent::success("project.route_groups.update", "project", &id_str),
                    ))
                })
            },
        )
        .await
}
