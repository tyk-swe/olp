use std::collections::BTreeMap;
use std::sync::Arc;

use base64::Engine;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use chrono::{Duration, SecondsFormat, Utc};
use http::{HeaderMap, HeaderValue, header};
use jsonwebtoken::jwk::{
    AlgorithmParameters, CommonParameters, EllipticCurve, EllipticCurveKeyParameters, Jwk, JwkSet,
    KeyAlgorithm, PublicKeyUse, RSAKeyParameters,
};
use jsonwebtoken::{Algorithm, EncodingKey, Header, encode};
use olp_access::{AccessConfig, AccessError, AccessServer, ManagementRouter};
use olp_domain::problem::Problem;
use olp_mgmt_identity::federated::RoleMapping;
use olp_mgmt_identity::oidc::{
    AuthorizationUrlParams, OidcAuthStyle, OidcConfigInput, OidcConfiguration, OidcFlow,
    build_authorization_url, decode_oidc_verified_claims, generate_pkce_verifier, mapped_role,
    normalize_oidc_config_input, normalize_oidc_scopes, oidc_discovery_binding,
    oidc_failure_redirect, oidc_sign_in_role, pkce_s256_challenge, register as register_oidc,
    select_oidc_auth_style, verify_id_token_with_jwks, verify_oidc_auth_time,
};
use olp_mgmt_identity::saml::{
    ALG_DIGEST_SHA256, ALG_ECDSA_SHA256, ALG_ENVELOPED_SIGNATURE, ALG_EXC_C14N, ALG_RSA_SHA256,
    ASSERTION_NS, BEARER_CONFIRMATION_METHOD, HTTP_REDIRECT_BINDING, METADATA_NS,
    PERSISTENT_NAME_ID_FORMAT, PROTOCOL_NS, SIGNATURE_NS, STATUS_SUCCESS, ServiceProviderConfig,
    bounded_xml, build_authn_request, build_redirect_url, build_self_signed_p256_cert,
    build_self_signed_rsa_cert, build_sp_metadata_xml, encode_pem_certificate, exclusive_c14n,
    generate_sp_signing_key, parse_metadata, parse_x509_der, register as register_saml,
    verify_response,
};
use olp_mgmt_identity::scim::{
    Document, PATCH_SCHEMA, USER_SCHEMA, apply_patch, check_scim_content_type, evaluate_filter,
    format_weak_etag, matches_if_match, normalize_object, parse_etag, parse_filter,
    parse_projection, register as register_scim,
};
use olp_mgmt_identity::{IdentityConfig, IdentityState};
use olp_platform::egress::IdentityHttpClient;
use olp_platform::secrets::{AuthKey, KeyRing};
use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{Signature as P256Signature, SigningKey};
use p256::pkcs8::EncodePrivateKey as _;
use rsa::PrivateKey as RsaPrivateKey;
use rsa::traits::PublicKeyParts;
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use sqlx::postgres::PgPoolOptions;

fn test_identity_state() -> (Arc<AccessServer>, Arc<IdentityState>) {
    let pool = match PgPoolOptions::new().connect_lazy("postgres://olp:olp@127.0.0.1:1/olp") {
        Ok(p) => p,
        Err(err) => panic!("connect_lazy failed: {err}"),
    };
    let auth = Arc::new(AuthKey::new(&[0x42; 32], "inst-test"));
    let keys = match KeyRing::from_raw_keys(1, &[(1, [0x11; 32])]) {
        Ok(r) => Arc::new(r),
        Err(err) => panic!("keyring failed: {err}"),
    };
    let access = Arc::new(AccessServer::new(AccessConfig {
        pool,
        installation: "inst-test".to_owned(),
        origin: "https://console.example.test".to_owned(),
        auth,
        keys,
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: true,
        local_login_disabled: false,
    }));
    let http = match IdentityHttpClient::new() {
        Ok(c) => c,
        Err(err) => panic!("identity http client failed: {err}"),
    };
    let state = Arc::new(IdentityState::new(IdentityConfig::new(
        Arc::clone(&access),
        http,
    )));
    (access, state)
}

