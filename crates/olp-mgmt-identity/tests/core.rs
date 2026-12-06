use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::sync::Arc;

use base64::Engine;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use chrono::{DateTime, Duration, TimeZone, Utc};
use ciborium::Value as CborValue;
use http::HeaderMap;
use ipnet::IpNet;
use olp_access::{AccessConfig, AccessServer, ManagementRouter};
use olp_domain::authority::{Authority, KeyPolicy};
use olp_domain::ids::new_uuid_v7;
use olp_mgmt_identity::consumer::{self, Authenticator};
use olp_mgmt_identity::federated::{
    RoleMapping, RoleMappingPolicy, resolve_mapped_role, validate_role_mappings,
};
use olp_mgmt_identity::mfa::totp::{
    base32_decode, base32_encode, generate_totp, hotp_sha1, totp_counter,
};
use olp_mgmt_identity::mfa::webauthn::{WebAuthnConfig, is_allowed_webauthn_origin};
use olp_mgmt_identity::mfa::{format_recovery_code, normalize_recovery_code};
use olp_mgmt_identity::provisioning::validate_provisioning_id;
use olp_mgmt_identity::sessions::browser_hint;
use olp_mgmt_identity::tokens::{ManagementTokenInput, validate_management_token_at};
use olp_mgmt_identity::validation::{
    normalize_email, safe_return, validate_password, validate_purpose,
};
use olp_mgmt_identity::{IdentityConfig, IdentityState};
use olp_platform::egress::IdentityHttpClient;
use olp_platform::secrets::{AuthKey, KeyRing};
use olp_runtime::RuntimeError;
use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{DerSignature, SigningKey as P256SigningKey};
use serde_json::json;
use sha2::{Digest, Sha256};
use sqlx::postgres::PgPoolOptions;
use url::Url;

#[test]
fn rfc6238_sha1_totp_vectors_and_replay_protection() {
    let secret_bytes = b"12345678901234567890";
    let secret_b32 = base32_encode(secret_bytes);
    assert_eq!(
        base32_decode(&secret_b32).as_deref(),
        Some(secret_bytes.as_slice())
    );

    let vectors = [
        (59_i64, "287082"),
        (1_111_111_109_i64, "081804"),
        (1_111_111_111_i64, "050471"),
        (1_234_567_890_i64, "005924"),
        (2_000_000_000_i64, "279037"),
        (20_000_000_000_i64, "353130"),
    ];
    for (ts, expected) in vectors {
        let counter = u64::try_from(ts / 30).unwrap_or(0);
        assert_eq!(hotp_sha1(secret_bytes, counter), expected);
        let now = Utc.timestamp_opt(ts, 0).single().unwrap_or_else(Utc::now);
        assert_eq!(totp_counter(&secret_b32, expected, now, -1), Some(ts / 30));
        assert_eq!(totp_counter(&secret_b32, expected, now, ts / 30), None);
        let shifted = Utc
            .timestamp_opt(ts + 30, 0)
            .single()
            .unwrap_or_else(Utc::now);
        assert_eq!(
            totp_counter(&secret_b32, expected, shifted, -1),
            Some(ts / 30)
        );
        let too_far = Utc
            .timestamp_opt(ts + 90, 0)
            .single()
            .unwrap_or_else(Utc::now);
        assert_eq!(totp_counter(&secret_b32, expected, too_far, -1), None);
    }

    let generated = generate_totp("OpenLLMProxy", "owner@example.com");
    assert!(
        generated
            .otpauth_url
            .starts_with("otpauth://totp/OpenLLMProxy:")
    );
    assert!(generated.otpauth_url.contains(&generated.secret));
    let png_b64 = generated
        .qr_code
        .strip_prefix("data:image/png;base64,")
        .unwrap_or_default();
    let png_bytes = STANDARD.decode(png_b64).unwrap_or_default();
    assert!(png_bytes.starts_with(b"\x89PNG\r\n\x1a\n"));
}

