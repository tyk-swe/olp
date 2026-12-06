pub mod begin;
pub mod callback;
pub mod config;
pub mod discovery;
pub mod identities;
pub mod jwt;
pub mod outcomes;

use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::RawQuery;
use http::Method;
use olp_access::{
    AccessServer, AuthPrincipal, BrowserPolicy, ManagementRouter, PathId, RequestMeta,
    RouteOptions, RouterError, StrictJson,
};

use crate::state::IdentityState;

pub use begin::OidcFlow;
pub use callback::oidc_failure_redirect;
pub use config::{
    OidcAuthStyle, OidcConfigInput, OidcConfiguration, OidcDiscoveryMetadata, OidcRoleClaims,
    normalize_oidc_config_input, normalize_oidc_scopes, oidc_discovery_binding,
    select_oidc_auth_style,
};
pub use identities::{
    OidcIdentitiesResponse, OidcIdentityItem, mapped_role, oidc_sign_in_role,
    usable_oidc_identities, usable_oidc_owner,
};
pub use jwt::{
    AuthorizationUrlParams, VerifiedOidcIdentity, build_authorization_url,
    decode_oidc_verified_claims, generate_pkce_verifier, pkce_s256_challenge,
    verify_id_token_with_jwks, verify_oidc_auth_time,
};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.public(
        Method::GET,
        "/api/v1/oidc/login",
        RouteOptions::default(),
        move |meta: RequestMeta, raw: RawQuery| {
            let s = Arc::clone(&s1);
            async move { begin::begin_oidc_login_get(s, meta, raw).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let router = router.public(
        Method::POST,
        "/api/v1/oidc/login",
        RouteOptions::default(),
        move |meta: RequestMeta, body: Bytes| {
            let s = Arc::clone(&s2);
            async move { begin::begin_oidc_login_post(s, meta, body).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.public(
        Method::GET,
        "/api/v1/oidc/callback",
        RouteOptions::default().with_browser(BrowserPolicy::CrossSiteNavigation),
        move |meta: RequestMeta, raw: RawQuery| {
            let s = Arc::clone(&s3);
            async move { callback::oidc_callback(s, meta, raw).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(Method::GET, "/api/v1/oidc/configuration", move || {
        let s = Arc::clone(&s4);
        async move { discovery::get_configuration(s).await }
    })?;
    let s5 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/oidc/configuration",
        move |meta: RequestMeta, StrictJson(input): StrictJson<OidcConfigInput>| {
            let s = Arc::clone(&s5);
            async move { discovery::put_configuration(s, meta, input).await }
        },
    )?;
    let s6 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/oidc/link",
        move |meta: RequestMeta, body: Bytes| {
            let s = Arc::clone(&s6);
            async move { begin::begin_oidc_link(s, meta, body).await }
        },
    )?;
    let s7 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/oidc/reauthenticate",
        move |meta: RequestMeta, body: Bytes| {
            let s = Arc::clone(&s7);
            async move { begin::begin_oidc_reauthentication(s, meta, body).await }
        },
    )?;
    let s8 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/oidc/identities",
        move |p: AuthPrincipal| {
            let s = Arc::clone(&s8);
            async move { identities::list_identities(s, p).await }
        },
    )?;
    let s9 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/oidc/identities/{identity_id}",
        move |meta: RequestMeta, id: PathId| {
            let s = Arc::clone(&s9);
            async move { identities::unlink_identity(s, meta, id).await }
        },
    )
}