fn es256_keypair_and_jwk(kid: &str) -> (EncodingKey, Jwk) {
    let signing = SigningKey::from_bytes(&[0x37_u8; 32].into())
        .unwrap_or_else(|err| panic!("p256 key: {err}"));
    let pkcs8_pem = signing
        .to_pkcs8_pem(p256::pkcs8::LineEnding::LF)
        .unwrap_or_else(|err| panic!("p256 pem: {err}"));
    let encoding = EncodingKey::from_ec_pem(pkcs8_pem.as_bytes())
        .unwrap_or_else(|err| panic!("encoding key: {err}"));
    let point = signing.verifying_key().to_sec1_point(false);
    let x = URL_SAFE_NO_PAD.encode(point.x().map_or(&[][..], |b| b.as_slice()));
    let y = URL_SAFE_NO_PAD.encode(point.y().map_or(&[][..], |b| b.as_slice()));
    let jwk = Jwk {
        common: CommonParameters {
            public_key_use: Some(PublicKeyUse::Signature),
            key_operations: None,
            key_algorithm: Some(KeyAlgorithm::ES256),
            key_id: Some(kid.to_owned()),
            x509_url: None,
            x509_chain: None,
            x509_sha1_fingerprint: None,
            x509_sha256_fingerprint: None,
        },
        algorithm: AlgorithmParameters::EllipticCurve(EllipticCurveKeyParameters {
            key_type: jsonwebtoken::jwk::EllipticCurveKeyType::EC,
            curve: EllipticCurve::P256,
            x,
            y,
        }),
    };
    (encoding, jwk)
}

fn rs256_keypair_and_jwk(kid: &str) -> (EncodingKey, Jwk) {
    let mut rng = rand::rng();
    let priv_key =
        RsaPrivateKey::new(&mut rng, 2048).unwrap_or_else(|err| panic!("rsa keygen: {err}"));
    let pem = priv_key
        .to_pkcs8_pem(rsa::pkcs8::LineEnding::LF)
        .unwrap_or_else(|err| panic!("rsa pem: {err}"));
    let encoding = EncodingKey::from_rsa_pem(pem.as_bytes())
        .unwrap_or_else(|err| panic!("rsa encoding key: {err}"));
    let pub_key = priv_key.to_public_key();
    let jwk = Jwk {
        common: CommonParameters {
            public_key_use: Some(PublicKeyUse::Signature),
            key_operations: None,
            key_algorithm: Some(KeyAlgorithm::RS256),
            key_id: Some(kid.to_owned()),
            x509_url: None,
            x509_chain: None,
            x509_sha1_fingerprint: None,
            x509_sha256_fingerprint: None,
        },
        algorithm: AlgorithmParameters::RSA(RSAKeyParameters {
            key_type: jsonwebtoken::jwk::RSAKeyType::RSA,
            n: URL_SAFE_NO_PAD.encode(pub_key.n().as_ref().to_be_bytes_trimmed_vartime()),
            e: URL_SAFE_NO_PAD.encode(pub_key.e().to_be_bytes_trimmed_vartime()),
        }),
    };
    (encoding, jwk)
}

fn sample_oidc_config() -> OidcConfiguration {
    OidcConfiguration {
        discovery_binding: String::new(),
        id: "01900000-0000-7000-8000-000000000001".to_owned(),
        discovery_url: "https://idp.example.com/.well-known/openid-configuration".to_owned(),
        issuer: "https://idp.example.com".to_owned(),
        client_id: "olp-client".to_owned(),
        enabled: true,
        scopes: vec![
            "openid".to_owned(),
            "email".to_owned(),
            "profile".to_owned(),
        ],
        email_claim: "email".to_owned(),
        groups_claim: "groups".to_owned(),
        default_role: Some("viewer".to_owned()),
        email_role_mappings: vec![RoleMapping {
            claim_value: "owner@example.com".to_owned(),
            role: "owner".to_owned(),
        }],
        group_role_mappings: vec![
            RoleMapping {
                claim_value: "devs".to_owned(),
                role: "developer".to_owned(),
            },
            RoleMapping {
                claim_value: "ops".to_owned(),
                role: "operator".to_owned(),
            },
        ],
        has_client_secret: true,
        etag: "01900000-0000-7000-8000-000000000002".to_owned(),
        updated_by_email: "admin@example.com".to_owned(),
    }
}

fn json_doc(val: &Value) -> Document {
    val.as_object()
        .cloned()
        .unwrap_or_else(|| panic!("expected JSON object"))
}

#[test]
fn oidc_pkce_s256_and_authorization_url() {
    assert_eq!(
        pkce_s256_challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"),
        "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
    );
    let verifier = generate_pkce_verifier();
    assert_eq!(verifier.len(), 43);
    assert!(
        verifier
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
    );

    let scopes = vec!["openid".to_owned(), "email".to_owned()];
    let login_url = build_authorization_url(&AuthorizationUrlParams {
        auth_endpoint: "https://idp.example.com/authorize",
        client_id: "olp-client",
        redirect_uri: "https://console.example.test/api/v1/oidc/callback",
        scopes: &scopes,
        state: "st-1",
        nonce: "nc-1",
        verifier: &verifier,
        reauthenticate: false,
    })
    .unwrap_or_else(|err| panic!("auth url: {err}"));
    assert!(login_url.contains("code_challenge_method=S256"));
    assert!(login_url.contains(&format!(
        "code_challenge={}",
        pkce_s256_challenge(&verifier)
    )));
    assert!(login_url.contains("nonce=nc-1"));
    assert!(login_url.contains("state=st-1"));
    assert!(!login_url.contains("prompt=login"));
    assert!(!login_url.contains("max_age=0"));

    let reauth_url = build_authorization_url(&AuthorizationUrlParams {
        auth_endpoint: "https://idp.example.com/authorize",
        client_id: "olp-client",
        redirect_uri: "https://console.example.test/api/v1/oidc/callback",
        scopes: &scopes,
        state: "st-2",
        nonce: "nc-2",
        verifier: &verifier,
        reauthenticate: true,
    })
    .unwrap_or_else(|err| panic!("reauth url: {err}"));
    assert!(reauth_url.contains("prompt=login"));
    assert!(reauth_url.contains("max_age=0"));
}