#[test]
fn webauthn_es256_registration_assertion_and_clone_detection() {
    assert!(is_allowed_webauthn_origin(
        &Url::parse("https://console.example.com").unwrap()
    ));
    assert!(is_allowed_webauthn_origin(
        &Url::parse("http://localhost:8080").unwrap()
    ));
    assert!(is_allowed_webauthn_origin(
        &Url::parse("http://app.localhost:8080").unwrap()
    ));
    assert!(!is_allowed_webauthn_origin(
        &Url::parse("http://example.com").unwrap()
    ));

    let cfg = WebAuthnConfig::from_origin("https://console.example.com").unwrap();
    let user_id = new_uuid_v7();
    let (creation_opts, reg_session) = cfg.begin_registration(
        &user_id,
        "owner@example.com",
        "Owner",
        &[],
        Duration::minutes(5),
    );
    assert_eq!(creation_opts.public_key.rp.id, "console.example.com");

    let signing_key = P256SigningKey::from_bytes(&[7_u8; 32].into()).unwrap();
    let cred_id = b"cred-es256-01";
    let reg_payload = build_es256_registration(
        &signing_key,
        &cfg.rp_id,
        &cfg.origin,
        &reg_session.challenge,
        cred_id,
    );
    let stored = cfg
        .verify_registration(&reg_session, &reg_payload, Utc::now())
        .unwrap();
    assert_eq!(stored.id, cred_id);
    assert_eq!(stored.sign_count, 1);

    let (_assertion_opts, login_session) = cfg.begin_login(
        &user_id,
        std::slice::from_ref(&stored),
        Duration::minutes(5),
    );
    let assertion_payload = build_es256_assertion(
        &signing_key,
        &cfg.rp_id,
        &cfg.origin,
        &login_session.challenge,
        cred_id,
        0x01 | 0x04,
        2,
    );
    let updated = cfg
        .verify_assertion(
            &login_session,
            std::slice::from_ref(&stored),
            &assertion_payload,
            Utc::now(),
        )
        .unwrap();
    assert_eq!(updated.sign_count, 2);

    assert!(
        cfg.verify_assertion(
            &login_session,
            std::slice::from_ref(&updated),
            &assertion_payload,
            Utc::now(),
        )
        .is_err()
    );

    let no_uv_payload = build_es256_assertion(
        &signing_key,
        &cfg.rp_id,
        &cfg.origin,
        &login_session.challenge,
        cred_id,
        0x01,
        3,
    );
    assert!(
        cfg.verify_assertion(
            &login_session,
            std::slice::from_ref(&updated),
            &no_uv_payload,
            Utc::now(),
        )
        .is_err()
    );
}

fn build_es256_registration(
    signing_key: &P256SigningKey,
    rp_id: &str,
    origin: &str,
    challenge: &str,
    cred_id: &[u8],
) -> Vec<u8> {
    let verifying_key = signing_key.verifying_key();
    let encoded_point = verifying_key.to_sec1_point(false);
    let x = encoded_point
        .x()
        .map(|v| v.as_slice().to_vec())
        .unwrap_or_default();
    let y = encoded_point
        .y()
        .map(|v| v.as_slice().to_vec())
        .unwrap_or_default();
    let cose_key_val = CborValue::Map(vec![
        (CborValue::Integer(1.into()), CborValue::Integer(2.into())),
        (
            CborValue::Integer(3.into()),
            CborValue::Integer((-7).into()),
        ),
        (
            CborValue::Integer((-1).into()),
            CborValue::Integer(1.into()),
        ),
        (CborValue::Integer((-2).into()), CborValue::Bytes(x)),
        (CborValue::Integer((-3).into()), CborValue::Bytes(y)),
    ]);
    let mut cose_bytes = Vec::new();
    let _ = ciborium::into_writer(&cose_key_val, &mut cose_bytes);

    let mut auth_data = Vec::new();
    auth_data.extend_from_slice(&Sha256::digest(rp_id.as_bytes()));
    auth_data.push(0x01 | 0x04 | 0x40);
    auth_data.extend_from_slice(&1_u32.to_be_bytes());
    auth_data.extend_from_slice(&[0_u8; 16]);
    let cred_len = u16::try_from(cred_id.len()).unwrap_or(0);
    auth_data.extend_from_slice(&cred_len.to_be_bytes());
    auth_data.extend_from_slice(cred_id);
    auth_data.extend_from_slice(&cose_bytes);

    let attestation = CborValue::Map(vec![
        (
            CborValue::Text("fmt".to_owned()),
            CborValue::Text("none".to_owned()),
        ),
        (
            CborValue::Text("authData".to_owned()),
            CborValue::Bytes(auth_data),
        ),
        (
            CborValue::Text("attStmt".to_owned()),
            CborValue::Map(Vec::new()),
        ),
    ]);
    let mut att_bytes = Vec::new();
    let _ = ciborium::into_writer(&attestation, &mut att_bytes);

    let client_data = serde_json::to_vec(&json!({
        "type": "webauthn.create",
        "challenge": challenge,
        "origin": origin,
        "crossOrigin": false
    }))
    .unwrap_or_default();
    serde_json::to_vec(&json!({
        "id": URL_SAFE_NO_PAD.encode(cred_id),
        "rawId": URL_SAFE_NO_PAD.encode(cred_id),
        "type": "public-key",
        "response": {
            "clientDataJSON": URL_SAFE_NO_PAD.encode(&client_data),
            "attestationObject": URL_SAFE_NO_PAD.encode(&att_bytes),
        }
    }))
    .unwrap_or_default()
}

