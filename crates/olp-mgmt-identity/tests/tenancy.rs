use std::collections::BTreeMap;
use std::sync::Arc;

use base64::Engine;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use chrono::{Duration, Utc};
use http::{HeaderMap, HeaderValue, header};
use jsonwebtoken::{Algorithm, EncodingKey, Header, encode};
use olp_access::{AccessConfig, AccessServer, ManagementRouter};
use olp_domain::authority::{
    AdmissionLimits, AttributionBudgets, BudgetPolicy, EndUserPolicy, LimitTemplates, RouteGroups,
    SecretOverlap,
};
use olp_domain::ids::new_uuid_v7;
use olp_mgmt_identity::budgets::{
    BudgetGroupInput, BudgetTarget, validate_and_normalize_budget_group, validate_budget_target,
    validate_increase_terms,
};
use olp_mgmt_identity::keys::{
    KeyInput, OverlapRecorder, PauseReplica, StoredKeyPolicy, decode_rotation_body,
    generate_api_key_secret, pause_enforced, validate_and_normalize_key, validate_key_cidrs,
    validate_key_patch, workload_key_id,
};
use olp_mgmt_identity::projects::{
    normalize_attribution_budgets, normalize_budget_policy, normalize_limit_templates,
    resolve_limit_template, validate_member_role, validate_organization_name,
    validate_project_name, validate_route_groups_input,
};
use olp_mgmt_identity::settings::{
    derive_accent, normalize_accent, validate_accent, validate_branding, validate_budget_time_zone,
    validate_setting_value, validate_trace_url_template,
};
use olp_mgmt_identity::workload::{
    Config as WorkloadConfig, KeyFamily, Mapping as WorkloadMapping, Token as WorkloadToken,
    WorkloadError, parse_keys, validate_workload_config,
};
use olp_mgmt_identity::{IdentityConfig, IdentityState};
use olp_platform::egress::IdentityHttpClient;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing, digest_end_user};
use p256::SecretKey as P256SecretKey;
use p256::pkcs8::EncodePrivateKey;
use serde_json::{Map, Value, json};
use sqlx::postgres::PgPoolOptions;

fn unwrap_ok<T, E: std::fmt::Display>(res: Result<T, E>, ctx: &str) -> T {
    match res {
        Ok(v) => v,
        Err(err) => panic!("{ctx}: {err}"),
    }
}

fn unwrap_some<T>(opt: Option<T>, ctx: &str) -> T {
    match opt {
        Some(v) => v,
        None => panic!("expected Some for {ctx}"),
    }
}

fn test_state() -> (Arc<AccessServer>, Arc<IdentityState>) {
    let pool = unwrap_ok(
        PgPoolOptions::new().connect_lazy("postgres://olp:olp@127.0.0.1:1/olp"),
        "connect_lazy",
    );
    let auth = Arc::new(AuthKey::new(&[0x42; 32], "inst-tenancy-test"));
    let keys = Arc::new(unwrap_ok(
        KeyRing::from_raw_keys(1, &[(1, [0x11; 32])]),
        "keyring",
    ));
    let access = Arc::new(AccessServer::new(AccessConfig {
        pool,
        installation: "inst-tenancy-test".to_owned(),
        origin: "https://console.example.test".to_owned(),
        auth,
        keys,
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: true,
        local_login_disabled: false,
    }));
    let http_client = unwrap_ok(IdentityHttpClient::new(), "identity http client");
    let state = Arc::new(IdentityState::new(IdentityConfig::new(
        Arc::clone(&access),
        http_client,
    )));
    (access, state)
}