#[test]
fn oidc_discovery_binding_and_config_validation() {
    assert_eq!(select_oidc_auth_style(None), Ok(OidcAuthStyle::InHeader));
    assert_eq!(
        select_oidc_auth_style(Some(&[
            "client_secret_post".to_owned(),
            "client_secret_basic".to_owned()
        ])),
        Ok(OidcAuthStyle::InHeader)
    );
    assert_eq!(
        select_oidc_auth_style(Some(&["client_secret_post".to_owned()])),
        Ok(OidcAuthStyle::InParams)
    );
    assert!(select_oidc_auth_style(Some(&["private_key_jwt".to_owned()])).is_err());

    let b1 = oidc_discovery_binding(
        "https://idp.example.com",
        "https://idp.example.com/auth",
        "https://idp.example.com/token",
        "https://idp.example.com/jwks",
        OidcAuthStyle::InHeader,
    )
    .unwrap_or_else(|err| panic!("binding: {err}"));
    let b2 = oidc_discovery_binding(
        "https://idp.example.com",
        "https://idp.example.com/auth",
        "https://idp.example.com/token",
        "https://idp.example.com/jwks",
        OidcAuthStyle::InParams,
    )
    .unwrap_or_else(|err| panic!("binding: {err}"));
    assert_eq!(b1.len(), 64);
    assert_ne!(b1, b2);

    assert_eq!(
        normalize_oidc_scopes(Vec::new()),
        Ok(vec![
            "openid".to_owned(),
            "email".to_owned(),
            "profile".to_owned()
        ])
    );
    assert!(normalize_oidc_scopes(vec!["email".to_owned()]).is_err());
    assert!(normalize_oidc_scopes(vec!["openid".to_owned(), "bad scope".to_owned()]).is_err());

    let cfg = normalize_oidc_config_input(OidcConfigInput {
        discovery_url: "https://idp.example.com/.well-known/openid-configuration".to_owned(),
        issuer: "https://idp.example.com".to_owned(),
        client_id: "client-1".to_owned(),
        client_secret: Some("secret".to_owned()),
        enabled: None,
        scopes: Vec::new(),
        email_claim: String::new(),
        groups_claim: String::new(),
        default_role: Some("viewer".to_owned()),
        email_role_mappings: Vec::new(),
        group_role_mappings: Vec::new(),
    })
    .unwrap_or_else(|err| panic!("config normalize: {err}"));
    assert!(cfg.enabled);
    assert_eq!(cfg.email_claim, "email");
    assert_eq!(cfg.groups_claim, "groups");

    let dup_err = normalize_oidc_config_input(OidcConfigInput {
        discovery_url: "https://idp.example.com/.well-known/openid-configuration".to_owned(),
        issuer: "https://idp.example.com".to_owned(),
        client_id: "client-1".to_owned(),
        email_role_mappings: vec![
            RoleMapping {
                claim_value: "Alice@Example.com".to_owned(),
                role: "owner".to_owned(),
            },
            RoleMapping {
                claim_value: "alice@example.com".to_owned(),
                role: "viewer".to_owned(),
            },
        ],
        ..OidcConfigInput::default()
    });
    assert!(dup_err.is_err());
}

#[test]
fn oidc_jwt_jwks_verification_es256_and_rs256() {
    let (es_enc, es_jwk) = es256_keypair_and_jwk("es-kid-1");
    let (rs_enc, rs_jwk) = rs256_keypair_and_jwk("rs-kid-1");
    let jwks = JwkSet {
        keys: vec![es_jwk, rs_jwk],
    };

    let now = Utc::now().timestamp();
    let claims = json!({
        "iss": "https://idp.example.com",
        "sub": "user-123",
        "aud": "olp-client",
        "exp": now + 300,
        "iat": now,
        "nonce": "nonce-abc",
    });

    let mut es_header = Header::new(Algorithm::ES256);
    es_header.kid = Some("es-kid-1".to_owned());
    let es_token =
        encode(&es_header, &claims, &es_enc).unwrap_or_else(|err| panic!("es encode: {err}"));
    let verified = verify_id_token_with_jwks(
        &es_token,
        &jwks,
        "https://idp.example.com",
        "olp-client",
        "nonce-abc",
    )
    .unwrap_or_else(|err| panic!("es verify: {err:?}"));
    assert_eq!(
        verified.get("sub").and_then(Value::as_str),
        Some("user-123")
    );

    let mut rs_header = Header::new(Algorithm::RS256);
    rs_header.kid = Some("rs-kid-1".to_owned());
    let rs_token =
        encode(&rs_header, &claims, &rs_enc).unwrap_or_else(|err| panic!("rs encode: {err}"));
    assert!(
        verify_id_token_with_jwks(
            &rs_token,
            &jwks,
            "https://idp.example.com",
            "olp-client",
            "nonce-abc",
        )
        .is_ok()
    );
}

