pub mod list;
pub mod observations;
pub mod pause;
pub mod policy;
pub mod refs;
pub mod rotate;
pub mod writes;

use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::RawQuery;
use http::Method;
use olp_access::{
    AccessServer, AuthPrincipal, ManagementRouter, PageCursor, PathId, RequestMeta, RouterError,
    StrictJson,
};
use serde_json::{Map, Value};
use sqlx::PgPool;

use crate::state::IdentityState;

pub use list::{
    EndUserLookupInput, EndUserLookupReply, NamedKey, StoredKeySummary, WorkloadSubject,
    enroll_workload_key, project_key_usable, read_api_key, read_keys_named, set_etag,
    workload_key_id,
};
pub use observations::OverlapRecorder;
pub use pause::{PauseReplica, pause_enforced};
pub use policy::{
    KeyInput, StoredKeyPolicy, generate_api_key_secret, validate_and_normalize_key,
    validate_key_cidrs, validate_resource_allowlist,
};
pub use refs::{
    added_key_agent_resources, check_budget_group, check_key_agent_resources,
    check_route_group_names,
};
pub use rotate::decode_rotation_body;
pub use writes::validate_key_patch;

pub async fn expire_key_overlaps(pool: &PgPool) -> Result<(), sqlx::Error> {
    sqlx::query(
        "DELETE FROM olp.api_key_overlaps WHERE expires_at <= now() \
         OR api_key_id IN (SELECT id FROM olp.api_keys WHERE revoked_at IS NOT NULL)",
    )
    .execute(pool)
    .await?;
    Ok(())
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = register_read_routes(router, state)?;
    register_write_routes(router, state)
}

fn register_read_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/api-keys",
        move |p: AuthPrincipal, cursor: PageCursor, query: RawQuery| {
            let s = Arc::clone(&s1);
            async move { list::list_api_keys(s, p, cursor, query).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/api-keys/{api_key_id}",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s2);
            async move { list::get_api_key(s, p, id.to_string()).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/api-keys/{api_key_id}/pause-rollout",
        move |p: AuthPrincipal, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { pause::pause_rollout(s, p, id.to_string()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/api-keys/{api_key_id}/end-user",
        move |p: AuthPrincipal,
              PathId(id): PathId,
              StrictJson(input): StrictJson<EndUserLookupInput>| {
            let s = Arc::clone(&s4);
            async move { list::lookup_end_user(s, p, id.to_string(), input).await }
        },
    )
}

fn register_write_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/api-keys",
        move |meta: RequestMeta, StrictJson(input): StrictJson<KeyInput>| {
            let s = Arc::clone(&s1);
            async move { writes::create_api_key(s, meta, input).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::PATCH,
        "/api/v1/api-keys/{api_key_id}",
        move |meta: RequestMeta,
              PathId(id): PathId,
              StrictJson(patch): StrictJson<Option<Map<String, Value>>>| {
            let s = Arc::clone(&s2);
            async move { writes::update_api_key(s, meta, id.to_string(), patch).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/api-keys/{api_key_id}/revoke",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s3);
            async move { writes::revoke_api_key(s, meta, id.to_string()).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/api-keys/{api_key_id}/rotate",
        move |meta: RequestMeta, PathId(id): PathId, body: Bytes| {
            let s = Arc::clone(&s4);
            async move { rotate::rotate_api_key(s, meta, id.to_string(), body).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/api-keys/{api_key_id}/pause",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s5);
            async move { pause::pause_api_key(s, meta, id.to_string()).await }
        },
    )?;
    let s6 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/api-keys/{api_key_id}/resume",
        move |meta: RequestMeta, PathId(id): PathId| {
            let s = Arc::clone(&s6);
            async move { pause::resume_api_key(s, meta, id.to_string()).await }
        },
    )
}