fn build_es256_assertion(
    key: &P256SigningKey,
    rp_id: &str,
    origin: &str,
    challenge: &str,
    cred_id: &[u8],
    flags: u8,
    sign_count: u32,
) -> Vec<u8> {
    let client_data = serde_json::to_vec(&json!({
        "type": "webauthn.get",
        "challenge": challenge,
        "origin": origin,
        "crossOrigin": false
    }))
    .unwrap_or_default();
    let mut auth_data = Vec::new();
    auth_data.extend_from_slice(&Sha256::digest(rp_id.as_bytes()));
    auth_data.push(flags);
    auth_data.extend_from_slice(&sign_count.to_be_bytes());
    let mut signed = auth_data.clone();
    signed.extend_from_slice(&Sha256::digest(&client_data));
    let sig: DerSignature = key.sign(&signed);
    serde_json::to_vec(&json!({
        "id": URL_SAFE_NO_PAD.encode(cred_id),
        "rawId": URL_SAFE_NO_PAD.encode(cred_id),
        "type": "public-key",
        "response": {
            "clientDataJSON": URL_SAFE_NO_PAD.encode(&client_data),
            "authenticatorData": URL_SAFE_NO_PAD.encode(&auth_data),
            "signature": URL_SAFE_NO_PAD.encode(sig.as_bytes()),
        }
    }))
    .unwrap_or_default()
}

#[test]
fn recovery_codes_and_validation_invariants() {
    let (formatted, normalized) = format_recovery_code([0xab; 16]);
    assert_eq!(formatted, "ABABABAB-ABABABAB-ABABABAB-ABABABAB");
    assert_eq!(
        normalize_recovery_code(&formatted.to_lowercase()).as_deref(),
        Some(normalized.as_str())
    );
    assert_eq!(normalize_recovery_code("not-valid"), None);

    assert_eq!(
        normalize_email("  Owner@Example.COM ").unwrap(),
        "owner@example.com"
    );
    assert!(normalize_email("not-an-email").is_err());
    assert!(validate_password("short").is_err());
    assert!(validate_password("long-enough-password-123").is_ok());

    assert!(safe_return(""));
    assert!(safe_return("/settings/profile?tab=mfa"));
    assert!(!safe_return("https://evil.example/"));
    assert!(!safe_return("//evil.example/"));
    assert!(!safe_return("/%2f%2fevil.example"));
    assert!(!safe_return("/\\evil"));

    assert!(validate_purpose("mfa_manage", "").is_ok());
    assert!(validate_purpose("mfa_manage", &new_uuid_v7()).is_err());
    assert!(validate_purpose("oidc_unlink", &new_uuid_v7()).is_ok());
    assert!(validate_purpose("oidc_unlink", "not-a-uuid").is_err());

    assert_eq!(
        validate_provisioning_id("hr-dir", "source", 100).unwrap(),
        "hr-dir"
    );
    assert_eq!(
        validate_provisioning_id("scim", "external_id", 255).unwrap(),
        "scim"
    );
    let scim_err = validate_provisioning_id("scim", "source", 100).unwrap_err();
    assert_eq!(scim_err.status, 409);
    assert_eq!(scim_err.code, "managed_provisioning_source");
    assert!(validate_provisioning_id("a/b", "source", 100).is_err());
}