#[test]
fn oidc_jwt_jwks_rejects_tamper_mismatch_and_missing_azp() {
    let (es_enc, es_jwk) = es256_keypair_and_jwk("es-kid-1");
    let jwks = JwkSet { keys: vec![es_jwk] };
    let now = Utc::now().timestamp();
    let mut header = Header::new(Algorithm::ES256);
    header.kid = Some("es-kid-1".to_owned());
    let claims = json!({
        "iss": "https://idp.example.com",
        "sub": "user-123",
        "aud": "olp-client",
        "exp": now + 300,
        "nonce": "nonce-abc",
    });
    let token = encode(&header, &claims, &es_enc).unwrap_or_else(|err| panic!("encode: {err}"));

    assert!(
        verify_id_token_with_jwks(
            &token,
            &jwks,
            "https://idp.example.com",
            "olp-client",
            "wrong-nonce"
        )
        .is_err()
    );
    assert!(
        verify_id_token_with_jwks(
            &token,
            &jwks,
            "https://other.example.com",
            "olp-client",
            "nonce-abc"
        )
        .is_err()
    );
    assert!(
        verify_id_token_with_jwks(
            &token,
            &jwks,
            "https://idp.example.com",
            "other-client",
            "nonce-abc"
        )
        .is_err()
    );
    let tampered = format!("{}X", &token[..token.len() - 1]);
    assert!(
        verify_id_token_with_jwks(
            &tampered,
            &jwks,
            "https://idp.example.com",
            "olp-client",
            "nonce-abc"
        )
        .is_err()
    );

    let multi_no_azp = json!({
        "iss": "https://idp.example.com",
        "sub": "user-123",
        "aud": ["olp-client", "other-client"],
        "exp": now + 300,
        "nonce": "nonce-abc",
    });
    let tok_no_azp =
        encode(&header, &multi_no_azp, &es_enc).unwrap_or_else(|err| panic!("encode: {err}"));
    assert!(
        verify_id_token_with_jwks(
            &tok_no_azp,
            &jwks,
            "https://idp.example.com",
            "olp-client",
            "nonce-abc"
        )
        .is_err()
    );

    let multi_with_azp = json!({
        "iss": "https://idp.example.com",
        "sub": "user-123",
        "aud": ["olp-client", "other-client"],
        "azp": "olp-client",
        "exp": now + 300,
        "nonce": "nonce-abc",
    });
    let tok_with_azp =
        encode(&header, &multi_with_azp, &es_enc).unwrap_or_else(|err| panic!("encode: {err}"));
    assert!(
        verify_id_token_with_jwks(
            &tok_with_azp,
            &jwks,
            "https://idp.example.com",
            "olp-client",
            "nonce-abc"
        )
        .is_ok()
    );
}

#[test]
fn oidc_claims_role_mapping_and_sign_in_eligibility() {
    let cfg = sample_oidc_config();
    let now = Utc::now();
    let mut claims = BTreeMap::new();
    claims.insert("email".to_owned(), json!("Owner@Example.com"));
    claims.insert("email_verified".to_owned(), json!(true));
    claims.insert("groups".to_owned(), json!(["devs", "ops"]));
    claims.insert("auth_time".to_owned(), json!(now.timestamp() - 30));

    let verified = decode_oidc_verified_claims(&claims, "sub-1", "reauthenticate", &cfg, now)
        .unwrap_or_else(|err| panic!("claims: {err:?}"));
    assert_eq!(verified.email, "owner@example.com");
    assert_eq!(
        mapped_role(&cfg, &verified.email, &verified.groups),
        "owner"
    );
    assert_eq!(
        mapped_role(&cfg, "other@example.com", &verified.groups),
        "operator"
    );
    assert_eq!(mapped_role(&cfg, "other@example.com", &[]), "viewer");

    assert_eq!(
        oidc_sign_in_role(&cfg, false, "viewer", Some(&verified.role_claims)),
        "owner"
    );
    assert_eq!(
        oidc_sign_in_role(&cfg, true, "developer", Some(&verified.role_claims)),
        "developer"
    );

    let mut reduced_cfg = cfg.clone();
    reduced_cfg.scopes = vec!["openid".to_owned(), "email".to_owned()];
    assert_eq!(
        oidc_sign_in_role(&reduced_cfg, false, "owner", Some(&verified.role_claims)),
        ""
    );

    let stale_claims = BTreeMap::from([(
        "auth_time".to_owned(),
        json!((now - Duration::minutes(6)).timestamp()),
    )]);
    assert!(verify_oidc_auth_time(&stale_claims, now).is_err());

    let mut unverified = claims;
    unverified.insert("email_verified".to_owned(), json!(false));
    assert!(decode_oidc_verified_claims(&unverified, "sub-1", "login", &cfg, now).is_err());

    let flow = OidcFlow {
        id: "flow-1".to_owned(),
        kind: "login".to_owned(),
        return_to: "/projects".to_owned(),
        ..OidcFlow::default()
    };
    let redirect = oidc_failure_redirect(
        Some(&flow),
        &AccessError::Problem(Problem::fail(403, "oidc_authorization_denied", "denied")),
    );
    assert_eq!(redirect.status, http::StatusCode::SEE_OTHER);
    assert_eq!(
        redirect.location.as_deref(),
        Some("/login?oidc_error=cancelled&return_to=%2Fprojects")
    );
    assert_eq!(redirect.cookies.len(), 1);
    assert_eq!(redirect.cookies[0].name, "__Host-olp_oidc_login_flow-1");
}

