pub mod discovery;
pub mod document;
pub mod filter;
pub mod filter_eval;
pub mod filter_parse;
pub mod group_mappings;
pub mod groups;
pub mod management;
pub mod patch;
mod patch_apply;
pub mod projection;
pub mod resources;
pub mod sql_filter;
pub mod transport;
pub mod users;
pub mod write;

#[cfg(test)]
mod scim_test;

use std::sync::Arc;

use axum::body::Body;
use http::{HeaderMap, Method, Uri};
use olp_access::{
    AccessServer, BrowserPolicy, CsrfPolicy, ManagementRouter, PageCursor, PathParams, RequestMeta,
    RouteDecl, RouteOptions, RouterError, StrictJson,
};

pub use discovery::{
    ResourceType, SchemaAttribute, SchemaDef, SchemaExtensionRef, ScimAuthScheme, ScimBulkConfig,
    ScimFilterConfig, ScimListResponse, ScimMeta, ScimSupported, ServiceProviderConfig,
    resource_types_for, schemas_for, service_provider_config_for,
};
pub use document::{
    Document, ERROR_SCHEMA, GROUP_EXTENSION, GROUP_SCHEMA, LIST_SCHEMA, MAX_BODY, PATCH_SCHEMA,
    SCIM_MEDIA_TYPE, SEARCH_SCHEMA, ScimError, USER_EXTENSION, USER_SCHEMA,
    canonical_attribute_name, decode_document, format_weak_etag, is_multi_valued_complex,
    matches_if_match, name_subattributes, normalize_object, normalize_value, parse_etag,
    require_schema,
};
pub use filter::{
    AttributePath, CompareOp, CompareValue, FilterExpr, LogicalOp, PatchPath, bounded_expression,
    case_sensitive_attribute, defined_attribute, matches_core_schema, matches_value_filter_schema,
    path_parts,
};
pub use filter_eval::{evaluate_filter, select_matching_indices};
pub use filter_parse::{parse_filter, parse_path};
pub use group_mappings::{
    ScimGroupExtension, ScimGroupMapping, ScimGroupProjectRef, ScimProjectGrant,
    read_scim_group_mappings, touch_scim_groups_for_project,
};
pub use groups::{
    ParsedScimGroup, ScimStoredGroup, ScimUserExtension, bounded_scim_text, parse_scim_extension,
    validate_scim_role_scope,
};
pub use management::{GroupMappingRequest, ScimGroupSummary, store_scim_mapping};
pub use patch::{ValueSelector, apply_patch, apply_patch_with_selector};
pub use projection::{Projection, parse_projection, sort_path};
pub use resources::{
    parse_query_map, scim_list_window, scim_order_clause, scim_resource_schema,
    search_body_to_params,
};
pub use sql_filter::{SqlArg, SqlFilter};
pub use transport::{
    ScimErrorResponse, ScimReply, ScimTransportError, check_scim_content_type, render_scim_error,
    render_scim_reply, scim_failure_for, scim_failure_for_access,
};
pub use users::{
    ParsedScimUser, ScimEmailEntry, ScimStoredUser, ScimUserName, parse_scim_user_document,
    parse_scim_user_emails,
};

use crate::state::IdentityState;

fn scim_route_decl(method: Method, path: &str) -> RouteDecl {
    RouteDecl::secured(method, path)
        .with_csrf(CsrfPolicy::None)
        .with_options(
            RouteOptions::default()
                .with_max_body(MAX_BODY)
                .with_browser(BrowserPolicy::AnyOrigin),
        )
}

fn register_collection(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
    base_path: &str,
    is_group: bool,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let item_path = format!("{base_path}/{{scim_id}}");
    let search_path = format!("{base_path}/.search");

    let s = Arc::clone(state);
    let router = router.route_with(scim_route_decl(Method::GET, base_path), move |uri: Uri| {
        let s = Arc::clone(&s);
        async move { resources::handle_scim_list(s, uri, is_group).await }
    })?;

    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::POST, &search_path),
        move |headers: HeaderMap, body: Body| {
            let s = Arc::clone(&s);
            async move { resources::handle_scim_search(s, headers, body, is_group).await }
        },
    )?;

    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::POST, base_path),
        move |meta: RequestMeta, headers: HeaderMap, body: Body| {
            let s = Arc::clone(&s);
            async move { write::handle_scim_create(s, meta, headers, body, is_group).await }
        },
    )?;

    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::GET, &item_path),
        move |params: PathParams, uri: Uri| {
            let s = Arc::clone(&s);
            async move { resources::handle_scim_get(s, params, uri, is_group).await }
        },
    )?;

    let mut router = router;
    for method in [Method::PUT, Method::PATCH, Method::DELETE] {
        let s = Arc::clone(state);
        router =
            router.route_with(
                scim_route_decl(method, &item_path),
                move |meta: RequestMeta, params: PathParams, headers: HeaderMap, body: Body| {
                    let s = Arc::clone(&s);
                    async move {
                        write::handle_scim_write(s, meta, params, headers, body, is_group).await
                    }
                },
            )?;
    }
    Ok(router)
}

fn register_discovery(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::GET, "/scim/v2/ServiceProviderConfig"),
        move || {
            let s = Arc::clone(&s);
            async move { discovery::handle_service_provider_config(&s) }
        },
    )?;

    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::GET, "/scim/v2/Schemas"),
        move || {
            let s = Arc::clone(&s);
            async move { discovery::handle_schemas_list(&s) }
        },
    )?;

    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::GET, "/scim/v2/Schemas/{schema_id}"),
        move |params: PathParams| {
            let s = Arc::clone(&s);
            async move { discovery::handle_schema_get(&s, &params) }
        },
    )?;

    let s = Arc::clone(state);
    let router = router.route_with(
        scim_route_decl(Method::GET, "/scim/v2/ResourceTypes"),
        move || {
            let s = Arc::clone(&s);
            async move { discovery::handle_resource_types_list(&s) }
        },
    )?;

    let s = Arc::clone(state);
    router.route_with(
        scim_route_decl(Method::GET, "/scim/v2/ResourceTypes/{scim_type}"),
        move |params: PathParams| {
            let s = Arc::clone(&s);
            async move { discovery::handle_resource_type_get(&s, &params) }
        },
    )
}

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/scim/groups",
        move |page: PageCursor| {
            let s = Arc::clone(&s);
            async move { management::handle_scim_groups_list(s, page).await }
        },
    )?;

    let s = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/scim/groups/{scim_id}/mapping",
        move |meta: RequestMeta, params: PathParams, body: StrictJson<GroupMappingRequest>| {
            let s = Arc::clone(&s);
            async move { management::handle_scim_group_mapping(s, meta, params, body).await }
        },
    )?;

    let router = register_collection(router, state, "/scim/v2/Users", false)?;
    let router = register_collection(router, state, "/scim/v2/Groups", true)?;
    register_discovery(router, state)
}
