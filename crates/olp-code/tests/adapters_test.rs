use std::collections::BTreeMap;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, Duration, TimeZone, Utc};
use olp_code::adapter::{
    AllowanceSignal, CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE, CooldownScope, all_vendors,
    allowance_signal_for_profile, classify_edge, for_connection, lookup, profile_adapters,
    route_client, route_client_protocol, route_clients, route_endpoint, validate_registry,
    with_cycle_reset,
};
use olp_code::auth::{antigravity, claude, codex};
use olp_code::{
    Adapter, CooldownClass, Dispatch, GrantCredential, Headers, Protocol, Route, plans,
};
use olp_connectors::{AuthMode, ConnectorKind};
use olp_domain::ids;

fn must_some<T>(opt: Option<T>, msg: &str) -> T {
    let Some(v) = opt else {
        panic!("expected Some: {msg}");
    };
    v
}

fn must_ok<T, E: std::fmt::Debug>(res: Result<T, E>, msg: &str) -> T {
    match res {
        Ok(v) => v,
        Err(err) => panic!("expected Ok ({msg}): {err:?}"),
    }
}

fn fixed_now() -> DateTime<Utc> {
    must_some(Utc.with_ymd_and_hms(2026, 5, 15, 12, 0, 0).single(), "now")
}

fn make_codex_jwt(account: &str, user: &str, exp: i64) -> String {
    let header = URL_SAFE_NO_PAD.encode(br#"{"alg":"RS256","typ":"JWT"}"#);
    let payload_json = serde_json::json!({
        "iss": codex::ISSUER,
        "aud": [codex::CLIENT_ID],
        "exp": exp,
        "https://api.openai.com/auth": {
            "chatgpt_account_id": account,
            "chatgpt_user_id": user,
            "chatgpt_plan_type": "plus"
        }
    });
    let payload = URL_SAFE_NO_PAD.encode(must_ok(serde_json::to_vec(&payload_json), "jwt payload"));
    format!("{header}.{payload}.sig")
}

#[test]
fn registry_validates_all_eight_adapters_and_profiles() {
    must_ok(validate_registry(), "validate_registry");
    let vendors = all_vendors();
    assert_eq!(vendors.len(), 8);

    let expected = [
        (Adapter::Codex, codex::PROFILE_ID),
        (Adapter::Claude, claude::PROFILE_ID),
        (Adapter::Antigravity, antigravity::PROFILE_ID),
        (Adapter::OpenCodeGo, plans::OPENCODE_GO_PROFILE),
        (Adapter::ZaiCoding, plans::ZAI_PROFILE),
        (Adapter::MiniMaxPlan, plans::MINIMAX_PROFILE),
        (Adapter::KimiCode, plans::KIMI_PROFILE),
        (Adapter::QwenTokenPlan, plans::QWEN_TOKEN_PLAN_PROFILE),
    ];
    for (adapter, profile) in expected {
        let vendor = must_some(lookup(adapter), "lookup adapter");
        assert_eq!(vendor.adapter, adapter);
        assert!(vendor.profiles().contains(&profile));
        let conn_vendor = must_some(
            for_connection(ConnectorKind::Plugin, AuthMode::Grant, profile),
            "for_connection",
        );
        assert_eq!(conn_vendor.adapter, adapter);
        assert!(vendor.address(profile).is_some());
    }

    assert!(for_connection(ConnectorKind::OpenAi, AuthMode::Grant, codex::PROFILE_ID).is_none());
    assert!(for_connection(ConnectorKind::Plugin, AuthMode::ApiKey, codex::PROFILE_ID).is_none());
    assert!(profile_adapters().len() >= 12);

    let codex_sig = must_some(
        allowance_signal_for_profile(ConnectorKind::Plugin, AuthMode::Grant, codex::PROFILE_ID),
        "codex signal",
    );
    assert_eq!(codex_sig.signal, AllowanceSignal::Proven);
    let minimax_sig = must_some(
        allowance_signal_for_profile(
            ConnectorKind::Plugin,
            AuthMode::Grant,
            plans::MINIMAX_PROFILE,
        ),
        "minimax signal",
    );
    assert_eq!(minimax_sig.signal, AllowanceSignal::RemainsUnqualified);
    assert!(!minimax_sig.active_qualified);
}

#[test]
fn route_translations_and_model_protocol_dispatch() {
    let mut route = Route::default();
    let codex_vendor = must_some(lookup(Adapter::Codex), "codex");
    assert!(route_endpoint(&route, &codex_vendor, "responses").is_some());
    assert!(route_endpoint(&route, &codex_vendor, "v1/chat/completions").is_none());
    assert!(route_endpoint(&route, &codex_vendor, "v1/messages").is_none());
    assert_eq!(route_clients(&route, &codex_vendor), vec![CLIENT_CODEX]);

    route.chat_to_codex = true;
    route.messages_to_codex = true;
    assert!(route_endpoint(&route, &codex_vendor, "v1/chat/completions").is_some());
    assert!(route_endpoint(&route, &codex_vendor, "v1/messages").is_some());
    assert_eq!(
        route_client_protocol(&route, &codex_vendor, CLIENT_OPENCODE, "gpt-5.4"),
        Some(Protocol::Chat)
    );
    assert_eq!(
        route_client_protocol(&route, &codex_vendor, CLIENT_CLAUDE_CODE, "gpt-5.4"),
        Some(Protocol::Messages)
    );
    assert!(route_client(&route, &codex_vendor, CLIENT_OPENCODE).is_some());

    let ag_vendor = must_some(lookup(Adapter::Antigravity), "antigravity");
    let mut ag_route = Route::default();
    assert!(route_endpoint(&ag_route, &ag_vendor, "v1/chat/completions").is_none());
    ag_route.chat_to_antigravity = true;
    assert!(route_endpoint(&ag_route, &ag_vendor, "v1/chat/completions").is_some());
    assert_eq!(
        route_client_protocol(&ag_route, &ag_vendor, CLIENT_OPENCODE, "gemini-2.5-pro"),
        Some(Protocol::Chat)
    );
    assert_eq!(
        route_client_protocol(&ag_route, &ag_vendor, CLIENT_OPENCODE, "claude-opus-4"),
        None
    );

    let oc_vendor = must_some(lookup(Adapter::OpenCodeGo), "opencode_go");
    assert_eq!(
        oc_vendor.protocol(CLIENT_CLAUDE_CODE, "minimax-m2.5"),
        Some(Protocol::Messages)
    );
    assert_eq!(oc_vendor.protocol(CLIENT_CLAUDE_CODE, "gpt-5"), None);
    assert_eq!(
        oc_vendor.protocol(CLIENT_OPENCODE, "gpt-5"),
        Some(Protocol::Responses)
    );
    assert_eq!(
        oc_vendor.protocol(CLIENT_OPENCODE, "glm-5"),
        Some(Protocol::Chat)
    );
}

#[test]
fn adapter_authorize_and_validate_credentials() {
    let now = fixed_now();
    let exp = (now + Duration::hours(1)).timestamp();

    let codex_vendor = must_some(lookup(Adapter::Codex), "codex");
    let jwt = make_codex_jwt("acct_1", "user_1", exp);
    let identity = must_ok(codex::TokenIdentity::parse(&jwt, now), "parse codex jwt");
    let cred = GrantCredential {
        access_token: jwt,
        facts: identity.facts(),
    };
    let secret = must_ok(serde_json::to_vec(&cred), "encode cred");
    let dispatch = Dispatch {
        adapter: Adapter::Codex,
        protocol: Protocol::Responses,
        client_path: "responses".to_owned(),
    };
    let auth = must_ok(
        codex_vendor.authorize(
            &secret,
            codex::PROFILE_ID,
            &identity.principal(),
            &dispatch,
            now,
        ),
        "codex authorize",
    );
    assert_eq!(auth.headers.get("Chatgpt-Account-Id"), Some("acct_1"));
    let ep = must_some(codex_vendor.endpoint("responses"), "responses endpoint");
    must_ok(
        codex_vendor.validate_authorization(&ep, &auth, &identity.principal()),
        "validate codex auth",
    );
    assert!(
        codex_vendor
            .validate_authorization(&ep, &auth, "wrong-principal")
            .is_err()
    );

    let claude_vendor = must_some(lookup(Adapter::Claude), "claude");
    let claude_facts = BTreeMap::from([
        ("account_uuid".to_owned(), ids::new_uuid_v7()),
        ("organization_uuid".to_owned(), ids::new_uuid_v7()),
    ]);
    let claude_principal = claude::principal(&claude_facts);
    let claude_cred = GrantCredential {
        access_token: "sk-ant-oat01-valid-token-value".to_owned(),
        facts: claude_facts,
    };
    let claude_auth = must_ok(
        claude_vendor.authorize(
            &must_ok(serde_json::to_vec(&claude_cred), "claude cred"),
            claude::PROFILE_ID,
            &claude_principal,
            &Dispatch {
                adapter: Adapter::Claude,
                protocol: Protocol::Messages,
                client_path: "v1/messages".to_owned(),
            },
            now,
        ),
        "claude authorize",
    );
    assert_eq!(
        claude_auth.headers.get("Anthropic-Beta"),
        Some(claude::OAUTH_BETA)
    );
}

#[test]
fn adapter_authorize_antigravity_and_key_plans() {
    let now = fixed_now();
    let ag_vendor = must_some(lookup(Adapter::Antigravity), "antigravity");
    let ag_principal = antigravity::principal("sub-123", "proj-abc");
    let ag_cred = GrantCredential {
        access_token: "ya29.access-token".to_owned(),
        facts: BTreeMap::from([
            ("subject".to_owned(), "sub-123".to_owned()),
            ("project_id".to_owned(), "proj-abc".to_owned()),
        ]),
    };
    let ag_auth = must_ok(
        ag_vendor.authorize(
            &must_ok(serde_json::to_vec(&ag_cred), "ag cred"),
            antigravity::PROFILE_ID,
            &ag_principal,
            &Dispatch {
                adapter: Adapter::Antigravity,
                protocol: Protocol::Chat,
                client_path: "v1/chat/completions".to_owned(),
            },
            now,
        ),
        "ag authorize",
    );
    assert_eq!(ag_auth.project_id, "proj-abc");

    let kimi_vendor = must_some(lookup(Adapter::KimiCode), "kimi");
    let raw_key = "sk-kimi-plan-secret-key-1234";
    let kimi_principal = plans::principal(plans::KIMI_PROFILE, raw_key);
    let kimi_secret = must_ok(
        serde_json::to_vec(&GrantCredential {
            access_token: raw_key.to_owned(),
            facts: BTreeMap::new(),
        }),
        "kimi cred",
    );
    let kimi_msg_auth = must_ok(
        kimi_vendor.authorize(
            &kimi_secret,
            plans::KIMI_PROFILE,
            &kimi_principal,
            &Dispatch {
                adapter: Adapter::KimiCode,
                protocol: Protocol::Messages,
                client_path: "v1/messages".to_owned(),
            },
            now,
        ),
        "kimi messages authorize",
    );
    assert_eq!(kimi_msg_auth.headers.get("X-Api-Key"), Some(raw_key));
}

#[test]
fn edge_and_vendor_classifiers_match_envelopes() {
    let now = fixed_now();
    let mut cf_headers = Headers::new();
    cf_headers.set("Cf-Mitigated", "challenge");
    let cf = must_some(classify_edge(403, b"<html></html>", &cf_headers, now), "cf");
    assert_eq!(cf.envelope, "edge_cloudflare_challenge");
    assert!(cf.evict_edge_pool);

    let region = must_some(
        classify_edge(
            403,
            b"User location is not supported for the API use.",
            &Headers::new(),
            now,
        ),
        "region block",
    );
    assert_eq!(region.envelope, "edge_region_blocked");
    assert!(region.evict_edge_pool);

    let codex_vendor = must_some(lookup(Adapter::Codex), "codex");
    let codex_ep = must_some(codex_vendor.endpoint("responses"), "codex ep");
    let codex_body = br#"{"error":{"type":"usage_limit_reached","resets_in_seconds":300}}"#;
    let codex_cls = must_some(
        codex_vendor.classify(&codex_ep, 429, codex_body, &Headers::new(), now),
        "codex classify",
    );
    assert_eq!(codex_cls.class, CooldownClass::Quota);
    assert!(codex_cls.not_executed);
    assert_eq!(codex_cls.retry_at, Some(now + Duration::seconds(300)));
    assert!(
        codex_vendor
            .initial_rejection(&codex_ep, 429, codex_body, &Headers::new(), now)
            .is_some()
    );

    let claude_vendor = must_some(lookup(Adapter::Claude), "claude");
    let claude_ep = must_some(claude_vendor.endpoint("v1/messages"), "claude ep");
    let mut claude_headers = Headers::new();
    claude_headers.set("anthropic-ratelimit-unified-5h-status", "rejected");
    claude_headers.set(
        "anthropic-ratelimit-unified-5h-reset",
        (now + Duration::minutes(30)).timestamp().to_string(),
    );
    let claude_cls = must_some(
        claude_vendor.classify(&claude_ep, 429, b"{}", &claude_headers, now),
        "claude 5h",
    );
    assert_eq!(claude_cls.envelope, "claude_unified_5h");
    assert_eq!(claude_cls.scope, CooldownScope::Credential);

    let ag_vendor = must_some(lookup(Adapter::Antigravity), "ag");
    let ag_ep = must_some(ag_vendor.endpoint("v1/chat/completions"), "ag ep");
    let tos_body = br#"{"error":{"status":"PERMISSION_DENIED","message":"Account disabled","details":[{"reason":"TOS_VIOLATION"}]}}"#;
    let tos = must_some(
        ag_vendor.classify(&ag_ep, 403, tos_body, &Headers::new(), now),
        "ag tos",
    );
    assert!(tos.deactivate_credential);
    assert!(tos.suppress_fallback);

    let cap_body = br#"{"error":{"status":"RESOURCE_EXHAUSTED","message":"Model capacity exhausted","details":[{"reason":"MODEL_CAPACITY_EXHAUSTED","retryDelay":"45s"}]}}"#;
    let cap = must_some(
        ag_vendor.classify(&ag_ep, 429, cap_body, &Headers::new(), now),
        "ag capacity",
    );
    assert_eq!(cap.class, CooldownClass::Capacity);
    assert_eq!(cap.scope, CooldownScope::Model);
    assert_eq!(cap.retry_at, Some(now + Duration::seconds(45)));
}

#[test]
fn coding_plan_classifiers_match_envelopes_and_cycle_reset() {
    let now = fixed_now();
    let glm_vendor = must_some(lookup(Adapter::ZaiCoding), "zai");
    let glm_ep = must_some(glm_vendor.endpoint("v1/messages"), "zai ep");
    let glm_cls = must_some(
        glm_vendor.classify(
            &glm_ep,
            429,
            br#"{"error":{"code":"1309","message":"Plan expired"}}"#,
            &Headers::new(),
            now,
        ),
        "glm 1309",
    );
    assert!(glm_cls.suppress_fallback);

    let mm_vendor = must_some(lookup(Adapter::MiniMaxPlan), "minimax");
    let mm_ep = must_some(mm_vendor.endpoint("v1/messages"), "minimax ep");
    let mm_cls = must_some(
        mm_vendor.classify(
            &mm_ep,
            429,
            br#"{"type":"error","error":{"type":"rate_limit_error","message":"limit reached (2056)","http_code":"429"},"request_id":"req_1"}"#,
            &Headers::new(),
            now,
        ),
        "minimax 2056",
    );
    assert_eq!(mm_cls.envelope, "minimax_2056");
    assert_eq!(mm_cls.class, CooldownClass::Quota);

    let kimi_vendor = must_some(lookup(Adapter::KimiCode), "kimi");
    let kimi_ep = must_some(kimi_vendor.endpoint("v1/messages"), "kimi ep");
    let kimi_cls = must_some(
        kimi_vendor.classify(
            &kimi_ep,
            429,
            br#"{"type":"error","error":{"type":"rate_limit_reached_error","message":"slow down"}}"#,
            &Headers::new(),
            now,
        ),
        "kimi rate",
    );
    assert_eq!(kimi_cls.class, CooldownClass::Rate);

    let oc_vendor = must_some(lookup(Adapter::OpenCodeGo), "opencode_go");
    let oc_ep = must_some(oc_vendor.endpoint("v1/chat/completions"), "opencode ep");
    let oc_cls = must_some(
        oc_vendor.classify(
            &oc_ep,
            429,
            br#"{"error":{"code":"quota_exceeded"}}"#,
            &Headers::new(),
            now,
        ),
        "opencode quota",
    );
    assert_eq!(oc_cls.envelope, "opencode_quota_exceeded");

    let qwen_vendor = must_some(lookup(Adapter::QwenTokenPlan), "qwen");
    let qwen_ep = must_some(qwen_vendor.endpoint("v1/chat/completions"), "qwen ep");
    let qwen_quota = must_some(
        qwen_vendor.classify(
            &qwen_ep,
            429,
            br#"{"error":{"code":"insufficient_quota","message":"Your token-plan quota has been exhausted."}}"#,
            &Headers::new(),
            now,
        ),
        "qwen quota",
    );
    let with_reset = with_cycle_reset(qwen_quota, Some("2026-05-01"), now);
    let expected_reset = must_some(Utc.with_ymd_and_hms(2026, 6, 1, 0, 0, 0).single(), "june 1");
    assert_eq!(with_reset.retry_at, Some(expected_reset));

    let qwen_busy = must_some(
        qwen_vendor.classify(
            &qwen_ep,
            429,
            br#"{"error":{"code":"Throttling.AllocationQuota","message":"Allocated quota exceeded for model"}}"#,
            &Headers::new(),
            now,
        ),
        "qwen busy",
    );
    assert_eq!(qwen_busy.class, CooldownClass::Concurrency);
    assert!(qwen_busy.retry_in_place);
}