#[test]
fn scim_filter_parse_and_evaluate() {
    let user = json!({
        "schemas": [USER_SCHEMA],
        "id": "01900000-0000-7000-8000-000000000010",
        "userName": "alice@example.com",
        "displayName": "Alice Example",
        "active": true,
        "emails": [
            { "value": "alice@example.com", "type": "work", "primary": true },
            { "value": "alice@home.test", "type": "home", "primary": false }
        ]
    });

    let eq_expr =
        parse_filter("userName eq \"ALICE@EXAMPLE.COM\"").unwrap_or_else(|e| panic!("{e:?}"));
    assert_eq!(
        evaluate_filter(&user, &eq_expr, Some(USER_SCHEMA)),
        Ok(true)
    );

    let complex = parse_filter(
        "active eq true and emails[type eq \"work\" and primary eq true] and not (displayName sw \"Bob\")",
    )
    .unwrap_or_else(|e| panic!("{e:?}"));
    assert_eq!(
        evaluate_filter(&user, &complex, Some(USER_SCHEMA)),
        Ok(true)
    );

    let miss = parse_filter("emails[type eq \"home\" and primary eq true]")
        .unwrap_or_else(|e| panic!("{e:?}"));
    assert_eq!(evaluate_filter(&user, &miss, Some(USER_SCHEMA)), Ok(false));

    assert!(parse_filter("userName invalidOp \"x\"").is_err());
}

#[test]
fn scim_patch_engine_projection_and_etag() {
    let current = json_doc(&json!({
        "schemas": [USER_SCHEMA],
        "id": "01900000-0000-7000-8000-000000000010",
        "userName": "alice@example.com",
        "displayName": "Alice Old",
        "active": true,
        "emails": [
            { "value": "alice@example.com", "type": "work", "primary": true }
        ]
    }));
    let patch_body = normalize_object(&json_doc(&json!({
        "schemas": [PATCH_SCHEMA],
        "Operations": [
            { "op": "replace", "path": "displayName", "value": "Alice New" },
            { "op": "replace", "path": "emails[type eq \"work\"].value", "value": "alice.new@example.com" },
            { "op": "replace", "path": "active", "value": false }
        ]
    })))
    .unwrap_or_else(|e| panic!("{e:?}"));
    let patched = apply_patch(&current, &patch_body, false).unwrap_or_else(|e| panic!("{e:?}"));
    assert_eq!(
        patched.get("displayName").and_then(Value::as_str),
        Some("Alice New")
    );
    assert_eq!(patched.get("active").and_then(Value::as_bool), Some(false));
    assert_eq!(
        patched["emails"][0]["value"].as_str(),
        Some("alice.new@example.com")
    );

    let proj = parse_projection("userName,displayName", "", USER_SCHEMA)
        .unwrap_or_else(|e| panic!("{e:?}"));
    let projected = proj.apply(&patched);
    assert!(projected.contains_key("id"));
    assert!(projected.contains_key("schemas"));
    assert!(projected.contains_key("userName"));
    assert!(projected.contains_key("displayName"));
    assert!(!projected.contains_key("emails"));

    let weak = format_weak_etag("01900000-0000-7000-8000-000000000099");
    assert_eq!(weak, "W/\"01900000-0000-7000-8000-000000000099\"");
    assert_eq!(
        parse_etag(&weak),
        Some("01900000-0000-7000-8000-000000000099")
    );
    assert!(matches_if_match(
        Some(&weak),
        "01900000-0000-7000-8000-000000000099"
    ));
    assert!(matches_if_match(
        Some("*"),
        "01900000-0000-7000-8000-000000000099"
    ));
    assert!(!matches_if_match(
        Some("W/\"other\""),
        "01900000-0000-7000-8000-000000000099"
    ));

    let normalized = normalize_object(&current).unwrap_or_else(|e| panic!("{e:?}"));
    assert!(normalized.contains_key("userName"));

    let mut scim_headers = HeaderMap::new();
    scim_headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/scim+json; charset=utf-8"),
    );
    assert!(check_scim_content_type(&scim_headers).is_ok());

    let mut bad_headers = HeaderMap::new();
    bad_headers.insert(header::CONTENT_TYPE, HeaderValue::from_static("text/plain"));
    assert!(check_scim_content_type(&bad_headers).is_err());
}

