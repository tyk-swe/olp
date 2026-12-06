use std::sync::Arc;

use http::Method;
use olp_access::{
    AccessServer, AuthPrincipal, ManagementRouter, PageCursor, PathId, PathParams, RequestMeta,
    RouterError, StrictJson,
};

use crate::state::IdentityState;

use super::aggregate_budgets::{self, BudgetScope};
use super::attribution_budgets::{self, PutAttributionBudgetsInput};
use super::limit_templates::{self, PutLimitTemplatesInput};
use super::route_groups::{self, PutRouteGroupsInput};
use super::validation::{NameInput, RawPolicyBody, RoleInput};
use super::{attribution_policy, crud, end_user_policy, members};

pub(crate) fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = register_project_crud_routes(router, state)?;
    let router = register_template_and_group_routes(router, state)?;
    let router = register_budget_routes(router, state)?;
    register_policy_routes(router, state)
}

fn register_project_crud_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects",
        move |p: AuthPrincipal, cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { crud::list_projects(s, p, cursor, None).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/projects",
        move |meta: RequestMeta, StrictJson(input): StrictJson<NameInput>| {
            let s = Arc::clone(&s2);
            async move { crud::create_project_handler(s, meta, input, None).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/project-memberships",
        move |p: AuthPrincipal| {
            let s = Arc::clone(&s3);
            async move { members::list_project_memberships(s, p).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects/{project_id}",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s4);
            async move { crud::get_project(s, p, id.as_uuid(), None).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/projects/{project_id}",
        move |meta: RequestMeta, PathId(id): PathId, StrictJson(input): StrictJson<NameInput>| {
            let s = Arc::clone(&s5);
            async move { crud::update_project(s, meta, id.as_uuid(), input, None).await }
        },
    )?;
    let s6 = Arc::clone(state);
    let router = router.route(
        Method::DELETE,
        "/api/v1/projects/{project_id}",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s6);
            async move { crud::delete_project(s, meta, id.as_uuid()).await }
        },
    )?;
    let s7 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects/{project_id}/members",
        move |p: AuthPrincipal, PathId(id): PathId, cursor: PageCursor| {
            let s = Arc::clone(&s7);
            async move { members::list_project_members(s, p, id.as_uuid(), cursor, None).await }
        },
    )?;
    let s8 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/members/{user_id}",
        move |meta: RequestMeta, params: PathParams, StrictJson(input): StrictJson<RoleInput>| {
            let s = Arc::clone(&s8);
            async move {
                let project_id = params.uuid("project_id")?;
                let user_id = params.uuid("user_id")?;
                members::put_project_member(s, meta, project_id, user_id, input, None).await
            }
        },
    )?;
    let s9 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/projects/{project_id}/members/{user_id}",
        move |meta: RequestMeta, params: PathParams| {
            let s = Arc::clone(&s9);
            async move {
                let project_id = params.uuid("project_id")?;
                let user_id = params.uuid("user_id")?;
                members::delete_project_member(s, meta, project_id, user_id, None).await
            }
        },
    )
}

fn register_template_and_group_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects/{project_id}/limit-templates",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s1);
            async move { limit_templates::get_project_limit_templates(s, p, id.as_uuid()).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/limit-templates",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(input): StrictJson<PutLimitTemplatesInput>| {
            let s = Arc::clone(&s2);
            async move {
                limit_templates::put_project_limit_templates(s, meta, id.as_uuid(), input).await
            }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects/{project_id}/route-groups",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { route_groups::get_project_route_groups(s, p, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/route-groups",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(input): StrictJson<PutRouteGroupsInput>| {
            let s = Arc::clone(&s4);
            async move { route_groups::put_project_route_groups(s, meta, id.as_uuid(), input).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let router =
        router.route(
            Method::GET,
            "/api/v1/projects/{project_id}/attribution-budgets",
            move |p: AuthPrincipal, PathId(id): PathId| {
                let s = Arc::clone(&s5);
                async move {
                    attribution_budgets::get_project_attribution_budgets(s, p, id.as_uuid()).await
                }
            },
        )?;
    let s6 = Arc::clone(state);
    router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/attribution-budgets",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(input): StrictJson<PutAttributionBudgetsInput>| {
            let s = Arc::clone(&s6);
            async move {
                attribution_budgets::put_project_attribution_budgets(s, meta, id.as_uuid(), input)
                    .await
            }
        },
    )
}

fn register_budget_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects/{project_id}/budget",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s1);
            async move {
                aggregate_budgets::get_aggregate_budget(s, p, BudgetScope::Project(id.as_uuid()))
                    .await
            }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/budget",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(body): StrictJson<RawPolicyBody>| {
            let s = Arc::clone(&s2);
            async move {
                aggregate_budgets::put_aggregate_budget(
                    s,
                    meta,
                    BudgetScope::Project(id.as_uuid()),
                    body,
                )
                .await
            }
        },
    )?;
    let s3 = Arc::clone(state);
    let router =
        router.route(
            Method::GET,
            "/api/v1/budgets/installation",
            move |p: AuthPrincipal| {
                let s = Arc::clone(&s3);
                async move {
                    aggregate_budgets::get_aggregate_budget(s, p, BudgetScope::Installation).await
                }
            },
        )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::PUT,
        "/api/v1/budgets/installation",
        move |meta: RequestMeta, StrictJson(body): StrictJson<RawPolicyBody>| {
            let s = Arc::clone(&s4);
            async move {
                aggregate_budgets::put_aggregate_budget(s, meta, BudgetScope::Installation, body)
                    .await
            }
        },
    )
}

fn register_policy_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router =
        router.route(
            Method::GET,
            "/api/v1/projects/{project_id}/attribution-policy",
            move |p: AuthPrincipal, PathId(id): PathId| {
                let s = Arc::clone(&s1);
                async move {
                    attribution_policy::get_project_attribution_policy(s, p, id.as_uuid()).await
                }
            },
        )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/attribution-policy",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(body): StrictJson<RawPolicyBody>| {
            let s = Arc::clone(&s2);
            async move {
                attribution_policy::put_project_attribution_policy(s, meta, id.as_uuid(), body)
                    .await
            }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/projects/{project_id}/end-user-policy",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { end_user_policy::get_project_end_user_policy(s, p, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::PUT,
        "/api/v1/projects/{project_id}/end-user-policy",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(body): StrictJson<RawPolicyBody>| {
            let s = Arc::clone(&s4);
            async move {
                end_user_policy::put_project_end_user_policy(s, meta, id.as_uuid(), body).await
            }
        },
    )
}
