pub mod accent;
pub mod branding;
pub mod installation_budget;
#[allow(clippy::module_inception)] // Matches Go internal/projects/settings/settings.go layout.
pub mod settings;

use std::sync::Arc;

use http::Method;
use olp_access::{
    AccessServer, ManagementRouter, PathParams, RequestMeta, RouteDecl, RouteOptions, RouterError,
    StrictJson,
};

use crate::state::IdentityState;

pub use accent::{AccentScale, accent_scale_of, derive_accent, normalize_accent, validate_accent};
pub use branding::{
    BrandingIdentity, MAX_BRANDING_BODY_BYTES, UpdateBrandingInput, ValidatedBranding,
    new_branding_identity, validate_branding, validate_logo,
};
pub use installation_budget::{
    apply_budget_time_zone, apply_installation_budget, normalized_budget, read_budget_time_zone,
    read_installation_budget, set_installation_budget, validate_budget_time_zone,
};
pub use settings::{
    SettingsListResponse, UpdateSettingInput, seed_defaults, set_local_mfa_required,
    validate_setting_value, validate_trace_url_template,
};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(Method::GET, "/api/v1/settings", move || {
        let s = Arc::clone(&s1);
        async move { settings::list_settings(s).await }
    })?;
    let s2 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/settings/{key}",
        move |params: PathParams| {
            let s = Arc::clone(&s2);
            let key = params.get("key").unwrap_or_default().to_owned();
            async move { settings::get_setting(s, key).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::PUT,
        "/api/v1/settings/{key}",
        move |meta: RequestMeta,
              params: PathParams,
              StrictJson(input): StrictJson<UpdateSettingInput>| {
            let s = Arc::clone(&s3);
            let key = params.get("key").unwrap_or_default().to_owned();
            async move { settings::update_setting(s, meta, key, input).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.public(
        Method::GET,
        "/api/v1/branding",
        RouteOptions::default(),
        move || {
            let s = Arc::clone(&s4);
            async move { branding::get_branding(s).await }
        },
    )?;
    let s5 = Arc::clone(state);
    let put_branding = RouteDecl::secured(Method::PUT, "/api/v1/branding")
        .with_options(RouteOptions::default().with_max_body(MAX_BRANDING_BODY_BYTES));
    router.route_with(
        put_branding,
        move |meta: RequestMeta,
              StrictJson(input): StrictJson<UpdateBrandingInput, { MAX_BRANDING_BODY_BYTES }>| {
            let s = Arc::clone(&s5);
            async move { branding::update_branding(s, meta, input).await }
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

    #[tokio::test]
    async fn registers_all_five_settings_and_branding_contract_routes() {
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
        let router = ManagementRouter::new(server).expect("router");
        let before = router.registered_patterns().len();
        let router = register(router, &state).expect("register settings");
        assert_eq!(router.registered_patterns().len() - before, 5);
        for pattern in [
            "GET /api/v1/settings",
            "GET /api/v1/settings/{key}",
            "PUT /api/v1/settings/{key}",
            "GET /api/v1/branding",
            "PUT /api/v1/branding",
        ] {
            assert!(
                router.registered_patterns().contains(pattern),
                "missing route {pattern}"
            );
        }
    }
}