#[test]
fn api_key_secret_prefix_digest_and_end_user_scoping() {
    let (lookup, secret) = generate_api_key_secret();
    assert_ne!(lookup, "");
    let rest = unwrap_some(secret.strip_prefix("olp_"), "olp_ prefix");
    let (extracted_lookup, body) = unwrap_some(rest.split_once('_'), "lookup separator");
    assert_eq!(extracted_lookup, lookup);
    assert_ne!(body, "");

    let auth = AuthKey::new(&[0x55; 32], "inst-key-test");
    let digest = auth.digest(DigestPurpose::ApiKey, &secret);
    assert!(auth.verify(DigestPurpose::ApiKey, &secret, &digest));
    assert!(!auth.verify(DigestPurpose::ApiKey, "olp_wrong_secret", &digest));

    let eu_a = digest_end_user(
        &auth,
        Some("01955555-5555-7555-8555-555555555555"),
        "user-1",
    );
    let eu_b = digest_end_user(&auth, None, "user-1");
    assert_eq!(eu_a.len(), 64);
    assert_ne!(eu_a, eu_b);

    let id1 = workload_key_id("abc123digest");
    let id2 = workload_key_id("abc123digest");
    let id3 = workload_key_id("otherdigest");
    assert_eq!(id1, id2);
    assert_ne!(id1, id3);
    assert_eq!(id1.get_version_num(), 5);
}

#[test]
fn api_key_cidr_and_policy_validation() {
    assert!(validate_key_cidrs(&["203.0.113.0/24".to_owned(), "2001:db8::/32".to_owned()]).is_ok());
    assert!(validate_key_cidrs(&["::ffff:203.0.113.0/120".to_owned()]).is_err());
    assert!(
        validate_key_cidrs(&["203.0.113.1/24".to_owned(), "203.0.113.2/24".to_owned()]).is_err()
    );
    let too_many: Vec<String> = (0..65).map(|i| format!("10.0.{i}.0/24")).collect();
    assert!(validate_key_cidrs(&too_many).is_err());

    let valid = KeyInput {
        name: "prod-key".to_owned(),
        policy: StoredKeyPolicy {
            rotation_interval_days: Some(30),
            priority: Some("normal".to_owned()),
            max_priority: Some("high".to_owned()),
            daily_cost_limit: Some(" 12.50 ".to_owned()),
            ..StoredKeyPolicy::default()
        },
        ..KeyInput::default()
    };
    let normalized = unwrap_ok(validate_and_normalize_key(valid, true), "valid key");
    assert_eq!(normalized.policy.daily_cost_limit.as_deref(), Some("12.50"));

    let bad_priority = KeyInput {
        name: "bad-prio".to_owned(),
        policy: StoredKeyPolicy {
            priority: Some("critical".to_owned()),
            max_priority: Some("normal".to_owned()),
            ..StoredKeyPolicy::default()
        },
        ..KeyInput::default()
    };
    assert_eq!(
        validate_and_normalize_key(bad_priority, false)
            .err()
            .and_then(|p| p.field)
            .as_deref(),
        Some("priority")
    );

    let missing_eu_source = KeyInput {
        name: "eu-key".to_owned(),
        policy: StoredKeyPolicy {
            end_user_policy: Some(EndUserPolicy::default()),
            end_user_source: None,
            ..StoredKeyPolicy::default()
        },
        ..KeyInput::default()
    };
    assert_eq!(
        validate_and_normalize_key(missing_eu_source, false)
            .err()
            .and_then(|p| p.field)
            .as_deref(),
        Some("end_user_source")
    );

    let null_routes = KeyInput {
        name: "null-routes".to_owned(),
        policy: StoredKeyPolicy {
            allowed_routes: None,
            ..StoredKeyPolicy::default()
        },
        ..KeyInput::default()
    };
    assert_eq!(
        validate_and_normalize_key(null_routes, false)
            .err()
            .and_then(|p| p.field)
            .as_deref(),
        Some("allowed_routes")
    );

    let past_expiry = KeyInput {
        name: "expired-key".to_owned(),
        policy: StoredKeyPolicy {
            expires_at: Some(Utc::now() - Duration::minutes(5)),
            ..StoredKeyPolicy::default()
        },
        ..KeyInput::default()
    };
    assert!(validate_and_normalize_key(past_expiry.clone(), true).is_err());
    assert!(validate_and_normalize_key(past_expiry, false).is_ok());
}

