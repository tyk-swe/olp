pub mod acs;
pub mod c14n;
pub mod complete;
pub mod config;
pub mod dsig;
pub mod flow;
pub mod identities;
pub mod metadata;
pub mod protocol;
pub mod types;
pub mod x509;

use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::RawQuery;
use http::Method;
use olp_access::{
    AccessServer, AuthPrincipal, BrowserPolicy, ManagementRouter, PathId, RequestMeta, RouteDecl,
    RouteOptions, RouterError, StrictJson,
};

use crate::state::IdentityState;

pub use c14n::{C14nMode, bounded_xml, canonicalize_node, exclusive_c14n};
pub use config::{
    SAML_MAX_BODY_BYTES, load_saml, saml_mapped_role, validate_saml, validate_saml_definition,
};
pub use dsig::{
    ALG_C14N_10, ALG_DIGEST_SHA256, ALG_DIGEST_SHA384, ALG_DIGEST_SHA512, ALG_ECDSA_SHA256,
    ALG_ECDSA_SHA384, ALG_ECDSA_SHA512, ALG_ENVELOPED_SIGNATURE, ALG_EXC_C14N, ALG_RSA_SHA256,
    ALG_RSA_SHA384, ALG_RSA_SHA512, strong_signatures, verify_xmldsig,
};
pub use identities::{
    saml_sign_in_role, usable_saml_identities, usable_saml_identities_for, usable_saml_owner,
};
pub use metadata::{
    Metadata, build_authn_request, build_redirect_url, build_sp_metadata_xml, parse_metadata,
};
pub use protocol::{extract_attributes, verify_response};
pub use types::{
    ASSERTION_NS, AuthnRequest, BEARER_CONFIRMATION_METHOD, EXC_C14N_NS, HTTP_POST_BINDING,
    HTTP_REDIRECT_BINDING, MAX_XML, METADATA_NS, PERSISTENT_NAME_ID_FORMAT, PROTOCOL_NS,
    RawSamlAttribute, RawSamlAttributeValue, SIGNATURE_NS, SKEW_SECS, STATUS_SUCCESS,
    SamlAttributes, SamlConditions, SamlConfiguration, SamlConfigurationWrite, SamlDefinition,
    SamlError, SamlFacts, SamlFlow, SamlIdentitiesResponse, SamlIdentityItem, SamlImportedMetadata,
    SamlMetadataImport, SamlNameId, SamlSigningKey, ServiceProviderConfig,
    TRANSIENT_NAME_ID_FORMAT, VerifiedAssertion,
};
pub use x509::{
    SigningPublicKey, X509Cert, build_self_signed_p256_cert, build_self_signed_rsa_cert,
    encode_pem_certificate, generate_sp_signing_key, parse_sp_rsa_private_key, parse_x509_der,
};

pub fn register(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let router = register_config_routes(router, state)?;
    let router = register_flow_routes(router, state)?;
    register_identity_routes(router, state)
}

fn register_config_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(Method::GET, "/api/v1/saml/configuration", move || {
        let s = Arc::clone(&s1);
        async move { config::get_saml_configuration(s).await }
    })?;
    let s2 = Arc::clone(state);
    let put_decl = RouteDecl::secured(Method::PUT, "/api/v1/saml/configuration")
        .with_options(RouteOptions::default().with_max_body(SAML_MAX_BODY_BYTES));
    let router = router.route_with(
        put_decl,
        move |meta: RequestMeta, input: StrictJson<SamlConfigurationWrite, SAML_MAX_BODY_BYTES>| {
            let s = Arc::clone(&s2);
            async move { config::put_saml_configuration(s, meta, input).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/saml/import",
        move |input: StrictJson<SamlMetadataImport>| {
            let s = Arc::clone(&s3);
            async move { config::import_saml_metadata(s, input).await }
        },
    )?;
    let s4 = Arc::clone(state);
    router.route(Method::GET, "/api/v1/saml/metadata", move || {
        let s = Arc::clone(&s4);
        async move { config::get_saml_metadata(s).await }
    })
}

fn register_flow_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.public(
        Method::POST,
        "/api/v1/saml/login",
        RouteOptions::default(),
        move |meta: RequestMeta, body: Bytes| {
            let s = Arc::clone(&s1);
            async move { flow::begin_saml_login(s, meta, body).await }
        },
    )?;
    let s2 = Arc::clone(state);
    let acs_opts = RouteOptions::default()
        .with_max_body(SAML_MAX_BODY_BYTES)
        .with_browser(BrowserPolicy::AnyOrigin);
    let router = router.public(
        Method::POST,
        "/api/v1/saml/acs",
        acs_opts,
        move |meta: RequestMeta, raw: RawQuery, body: Bytes| {
            let s = Arc::clone(&s2);
            async move { acs::saml_acs(s, meta, raw, body).await }
        },
    )?;
    let s3 = Arc::clone(state);
    let complete_opts = RouteOptions::default().with_browser(BrowserPolicy::CrossSiteNavigation);
    let router = router.public(
        Method::GET,
        "/api/v1/saml/complete",
        complete_opts,
        move |meta: RequestMeta, raw: RawQuery| {
            let s = Arc::clone(&s3);
            async move { complete::complete_saml(s, meta, raw).await }
        },
    )?;
    let s4 = Arc::clone(state);
    let router = router.route(
        Method::POST,
        "/api/v1/profile/saml/link",
        move |meta: RequestMeta, body: Bytes| {
            let s = Arc::clone(&s4);
            async move { flow::begin_saml_link(s, meta, body).await }
        },
    )?;
    let s5 = Arc::clone(state);
    router.route(
        Method::POST,
        "/api/v1/profile/saml/reauthenticate",
        move |meta: RequestMeta, body: Bytes| {
            let s = Arc::clone(&s5);
            async move { flow::begin_saml_reauthentication(s, meta, body).await }
        },
    )
}

fn register_identity_routes(
    router: ManagementRouter<Arc<AccessServer>>,
    state: &Arc<IdentityState>,
) -> Result<ManagementRouter<Arc<AccessServer>>, RouterError> {
    let s1 = Arc::clone(state);
    let router = router.route(
        Method::GET,
        "/api/v1/profile/saml-identities",
        move |principal: AuthPrincipal| {
            let s = Arc::clone(&s1);
            async move { identities::get_saml_identities(s, principal).await }
        },
    )?;
    let s2 = Arc::clone(state);
    router.route(
        Method::DELETE,
        "/api/v1/profile/saml-identities/{identity_id}",
        move |meta: RequestMeta, id: PathId| {
            let s = Arc::clone(&s2);
            async move { identities::unlink_saml(s, meta, id).await }
        },
    )
}

#[cfg(test)]
mod saml_test;
