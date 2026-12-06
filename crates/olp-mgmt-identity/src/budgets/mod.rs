pub mod debits;
pub mod groups;
pub mod increases;
pub mod requests;
pub mod retirement;
pub mod targets;

use std::sync::Arc;

use http::{Method, Uri};
use olp_access::{
    AccessServer, AuthPrincipal, ManagementRouter, PageCursor, PathId, RequestMeta, RouterError,
    StrictJson,
};
use serde_json::Value;

use crate::state::IdentityState;

pub use debits::ExecutionDebitItem;
pub use groups::{
    BudgetGroupInput, BudgetGroupMutationResponse, CreateBudgetGroupResponse,
    apply_budget_group_patch, validate_and_normalize_budget_group, validate_budget_group_patch,
};
pub use increases::{CreateBudgetIncreaseInput, validate_increase_terms};
pub use requests::CreateIncreaseRequestInput;
pub use retirement::retire_budget_group;
pub use targets::{BudgetTarget, ResolvedTarget, cap_for_window, validate_budget_target};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = register_group_routes(router, state)?;
    let router = register_increase_routes(router, state)?;
    let router = register_request_routes(router, state)?;
    register_debit_routes(router, state)
}

fn register_group_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/budget-groups",
        move |principal: AuthPrincipal, cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { groups::list_budget_groups(s, principal, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/budget-groups",
        move |meta: RequestMeta, StrictJson(input): StrictJson<BudgetGroupInput>| {
            let s = Arc::clone(&s2);
            async move { groups::create_budget_group(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/budget-groups/{budget_group_id}",
        move |principal: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { groups::get_budget_group(s, principal, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/budget-groups/{budget_group_id}",
        move |meta: RequestMeta, PathId(id): PathId, StrictJson(patch): StrictJson<Value>| {
            let s = Arc::clone(&s4);
            async move { groups::update_budget_group(s, meta, id.as_uuid(), patch).await }
        },
    )?;
    let s5 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/budget-groups/{budget_group_id}",
        move |meta: RequestMeta, caller: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s5);
            async move { retirement::delete_budget_group(s, meta, caller, id.as_uuid()).await }
        },
    )
}

fn register_increase_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/budget-increases",
        move |principal: AuthPrincipal, cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { increases::list_budget_increases(s, principal, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/budget-increases",
        move |meta: RequestMeta, StrictJson(input): StrictJson<CreateBudgetIncreaseInput>| {
            let s = Arc::clone(&s2);
            async move { increases::create_budget_increase(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/budget-increases/{increase_id}",
        move |principal: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { increases::get_budget_increase(s, principal, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/budget-increases/{increase_id}",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s4);
            async move { increases::revoke_budget_increase(s, meta, id.as_uuid()).await }
        },
    )
}

fn register_request_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/budget-increase-requests",
        move |principal: AuthPrincipal, cursor: PageCursor| {
            let s = Arc::clone(&s1);
            async move { requests::list_increase_requests(s, principal, cursor).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/budget-increase-requests",
        move |meta: RequestMeta, StrictJson(input): StrictJson<CreateIncreaseRequestInput>| {
            let s = Arc::clone(&s2);
            async move { requests::create_increase_request(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/budget-increase-requests/{request_id}",
        move |principal: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { requests::get_increase_request(s, principal, id.as_uuid()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/budget-increase-requests/{request_id}/approve",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s4);
            async move { requests::approve_increase_request(s, meta, id.as_uuid()).await }
        },
    )?;
    let s5 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/budget-increase-requests/{request_id}/decline",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s5);
            async move { requests::decline_increase_request(s, meta, id.as_uuid()).await }
        },
    )
}

fn register_debit_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    router.route(
        Method::GET,
        "/api/v1/execution-debits",
        move |principal: AuthPrincipal, cursor: PageCursor, uri: Uri| {
            let s = Arc::clone(&s1);
            async move { debits::list_execution_debits(s, principal, cursor, uri).await }
        },
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use olp_access::AccessConfig;
    use olp_platform::egress::IdentityHttpClient;
    use olp_platform::secrets::{AuthKey, KeyRing};
    use sqlx::postgres::PgPoolOptions;

    use crate::state::IdentityConfig;

    fn test_state() -> (Arc<AccessServer>, Arc<IdentityState>) {
        let pool = PgPoolOptions::new()
            .connect_lazy("postgres://postgres:postgres@127.0.0.1:5432/olp")
            .expect("lazy pool");
        let installation = olp_domain::ids::new_uuid_v7();
        let auth = Arc::new(AuthKey::new(&[7_u8; 32], installation.clone()));
        let keys = Arc::new(KeyRing::from_raw_keys(1, &[(1, [9_u8; 32])]).expect("ring"));
        let server = Arc::new(AccessServer::new(AccessConfig {
            pool,
            installation,
            origin: "https://console.example.test".to_owned(),
            auth,
            keys,
            egress: None,
            client_ip: None,
            consume_recent: None,
            limits_enforced: true,
            local_login_disabled: false,
        }));
        let http = IdentityHttpClient::new().expect("http client");
        let state = Arc::new(IdentityState::new(IdentityConfig::new(
            Arc::clone(&server),
            http,
        )));
        (server, state)
    }

    #[tokio::test]
    async fn registers_all_fifteen_budget_contract_routes() {
        let (server, state) = test_state();
        let router = ManagementRouter::new(server).expect("router");
        let before = router.registered_patterns().len();
        let router = register(router, &state).expect("register budgets");
        assert_eq!(router.registered_patterns().len() - before, 15);
        for pattern in [
            "GET /api/v1/budget-groups",
            "POST /api/v1/budget-groups",
            "GET /api/v1/budget-groups/{budget_group_id}",
            "PATCH /api/v1/budget-groups/{budget_group_id}",
            "DELETE /api/v1/budget-groups/{budget_group_id}",
            "GET /api/v1/budget-increases",
            "POST /api/v1/budget-increases",
            "GET /api/v1/budget-increases/{increase_id}",
            "DELETE /api/v1/budget-increases/{increase_id}",
            "GET /api/v1/budget-increase-requests",
            "POST /api/v1/budget-increase-requests",
            "GET /api/v1/budget-increase-requests/{request_id}",
            "POST /api/v1/budget-increase-requests/{request_id}/approve",
            "POST /api/v1/budget-increase-requests/{request_id}/decline",
            "GET /api/v1/execution-debits",
        ] {
            assert!(
                router.registered_patterns().contains(pattern),
                "missing route {pattern}"
            );
        }
    }
}