fn build_signed_saml_assertion(
    target_id: &str,
    now: chrono::DateTime<Utc>,
    alg: &str,
    sign_fn: impl FnOnce(&[u8]) -> Vec<u8>,
) -> String {
    let issue = now.to_rfc3339_opts(SecondsFormat::Secs, true);
    let not_before = (now - Duration::minutes(1)).to_rfc3339_opts(SecondsFormat::Secs, true);
    let not_after = (now + Duration::minutes(5)).to_rfc3339_opts(SecondsFormat::Secs, true);
    let assertion = format!(
        "<saml:Assertion xmlns:saml=\"{ASSERTION_NS}\" ID=\"{target_id}\" IssueInstant=\"{issue}\" Version=\"2.0\">\
         <saml:Issuer>https://idp.example.com/meta</saml:Issuer>\
         <saml:Subject>\
         <saml:NameID Format=\"{PERSISTENT_NAME_ID_FORMAT}\">alice@example.com</saml:NameID>\
         <saml:SubjectConfirmation Method=\"{BEARER_CONFIRMATION_METHOD}\">\
         <saml:SubjectConfirmationData InResponseTo=\"id-req-1\" NotOnOrAfter=\"{not_after}\" Recipient=\"https://console.example.test/api/v1/saml/acs\"/>\
         </saml:SubjectConfirmation>\
         </saml:Subject>\
         <saml:Conditions NotBefore=\"{not_before}\" NotOnOrAfter=\"{not_after}\">\
         <saml:AudienceRestriction><saml:Audience>https://console.example.test/api/v1/saml/metadata</saml:Audience></saml:AudienceRestriction>\
         </saml:Conditions>\
         <saml:AuthnStatement AuthnInstant=\"{issue}\"><saml:AuthnContext><saml:AuthnContextClassRef>urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport</saml:AuthnContextClassRef></saml:AuthnContext></saml:AuthnStatement>\
         </saml:Assertion>"
    );
    let doc = roxmltree::Document::parse(&assertion).unwrap_or_else(|e| panic!("xml: {e}"));
    let canonical =
        exclusive_c14n(doc.root_element(), None, &[]).unwrap_or_else(|e| panic!("c14n: {e:?}"));
    let digest = STANDARD.encode(Sha256::digest(&canonical));
    let signed_info = format!(
        "<ds:SignedInfo xmlns:ds=\"{SIGNATURE_NS}\">\
         <ds:CanonicalizationMethod Algorithm=\"{ALG_EXC_C14N}\"></ds:CanonicalizationMethod>\
         <ds:SignatureMethod Algorithm=\"{alg}\"></ds:SignatureMethod>\
         <ds:Reference URI=\"#{target_id}\">\
         <ds:Transforms>\
         <ds:Transform Algorithm=\"{ALG_ENVELOPED_SIGNATURE}\"></ds:Transform>\
         <ds:Transform Algorithm=\"{ALG_EXC_C14N}\"></ds:Transform>\
         </ds:Transforms>\
         <ds:DigestMethod Algorithm=\"{ALG_DIGEST_SHA256}\"></ds:DigestMethod>\
         <ds:DigestValue>{digest}</ds:DigestValue>\
         </ds:Reference>\
         </ds:SignedInfo>"
    );
    let si_doc = roxmltree::Document::parse(&signed_info).unwrap_or_else(|e| panic!("si: {e}"));
    let si_c14n =
        exclusive_c14n(si_doc.root_element(), None, &[]).unwrap_or_else(|e| panic!("c14n: {e:?}"));
    let sig_b64 = STANDARD.encode(sign_fn(&si_c14n));
    let sig_xml = format!(
        "<ds:Signature xmlns:ds=\"{SIGNATURE_NS}\">{signed_info}<ds:SignatureValue>{sig_b64}</ds:SignatureValue></ds:Signature>"
    );
    let close = assertion
        .rfind("</")
        .unwrap_or_else(|| panic!("closing tag"));
    let signed_assertion = format!("{}{sig_xml}{}", &assertion[..close], &assertion[close..]);
    format!(
        "<samlp:Response xmlns:samlp=\"{PROTOCOL_NS}\" xmlns:saml=\"{ASSERTION_NS}\" ID=\"id-resp-1\" InResponseTo=\"id-req-1\" IssueInstant=\"{issue}\" Destination=\"https://console.example.test/api/v1/saml/acs\" Version=\"2.0\">\
         <saml:Issuer>https://idp.example.com/meta</saml:Issuer>\
         <samlp:Status><samlp:StatusCode Value=\"{STATUS_SUCCESS}\"/></samlp:Status>\
         {signed_assertion}</samlp:Response>"
    )
}