#[test]
fn management_token_and_role_mapping_validation() {
    let now = Utc::now();
    let valid_input = ManagementTokenInput {
        name: "CI Token".to_owned(),
        scopes: vec!["read".to_owned(), "keys".to_owned()],
        expires_at: Some(now + Duration::days(30)),
        project_ids: Some(vec![new_uuid_v7()]),
    };
    assert!(validate_management_token_at(&valid_input, now).is_ok());

    let non_delegable = ManagementTokenInput {
        scopes: vec!["self".to_owned()],
        ..valid_input.clone()
    };
    assert!(validate_management_token_at(&non_delegable, now).is_err());

    let too_far = ManagementTokenInput {
        expires_at: Some(now + Duration::days(367)),
        ..valid_input
    };
    assert!(validate_management_token_at(&too_far, now).is_err());

    let policy = RoleMappingPolicy {
        default_role: Some("viewer".to_owned()),
        email_mappings: vec![RoleMapping {
            claim_value: "boss@example.com".to_owned(),
            role: "owner".to_owned(),
        }],
        group_mappings: vec![
            RoleMapping {
                claim_value: "eng".to_owned(),
                role: "developer".to_owned(),
            },
            RoleMapping {
                claim_value: "ops".to_owned(),
                role: "operator".to_owned(),
            },
        ],
    };
    assert_eq!(
        resolve_mapped_role(&policy, "BOSS@example.com", &[]),
        "owner"
    );
    assert_eq!(
        resolve_mapped_role(
            &policy,
            "dev@example.com",
            &["eng".to_owned(), "ops".to_owned()]
        ),
        "operator"
    );
    assert_eq!(
        resolve_mapped_role(&policy, "guest@example.com", &[]),
        "viewer"
    );
    assert!(
        validate_role_mappings(
            &[
                RoleMapping {
                    claim_value: "a@b.com".to_owned(),
                    role: "owner".to_owned()
                },
                RoleMapping {
                    claim_value: "A@B.COM".to_owned(),
                    role: "viewer".to_owned()
                },
            ],
            &[],
            "email_mappings",
            "group_mappings",
            "invalid",
        )
        .is_err()
    );
}

struct StubAuth(Result<Option<Authority>, RuntimeError>);

impl Authenticator for StubAuth {
    fn authenticate(&self, _secret: &str) -> Result<Option<Authority>, RuntimeError> {
        match &self.0 {
            Ok(opt) => Ok(opt.clone()),
            Err(RuntimeError::StaleAuthority) => Err(RuntimeError::StaleAuthority),
            Err(RuntimeError::PausedKey) => Err(RuntimeError::PausedKey),
            Err(_) => Err(RuntimeError::InvalidKey),
        }
    }
}

#[test]
fn consumer_ip_and_key_auth_matrix() {
    let trusted: Vec<IpNet> = vec!["10.0.0.0/8".parse().unwrap()];
    let mut headers = HeaderMap::new();
    headers.insert("x-forwarded-for", "203.0.113.5, 10.1.2.3".parse().unwrap());
    let proxy_peer = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(10, 0, 0, 1)), 443);
    assert_eq!(
        consumer::client_ip(&headers, Some(proxy_peer), &trusted),
        "203.0.113.5"
    );
    let untrusted_peer = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(198, 51, 100, 9)), 443);
    assert_eq!(
        consumer::client_ip(&headers, Some(untrusted_peer), &trusted),
        "198.51.100.9"
    );

    assert_eq!(
        browser_hint("Mozilla/5.0 (Macintosh) Chrome/120.0"),
        "Chrome on macOS"
    );

    let now: DateTime<Utc> = Utc::now();
    let auth = StubAuth(Ok(Some(Authority {
        policy: KeyPolicy {
            scopes: vec!["inference".to_owned()],
            allowed_cidrs: vec!["203.0.113.0/24".to_owned()],
            ..KeyPolicy::default()
        },
        ..Authority::default()
    })));
    assert!(
        consumer::authenticate(
            Some(&auth),
            &headers,
            Some(proxy_peer),
            "olp_abc",
            "inference",
            &trusted,
            now
        )
        .is_ok()
    );
    let wrong_scope = consumer::authenticate(
        Some(&auth),
        &headers,
        Some(proxy_peer),
        "olp_abc",
        "models_read",
        &trusted,
        now,
    )
    .unwrap_err();
    assert_eq!(wrong_scope.status, 403);
    let wrong_ip = consumer::authenticate(
        Some(&auth),
        &headers,
        Some(untrusted_peer),
        "olp_abc",
        "inference",
        &trusted,
        now,
    )
    .unwrap_err();
    assert_eq!(wrong_ip.status, 403);
    assert_eq!(wrong_ip.code, "ip_not_allowed");
}