#[tokio::test]
async fn api_key_patch_rotation_pause_and_overlap_recorder() {
    let mut good_patch = Map::new();
    good_patch.insert("name".to_owned(), Value::String("renamed".to_owned()));
    assert!(validate_key_patch(&good_patch).is_ok());

    let mut bad_null = Map::new();
    bad_null.insert("scopes".to_owned(), Value::Null);
    assert!(validate_key_patch(&bad_null).is_err());

    let mut unknown = Map::new();
    unknown.insert("bogus_field".to_owned(), Value::Bool(true));
    assert!(validate_key_patch(&unknown).is_err());

    let empty_headers = HeaderMap::new();
    assert_eq!(
        unwrap_ok(decode_rotation_body(&empty_headers, b""), "empty rotation"),
        (None, 0)
    );

    let mut json_headers = HeaderMap::new();
    json_headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    let (map, overlap) = unwrap_ok(
        decode_rotation_body(
            &json_headers,
            br#"{"overlap_seconds":300,"daily_cost_limit":"5.00"}"#,
        ),
        "valid rotation",
    );
    assert_eq!(overlap, 300);
    assert!(map.is_some());
    assert!(decode_rotation_body(&json_headers, br#"{"overlap_seconds":86401}"#).is_err());
    assert!(decode_rotation_body(&json_headers, br#"{"name":"nope"}"#).is_err());

    assert!(!pause_enforced(Some(5), &[]));
    assert!(pause_enforced(
        Some(5),
        &[
            PauseReplica {
                gateway_instance: "gw-1".to_owned(),
                authority_sequence: Some(5),
            },
            PauseReplica {
                gateway_instance: "gw-2".to_owned(),
                authority_sequence: Some(7),
            },
        ]
    ));
    assert!(!pause_enforced(
        Some(5),
        &[PauseReplica {
            gateway_instance: "gw-1".to_owned(),
            authority_sequence: Some(4),
        }]
    ));

    let pool = unwrap_ok(
        PgPoolOptions::new().connect_lazy("postgres://olp:olp@127.0.0.1:1/olp"),
        "connect_lazy",
    );
    let recorder = OverlapRecorder::new(pool);
    let now = Utc::now();
    recorder.observe(
        "key-1",
        SecretOverlap {
            lookup_id: "lk-1".to_owned(),
            expires_at: now + Duration::minutes(10),
        },
        now,
    );
    assert!(recorder.pending_failures("key-1").is_empty());
}

fn sample_workload_config(project_id: &str) -> WorkloadConfig {
    WorkloadConfig {
        name: "github-actions".to_owned(),
        issuer: "https://token.actions.githubusercontent.com".to_owned(),
        jwks_url: "https://token.actions.githubusercontent.com/.well-known/jwks".to_owned(),
        enabled: true,
        audiences: vec!["https://olp.example.test".to_owned()],
        algorithms: vec!["ES256".to_owned()],
        max_lifetime_seconds: 3600,
        disabled_key_ids: Vec::new(),
        mappings: vec![WorkloadMapping {
            agent_principal: false,
            name: "ci-runner".to_owned(),
            match_claims: BTreeMap::from([("/repository".to_owned(), "org/repo".to_owned())]),
            project_id: project_id.to_owned(),
            limit_template: "default-tier".to_owned(),
            route_groups: vec!["chat-routes".to_owned()],
            allowed_toolsets: Vec::new(),
            allowed_agents: Vec::new(),
            scopes: vec!["inference".to_owned()],
            end_user_claim: Some("/actor".to_owned()),
            allow_provider_state: false,
        }],
    }
}

#[test]
fn workload_config_validation_and_es256_jwt_verification() {
    let project_id = new_uuid_v7();
    let cfg = sample_workload_config(&project_id);
    assert!(cfg.validate().is_ok());
    assert!(validate_workload_config(&cfg).is_ok());

    let mut http_cfg = cfg.clone();
    http_cfg.jwks_url = "http://token.actions.githubusercontent.com/jwks".to_owned();
    assert!(http_cfg.validate().is_ok());
    assert!(validate_workload_config(&http_cfg).is_err());

    let mut bad_agent = cfg.clone();
    bad_agent.mappings[0].agent_principal = true;
    assert_eq!(bad_agent.validate(), Err(WorkloadError::InvalidConfig));

    let secret = unwrap_ok(P256SecretKey::from_bytes(&[7_u8; 32].into()), "p256 key");
    let pub_point = secret.public_key().to_sec1_bytes();
    assert_eq!(pub_point.len(), 65);
    let x_b64 = URL_SAFE_NO_PAD.encode(&pub_point[1..33]);
    let y_b64 = URL_SAFE_NO_PAD.encode(&pub_point[33..65]);

    let jwks = json!({
        "keys": [{
            "kty": "EC",
            "crv": "P-256",
            "kid": "es256-k1",
            "use": "sig",
            "alg": "ES256",
            "x": x_b64,
            "y": y_b64
        }]
    });
    let parsed_keys = unwrap_ok(parse_keys(jwks.to_string().as_bytes()), "parse jwks");
    assert_eq!(parsed_keys["es256-k1"].family, KeyFamily::EcP256);

    let private_jwks = json!({
        "keys": [{
            "kty": "EC",
            "crv": "P-256",
            "kid": "es256-k1",
            "x": x_b64,
            "y": y_b64,
            "d": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
        }]
    });
    assert_eq!(
        parse_keys(private_jwks.to_string().as_bytes()).err(),
        Some(WorkloadError::Keys)
    );

    let pkcs8_der = unwrap_ok(secret.to_pkcs8_der(), "pkcs8 der");
    let encoding_key = EncodingKey::from_ec_der(pkcs8_der.as_bytes());
    let now = Utc::now();
    let claims = json!({
        "iss": cfg.issuer,
        "sub": "repo:org/repo:ref:refs/heads/main",
        "aud": "https://olp.example.test",
        "iat": now.timestamp() - 10,
        "exp": now.timestamp() + 600,
        "repository": "org/repo",
        "actor": "ci-bot",
        "scp": "access_as_user"
    });
    let mut header = Header::new(Algorithm::ES256);
    header.kid = Some("es256-k1".to_owned());
    let jwt = unwrap_ok(encode(&header, &claims, &encoding_key), "sign jwt");

    let token = unwrap_ok(WorkloadToken::parse(&jwt), "parse token");
    assert_eq!(token.issuer(), cfg.issuer);
    assert_eq!(token.key_id(), "es256-k1");
    assert!(token.allowed(&cfg, now));

    let identity = unwrap_ok(token.verify(&cfg, &parsed_keys, now), "verify token");
    assert_eq!(identity.subject, "repo:org/repo:ref:refs/heads/main");
    assert_eq!(identity.mapping.name, "ci-runner");
    assert_eq!(identity.end_user, "ci-bot");

    let assertion = unwrap_ok(
        token.entra_user(&cfg.issuer, "https://olp.example.test", now),
        "entra user",
    );
    assert_eq!(assertion.token(), jwt);
    assert_eq!(format!("{assertion}"), "[redacted user assertion]");

    let mut disabled_cfg = cfg.clone();
    disabled_cfg.disabled_key_ids = vec!["es256-k1".to_owned()];
    assert!(!token.allowed(&disabled_cfg, now));
    assert_eq!(
        token.verify(&disabled_cfg, &parsed_keys, now),
        Err(WorkloadError::Token)
    );
}

#[test]
fn projects_route_groups_limit_templates_and_budget_math() {
    assert_eq!(
        unwrap_ok(validate_project_name("  Core Platform  "), "project name"),
        "Core Platform"
    );
    assert!(validate_organization_name("   ").is_err());
    assert!(validate_member_role("manager").is_ok());
    assert!(validate_member_role("viewer").is_ok());
    assert!(validate_member_role("admin").is_err());

    let mut groups = RouteGroups::new();
    groups.insert(
        "chat-prod".to_owned(),
        vec!["gpt-4o".to_owned(), "claude-3".to_owned()],
    );
    assert!(validate_route_groups_input(Some(&groups)).is_ok());

    let mut templates = LimitTemplates::new();
    templates.insert(
        "standard".to_owned(),
        AdmissionLimits {
            requests_per_minute: Some(120),
            daily_cost_limit: Some("50.00".to_owned()),
            ..AdmissionLimits::default()
        },
    );
    let normalized = unwrap_ok(normalize_limit_templates(&templates), "templates");
    let resolved = unwrap_ok(
        resolve_limit_template(
            &normalized,
            Some("standard"),
            &AdmissionLimits {
                requests_per_minute: Some(60),
                daily_cost_limit: Some("75.00".to_owned()),
                ..AdmissionLimits::default()
            },
        ),
        "resolve template",
    );
    assert_eq!(resolved.requests_per_minute, Some(60));
    assert_eq!(resolved.daily_cost_limit.as_deref(), Some("50.00"));
    assert!(
        resolve_limit_template(&normalized, Some("missing"), &AdmissionLimits::default()).is_err()
    );

    let attr_budgets = AttributionBudgets::from([(
        "team".to_owned(),
        BTreeMap::from([(
            "core".to_owned(),
            BudgetPolicy {
                daily_cost_limit: Some("25.00".to_owned()),
                ..BudgetPolicy::default()
            },
        )]),
    )]);
    assert!(normalize_attribution_budgets(&attr_budgets).is_ok());
    assert!(
        normalize_budget_policy(Some(&BudgetPolicy {
            daily_cost_limit: Some("10.00".to_owned()),
            ..BudgetPolicy::default()
        }))
        .is_ok()
    );

    let group_input = BudgetGroupInput {
        name: "shared-pool".to_owned(),
        project_id: Some(new_uuid_v7()),
        limit_template: None,
        requests_per_minute: Some(500),
        tokens_per_minute: Some(100_000),
        max_concurrency: Some(10),
        daily_cost_limit: Some("100.00".to_owned()),
        weekly_cost_limit: None,
        monthly_cost_limit: Some("2500.00".to_owned()),
        cost_basis: "cost".to_owned(),
    };
    assert!(validate_and_normalize_budget_group(&group_input).is_ok());

    let target = BudgetTarget {
        kind: "api_key".to_owned(),
        id: new_uuid_v7(),
        ..BudgetTarget::default()
    };
    assert!(validate_budget_target(&target).is_ok());
    assert!(validate_increase_terms("day", "15.00", "Traffic spike").is_ok());
    assert!(validate_increase_terms("week", "15.00", "Weekly bump").is_ok());
    assert!(validate_increase_terms("month", "15.00", "Monthly bump").is_ok());
    assert!(validate_increase_terms("hourly", "15.00", "Bad window").is_err());
    assert!(validate_increase_terms("day", "0", "Zero amount").is_err());
}

#[test]
fn settings_accent_branding_and_timezone_validation() {
    assert!(validate_accent("#1a73e8").is_ok());
    assert_eq!(
        unwrap_ok(normalize_accent("#1A73E8"), "normalize accent"),
        "#1a73e8"
    );
    assert!(validate_accent("blue").is_err());
    let scale = unwrap_ok(derive_accent("#1a73e8"), "derive accent");
    assert!(scale.s500.starts_with('#'));
    assert!(scale.s300.starts_with('#'));
    assert!(scale.s700.starts_with('#'));

    assert!(validate_trace_url_template(
        "https://traces.example.test/t/{trace_id}"
    ));
    assert!(validate_trace_url_template(""));
    assert!(!validate_trace_url_template(
        "http://traces.example.test/t/{trace_id}"
    ));
    assert!(!validate_trace_url_template(
        "https://traces.example.test/no-placeholder"
    ));

    assert!(validate_budget_time_zone("UTC").is_ok());
    assert!(validate_budget_time_zone("America/New_York").is_ok());
    assert!(validate_budget_time_zone("").is_err());
    assert!(validate_budget_time_zone("Local").is_err());
    assert!(validate_budget_time_zone("../UTC").is_err());

    assert!(validate_setting_value("retention.requests_days", "30").is_ok());
    assert!(validate_setting_value("retention.requests_days", "0").is_err());
    assert!(validate_setting_value("guardrails.stream_window_bytes", "65536").is_ok());
    assert!(validate_setting_value("guardrails.stream_window_bytes", "128").is_err());
    assert!(validate_setting_value("limits.valkey_unavailable", "fail_closed").is_ok());
    assert!(validate_setting_value("limits.valkey_unavailable", "invalid").is_err());
    assert!(validate_setting_value("unknown.setting", "1").is_err());

    assert!(validate_branding("Acme Gateway", Some(""), Some("#1a73e8")).is_ok());
    assert!(validate_branding("Acme Gateway", None, Some("#1a73e8")).is_err());

    let fake_png = format!("data:image/png;base64,{}", STANDARD.encode(b"not-a-png"));
    assert!(validate_branding("Acme Gateway", Some(&fake_png), Some("#1a73e8")).is_err());
}

const ALL_TENANCY_ROUTES: [&str; 73] = [
    // API Keys (10)
    "GET /api/v1/api-keys",
    "POST /api/v1/api-keys",
    "GET /api/v1/api-keys/{api_key_id}",
    "PATCH /api/v1/api-keys/{api_key_id}",
    "POST /api/v1/api-keys/{api_key_id}/revoke",
    "POST /api/v1/api-keys/{api_key_id}/rotate",
    "POST /api/v1/api-keys/{api_key_id}/pause",
    "POST /api/v1/api-keys/{api_key_id}/resume",
    "GET /api/v1/api-keys/{api_key_id}/pause-rollout",
    "POST /api/v1/api-keys/{api_key_id}/end-user",
    // Workload Identity (4)
    "GET /api/v1/workload-issuers",
    "POST /api/v1/workload-issuers",
    "GET /api/v1/workload-issuers/{issuer_id}",
    "PUT /api/v1/workload-issuers/{issuer_id}",
    // Organizations (16)
    "GET /api/v1/organizations",
    "POST /api/v1/organizations",
    "GET /api/v1/organizations/{organization_id}",
    "PATCH /api/v1/organizations/{organization_id}",
    "GET /api/v1/organizations/{organization_id}/members",
    "PUT /api/v1/organizations/{organization_id}/members/{user_id}",
    "DELETE /api/v1/organizations/{organization_id}/members/{user_id}",
    "GET /api/v1/organizations/{organization_id}/budget",
    "PUT /api/v1/organizations/{organization_id}/budget",
    "GET /api/v1/organizations/{organization_id}/projects",
    "POST /api/v1/organizations/{organization_id}/projects",
    "GET /api/v1/organizations/{organization_id}/projects/{project_id}",
    "PATCH /api/v1/organizations/{organization_id}/projects/{project_id}",
    "GET /api/v1/organizations/{organization_id}/projects/{project_id}/members",
    "PUT /api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}",
    "DELETE /api/v1/organizations/{organization_id}/projects/{project_id}/members/{user_id}",
    // Projects & Installation Budget (23)
    "GET /api/v1/projects",
    "POST /api/v1/projects",
    "GET /api/v1/project-memberships",
    "GET /api/v1/projects/{project_id}",
    "PATCH /api/v1/projects/{project_id}",
    "DELETE /api/v1/projects/{project_id}",
    "GET /api/v1/projects/{project_id}/members",
    "PUT /api/v1/projects/{project_id}/members/{user_id}",
    "DELETE /api/v1/projects/{project_id}/members/{user_id}",
    "GET /api/v1/projects/{project_id}/limit-templates",
    "PUT /api/v1/projects/{project_id}/limit-templates",
    "GET /api/v1/projects/{project_id}/route-groups",
    "PUT /api/v1/projects/{project_id}/route-groups",
    "GET /api/v1/projects/{project_id}/budget",
    "PUT /api/v1/projects/{project_id}/budget",
    "GET /api/v1/projects/{project_id}/attribution-budgets",
    "PUT /api/v1/projects/{project_id}/attribution-budgets",
    "GET /api/v1/projects/{project_id}/attribution-policy",
    "PUT /api/v1/projects/{project_id}/attribution-policy",
    "GET /api/v1/projects/{project_id}/end-user-policy",
    "PUT /api/v1/projects/{project_id}/end-user-policy",
    "GET /api/v1/budgets/installation",
    "PUT /api/v1/budgets/installation",
    // Budgets (15)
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
    // Settings & Branding (5)
    "GET /api/v1/settings",
    "GET /api/v1/settings/{key}",
    "PUT /api/v1/settings/{key}",
    "GET /api/v1/branding",
    "PUT /api/v1/branding",
];

#[tokio::test]
async fn all_seventy_three_tenancy_routes_register_cleanly() {
    let (access, state) = test_state();
    let router = unwrap_ok(ManagementRouter::new(Arc::clone(&access)), "router init");
    let router = unwrap_ok(olp_mgmt_identity::register(router, &state), "register all");
    let registered = router.registered_patterns();
    for expected in ALL_TENANCY_ROUTES {
        assert!(
            registered.contains(expected),
            "missing registered route: {expected}"
        );
    }
}