#[test]
fn saml_bounded_xml_c14n_metadata_and_authn_request() {
    assert!(bounded_xml(b"<root ID=\"a\"><child ID=\"b\"/></root>").is_ok());
    assert!(bounded_xml(b"<!DOCTYPE x><root/>").is_err());
    assert!(bounded_xml(b"<root ID=\"dup\"><child ID=\"dup\"/></root>").is_err());

    let mut deep = String::new();
    for _ in 0..50 {
        deep.push_str("<a/>"[..2].as_ref());
        deep.push('>');
    }
    for _ in 0..50 {
        deep.push_str("</a>");
    }
    assert!(bounded_xml(deep.as_bytes()).is_err());

    let xml = "<root xmlns:unused=\"urn:unused\" xmlns:used=\"urn:used\"><used:item b=\"2\" a=\"1\">hi</used:item></root>";
    let doc = roxmltree::Document::parse(xml).unwrap_or_else(|e| panic!("xml: {e}"));
    let item = doc
        .root_element()
        .first_element_child()
        .unwrap_or_else(|| panic!("child"));
    let c14n = String::from_utf8(
        exclusive_c14n(item, None, &[]).unwrap_or_else(|e| panic!("c14n: {e:?}")),
    )
    .unwrap_or_else(|e| panic!("utf8: {e}"));
    assert_eq!(
        c14n,
        "<used:item xmlns:used=\"urn:used\" a=\"1\" b=\"2\">hi</used:item>"
    );

    let sp_cfg = ServiceProviderConfig {
        entity_id: "https://console.example.test/api/v1/saml/metadata".to_owned(),
        acs_url: "https://console.example.test/api/v1/saml/acs".to_owned(),
    };
    let sp_key = generate_sp_signing_key().unwrap_or_else(|e| panic!("sp key: {e:?}"));
    let sp_meta = build_sp_metadata_xml(&sp_cfg.entity_id, &sp_cfg.acs_url, &sp_key.certificate);
    assert!(sp_meta.contains("SPSSODescriptor"));

    let now = Utc::now();
    let req = build_authn_request(&sp_cfg, "https://idp.example.com/sso", true, now);
    let redirect = build_redirect_url(&req, "https://idp.example.com/sso", "relay-state-1", None)
        .unwrap_or_else(|e| panic!("redirect: {e:?}"));
    assert!(redirect.contains("SAMLRequest="));
    assert!(redirect.contains("RelayState=relay-state-1"));
}