#[tokio::test]
async fn core_routes_pass_openapi_contract_validation() {
    let installation = new_uuid_v7();
    let pool = PgPoolOptions::new()
        .connect_lazy("postgres://olp:olp@127.0.0.1:5432/olp")
        .unwrap();
    let auth = Arc::new(AuthKey::new(&[1_u8; 32], &installation));
    let keys = Arc::new(KeyRing::from_raw_keys(1, &[(1, [2_u8; 32])]).unwrap());
    let server = Arc::new(AccessServer::new(AccessConfig {
        pool,
        installation,
        origin: "https://console.example.com".to_owned(),
        auth,
        keys,
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: true,
        local_login_disabled: false,
    }));
    let state = Arc::new(IdentityState::new(IdentityConfig::new(
        Arc::clone(&server),
        IdentityHttpClient::new().unwrap(),
    )));
    let router = ManagementRouter::new(Arc::clone(&server)).unwrap();
    let router = olp_mgmt_identity::register(router, &state).unwrap();
    let registered = router.registered_patterns();
    for expected in [
        "GET /api/v1/setup/status",
        "POST /api/v1/setup",
        "GET /api/v1/auth/capabilities",
        "POST /api/v1/sessions",
        "GET /api/v1/sessions",
        "GET /api/v1/sessions/current",
        "DELETE /api/v1/sessions/current",
        "DELETE /api/v1/sessions/{session_id}",
        "GET /api/v1/profile",
        "PATCH /api/v1/profile",
        "POST /api/v1/profile/password",
        "POST /api/v1/profile/password/enroll",
        "POST /api/v1/profile/reauthenticate",
        "GET /api/v1/users",
        "GET /api/v1/users/{user_id}",
        "PATCH /api/v1/users/{user_id}",
        "GET /api/v1/profile/mfa",
        "POST /api/v1/profile/mfa/challenge",
        "POST /api/v1/profile/mfa/enroll",
        "POST /api/v1/profile/mfa/recovery-codes",
        "DELETE /api/v1/profile/mfa/factors/{factor_id}",
        "POST /api/v1/auth/mfa/enroll",
        "POST /api/v1/auth/mfa/verify",
        "GET /api/v1/invitations",
        "POST /api/v1/invitations",
        "DELETE /api/v1/invitations/{invitation_id}",
        "POST /api/v1/invitations/accept",
        "GET /api/v1/management-tokens",
        "POST /api/v1/management-tokens",
        "GET /api/v1/management-tokens/{management_token_id}",
        "POST /api/v1/management-tokens/{management_token_id}/revoke",
        "PUT /api/v1/provisioning/{source}/users/{external_id}",
        "DELETE /api/v1/provisioning/{source}/users/{external_id}",
    ] {
        assert!(
            registered.contains(expected),
            "missing core contract route: {expected}"
        );
    }

    let expected_openapi = collect_identity_openapi_operations();
    assert_eq!(expected_openapi.len(), 147);
    for op in &expected_openapi {
        assert!(
            registered.contains(op),
            "olp-mgmt-identity missing declared OpenAPI operation: {op}"
        );
    }
    // Registered count = 147 identity/tenancy ops + GET /api/v1/openapi.json builtin.
    assert_eq!(registered.len(), 148);
}

fn collect_identity_openapi_operations() -> Vec<String> {
    let manifest_dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR"));
    let openapi_dir = manifest_dir.join("../../management/openapi");
    let tags = [
        "setup.json",
        "sessions.json",
        "users.json",
        "invitations.json",
        "management-tokens.json",
        "oidc.json",
        "saml.json",
        "scim.json",
        "provisioning.json",
        "api-keys.json",
        "access.json",
        "organizations.json",
        "projects.json",
        "budget-groups.json",
        "budgets.json",
        "settings.json",
        "branding.json",
    ];
    let mut ops = Vec::new();
    for file in tags {
        let raw = std::fs::read_to_string(openapi_dir.join(file)).unwrap_or_default();
        let doc: serde_json::Value = serde_json::from_str(&raw).unwrap_or_default();
        if let Some(paths) = doc.get("paths").and_then(serde_json::Value::as_object) {
            for (path, methods) in paths {
                let Some(method_map) = methods.as_object() else {
                    continue;
                };
                for method in ["get", "post", "put", "patch", "delete"] {
                    if method_map.contains_key(method) {
                        let pattern = format!("{} {path}", method.to_ascii_uppercase());
                        if pattern != "GET /api/v1/overview" {
                            ops.push(pattern);
                        }
                    }
                }
            }
        }
    }
    ops
}
