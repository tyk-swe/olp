use std::sync::Arc;

use axum::extract::Path;
use http::Method;
use olp_access::{
    AccessError, AccessServer, AuthPrincipal, ManagementRouter, PageCursor, PathId, PathParams,
    RequestMeta, RouterError, StrictJson,
};
use uuid::Uuid;

use crate::state::IdentityState;

use super::aggregate_budgets::{self, BudgetScope};
use super::validation::{NameInput, RawPolicyBody, RoleInput};
use super::{crud, members, orgs};

pub(crate) fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = register_org_crud_and_members(router, state)?;
    let router = register_org_budget_routes(router, state)?;
    register_org_project_routes(router, state)
}

fn register_org_crud_and_members(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations",
        move |p: AuthPrincipal, cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { orgs::list_organizations(s, p, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/organizations",
        move |meta: RequestMeta, StrictJson(input): StrictJson<NameInput>| {
            let s = Arc::clone(&s2);
            async move { orgs::create_organization_handler(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations/{organization_id}",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { orgs::get_organization(s, p, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/organizations/{organization_id}",
        move |meta: RequestMeta, PathId(id): PathId, StrictJson(input): StrictJson<NameInput>| {
            let s = Arc::clone(&s4);
            async move { orgs::update_organization(s, meta, id.as_uuid(), input).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations/{organization_id}/members",
        move |p: AuthPrincipal, PathId(id): PathId, cursor: PageCursor| {
            let s = Arc::clone(&s5);
            async move { members::list_organization_members(s, p, id.as_uuid(), cursor).await }
        },
    )?;
    let s6 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/organizations/{organization_id}/members/{user_id}",
        move |meta: RequestMeta, params: PathParams, StrictJson(input): StrictJson<RoleInput>| {
            let s = Arc::clone(&s6);
            async move {
                let org_id = params.uuid("organization_id")?;
                let user_id = params.uuid("user_id")?;
                members::put_organization_member(s, meta, org_id, user_id, input).await
            }
        },
    )?;
    let s7 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/organizations/{organization_id}/members/{user_id}",
        move |meta: RequestMeta, params: PathParams| {
            let s = Arc::clone(&s7);
            async move {
                let org_id = params.uuid("organization_id")?;
                let user_id = params.uuid("user_id")?;
                members::delete_organization_member(s, meta, org_id, user_id).await
            }
        },
    )
}

fn register_org_budget_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations/{organization_id}/budget",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s1);
            async move {
                aggregate_budgets::get_aggregate_budget(
                    s,
                    p,
                    BudgetScope::Organization(id.as_uuid()),
                )
                .await
            }
        },
    )?;
    let s2 = Arc::clone(state);
    router.route(
        Method::PUT,
        "/api/v1/organizations/{organization_id}/budget",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(body): StrictJson<RawPolicyBody>| {
            let s = Arc::clone(&s2);
            async move {
                aggregate_budgets::put_aggregate_budget(
                    s,
                    meta,
                    BudgetScope::Organization(id.as_uuid()),
                    body,
                )
                .await
            }
        },
    )
}

fn register_org_project_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations/{organization_id}/projects",
        move |p: AuthPrincipal, Path(org_raw): Path<String>, cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { crud::list_projects(s, p, cursor, Some(org_raw)).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/organizations/{organization_id}/projects",
        move |meta: RequestMeta,
              Path(org_raw): Path<String>,
              StrictJson(input): StrictJson<NameInput>| {
            let s = Arc::clone(&s2);
            async move { crud::create_project_handler(s, meta, input, Some(org_raw)).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations/{organization_id}/projects/{project_id}",
        move |p: AuthPrincipal, params: PathParams| {
            let s = Arc::clone(&s3);
            async move {
                let project_id = params.uuid("project_id")?;
                let org_raw = params.get("organization_id").map(str::to_owned);
                crud::get_project(s, p, project_id, org_raw).await
            }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/organizations/{organization_id}/projects/{project_id}",
        move |meta: RequestMeta, params: PathParams, StrictJson(input): StrictJson<NameInput>| {
            let s = Arc::clone(&s4);
            async move {
                let project_id = params.uuid("project_id")?;
                let org_raw = params.get("organization_id").map(str::to_owned);
                crud::update_project(s, meta, project_id, input, org_raw).await
            }
        },
    )?;
    let s5 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/organizations/{organization_id}/projects/{project_id}/members",
        move |p: AuthPrincipal, params: PathParams, cursor: PageCursor| {
            let s = Arc::clone(&s5);
            async move {
                let project_id = params.uuid("project_id")?;
                let org_raw = params.get("organization_id").map(str::to_owned);
                members::list_project_members(s, p, project_id, cursor, org_raw).await
            }
        },
    )?;
    let s6 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}",
        move |meta: RequestMeta, params: PathParams, StrictJson(input): StrictJson<RoleInput>| {
            let s = Arc::clone(&s6);
            async move {
                let (project_id, user_id, org_raw) = parse_org_project_member_params(&params)?;
                members::put_project_member(s, meta, project_id, user_id, input, org_raw).await
            }
        },
    )?;
    let s7 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}",
        move |meta: RequestMeta, params: PathParams| {
            let s = Arc::clone(&s7);
            async move {
                let (project_id, user_id, org_raw) = parse_org_project_member_params(&params)?;
                members::delete_project_member(s, meta, project_id, user_id, org_raw).await
            }
        },
    )
}

fn parse_org_project_member_params(
    params: &PathParams,
) -> Result<(Uuid, Uuid, Option<String>), AccessError> {
    let project_id = params.uuid("project_id")?;
    let user_id = params.uuid("user_id")?;
    let org_raw = params.get("organization_id").map(str::to_owned);
    Ok((project_id, user_id, org_raw))
}