#[test]
fn saml_xmldsig_roundtrip_rsa_and_p256_and_tamper_rejection() {
    let now = Utc::now();
    let from = now - Duration::days(1);
    let until = now + Duration::days(30);

    let rsa_priv =
        RsaPrivateKey::new(&mut rand::rng(), 2048).unwrap_or_else(|e| panic!("rsa: {e}"));
    let rsa_der = build_self_signed_rsa_cert(&rsa_priv, "test-idp", from, until)
        .unwrap_or_else(|e| panic!("rsa cert: {e:?}"));
    assert!(parse_x509_der(&rsa_der).is_ok());

    let p256_key =
        SigningKey::from_bytes(&[0x55_u8; 32].into()).unwrap_or_else(|e| panic!("p256: {e}"));
    let p256_der = build_self_signed_p256_cert(&p256_key, "test-idp", from, until)
        .unwrap_or_else(|e| panic!("p256 cert: {e:?}"));
    let p256_cert = parse_x509_der(&p256_der).unwrap_or_else(|e| panic!("p256 parse: {e:?}"));
    assert!(encode_pem_certificate(&p256_der).contains("BEGIN CERTIFICATE"));

    let idp_meta_xml = format!(
        "<EntityDescriptor xmlns=\"{METADATA_NS}\" entityID=\"https://idp.example.com/meta\">\
         <IDPSSODescriptor protocolSupportEnumeration=\"{PROTOCOL_NS}\">\
         <KeyDescriptor use=\"signing\"><KeyInfo xmlns=\"{SIGNATURE_NS}\"><X509Data><X509Certificate>{}</X509Certificate></X509Data></KeyInfo></KeyDescriptor>\
         <SingleSignOnService Binding=\"{HTTP_REDIRECT_BINDING}\" Location=\"https://idp.example.com/sso\"/>\
         </IDPSSODescriptor></EntityDescriptor>",
        STANDARD.encode(&rsa_der)
    );
    let rsa_meta = parse_metadata(idp_meta_xml.as_bytes()).unwrap_or_else(|e| panic!("{e:?}"));
    assert_eq!(rsa_meta.entity_id, "https://idp.example.com/meta");

    let sp = ServiceProviderConfig {
        entity_id: "https://console.example.test/api/v1/saml/metadata".to_owned(),
        acs_url: "https://console.example.test/api/v1/saml/acs".to_owned(),
    };
    let rsa_resp = build_signed_saml_assertion("id-assert-rsa", now, ALG_RSA_SHA256, |data| {
        rsa_priv
            .pkcs1v15_sign::<Sha256>(data)
            .unwrap_or_else(|e| panic!("rsa sign: {e}"))
    });
    let verified_rsa = verify_response(&sp, &rsa_meta, rsa_resp.as_bytes(), "id-req-1", now)
        .unwrap_or_else(|e| panic!("rsa verify: {e:?}"));
    assert_eq!(verified_rsa.name_id.value, "alice@example.com");

    let tampered = rsa_resp.replace("alice@example.com", "mallory@example.com");
    assert!(verify_response(&sp, &rsa_meta, tampered.as_bytes(), "id-req-1", now).is_err());

    let mut p256_meta = rsa_meta;
    p256_meta.certificates = vec![p256_cert];
    let p256_resp = build_signed_saml_assertion("id-assert-ec", now, ALG_ECDSA_SHA256, |data| {
        let sig: P256Signature = p256_key.sign(data);
        sig.to_bytes().to_vec()
    });
    let verified_p256 = verify_response(&sp, &p256_meta, p256_resp.as_bytes(), "id-req-1", now)
        .unwrap_or_else(|e| panic!("p256 verify: {e:?}"));
    assert_eq!(verified_p256.name_id.value, "alice@example.com");
}

#[tokio::test]
async fn all_41_federation_routes_register_against_openapi_contract() {
    let (access, state) = test_identity_state();
    let router = ManagementRouter::new(access).unwrap_or_else(|err| panic!("router init: {err}"));
    let router =
        register_oidc(router, &state).unwrap_or_else(|err| panic!("oidc register failed: {err}"));
    let router =
        register_saml(router, &state).unwrap_or_else(|err| panic!("saml register failed: {err}"));
    let router =
        register_scim(router, &state).unwrap_or_else(|err| panic!("scim register failed: {err}"));

    let expected = [
        "GET /api/v1/oidc/login",
        "POST /api/v1/oidc/login",
        "GET /api/v1/oidc/callback",
        "GET /api/v1/oidc/configuration",
        "PUT /api/v1/oidc/configuration",
        "POST /api/v1/oidc/link",
        "POST /api/v1/oidc/reauthenticate",
        "GET /api/v1/oidc/identities",
        "DELETE /api/v1/oidc/identities/{identity_id}",
        "GET /api/v1/saml/configuration",
        "PUT /api/v1/saml/configuration",
        "POST /api/v1/saml/import",
        "GET /api/v1/saml/metadata",
        "POST /api/v1/saml/login",
        "POST /api/v1/saml/acs",
        "GET /api/v1/saml/complete",
        "POST /api/v1/profile/saml/link",
        "POST /api/v1/profile/saml/reauthenticate",
        "GET /api/v1/profile/saml-identities",
        "DELETE /api/v1/profile/saml-identities/{identity_id}",
        "GET /scim/v2/Users",
        "POST /scim/v2/Users",
        "POST /scim/v2/Users/.search",
        "GET /scim/v2/Users/{scim_id}",
        "PUT /scim/v2/Users/{scim_id}",
        "PATCH /scim/v2/Users/{scim_id}",
        "DELETE /scim/v2/Users/{scim_id}",
        "GET /scim/v2/Groups",
        "POST /scim/v2/Groups",
        "POST /scim/v2/Groups/.search",
        "GET /scim/v2/Groups/{scim_id}",
        "PUT /scim/v2/Groups/{scim_id}",
        "PATCH /scim/v2/Groups/{scim_id}",
        "DELETE /scim/v2/Groups/{scim_id}",
        "GET /scim/v2/ServiceProviderConfig",
        "GET /scim/v2/Schemas",
        "GET /scim/v2/Schemas/{schema_id}",
        "GET /scim/v2/ResourceTypes",
        "GET /scim/v2/ResourceTypes/{scim_type}",
        "GET /api/v1/scim/groups",
        "PUT /api/v1/scim/groups/{scim_id}/mapping",
    ];
    assert_eq!(expected.len(), 41);
    for pattern in expected {
        assert!(
            router.registered_patterns().contains(pattern),
            "missing registered federation route: {pattern}"
        );
    }
}
