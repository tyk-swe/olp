use std::collections::{BTreeMap, VecDeque};
use std::sync::{Arc, Mutex};

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, Duration, TimeZone, Utc};
use olp_code::auth::{
    antigravity, claude, codex, open_enrollment_session, open_grant_credential,
    open_grant_refresh_token, seal_enrollment_session, seal_grant_credential,
    seal_grant_refresh_token,
};
use olp_code::{GrantCredential, plans};
use olp_domain::ids;
use olp_platform::secrets::KeyRing;
use olp_plugins::abi::{
    CODE_AUTHORIZATION_PENDING, CODE_INVALID_GRANT, GrantExchange, GrantPoll, GrantRefresh,
    GrantStart, HttpRequest, HttpResponse, SignRequest,
};
use olp_plugins::{HttpFuture, HttpTransport};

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

#[derive(Clone)]
struct MockTransport {
    responses: Arc<Mutex<VecDeque<HttpResponse>>>,
    requests: Arc<Mutex<Vec<HttpRequest>>>,
}

impl MockTransport {
    fn new(responses: Vec<HttpResponse>) -> Self {
        Self {
            responses: Arc::new(Mutex::new(VecDeque::from(responses))),
            requests: Arc::new(Mutex::new(Vec::new())),
        }
    }

    fn captured_urls(&self) -> Vec<String> {
        let guard = self
            .requests
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.iter().map(|r| r.url.clone()).collect()
    }
}

impl HttpTransport for MockTransport {
    fn send(&self, request: HttpRequest) -> HttpFuture<'_> {
        let mut reqs = self
            .requests
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        reqs.push(request);
        let resp = self
            .responses
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .pop_front();
        Box::pin(async move { resp.ok_or_else(|| "no mock response queued".to_owned()) })
    }
}

fn json_resp(status: u16, value: &serde_json::Value) -> HttpResponse {
    HttpResponse {
        status,
        header: BTreeMap::from([(
            "Content-Type".to_owned(),
            vec!["application/json".to_owned()],
        )]),
        body: must_ok(serde_json::to_vec(value), "json response"),
    }
}

fn make_codex_jwt(account: &str, user: &str, exp: i64, fedramp: bool) -> String {
    let header = URL_SAFE_NO_PAD.encode(br#"{"alg":"RS256","typ":"JWT"}"#);
    let mut auth_claim = serde_json::json!({
        "chatgpt_account_id": account,
        "chatgpt_user_id": user,
        "chatgpt_plan_type": "plus"
    });
    if fedramp {
        auth_claim["chatgpt_account_is_fedramp"] = serde_json::Value::Bool(true);
    }
    let payload_json = serde_json::json!({
        "iss": codex::ISSUER,
        "aud": [codex::CLIENT_ID],
        "exp": exp,
        "https://api.openai.com/auth": auth_claim
    });
    let payload = URL_SAFE_NO_PAD.encode(must_ok(serde_json::to_vec(&payload_json), "jwt"));
    format!("{header}.{payload}.sig")
}

#[tokio::test]
async fn claude_pkce_exchange_refresh_and_import_flow() {
    let acct_uuid = ids::new_uuid_v7();
    let org_uuid = ids::new_uuid_v7();
    let transport = MockTransport::new(vec![
        json_resp(
            200,
            &serde_json::json!({
                "access_token": "sk-ant-oat01-initial-access",
                "refresh_token": "sk-ant-ort01-initial-refresh",
                "token_type": "bearer",
                "expires_in": 3600
            }),
        ),
        json_resp(
            200,
            &serde_json::json!({
                "account": {"uuid": acct_uuid},
                "organization": {"uuid": org_uuid}
            }),
        ),
        json_resp(
            200,
            &serde_json::json!({
                "access_token": "sk-ant-oat01-refreshed-access",
                "refresh_token": "sk-ant-ort01-refreshed-refresh",
                "token_type": "bearer",
                "expires_in": 3600
            }),
        ),
        json_resp(
            200,
            &serde_json::json!({
                "account": {"uuid": acct_uuid},
                "organization": {"uuid": org_uuid}
            }),
        ),
    ]);
    let adapter = claude::ClaudeAuthAdapter::new(transport);
    let started = must_ok(
        adapter.start_grant(&GrantStart {
            profile: claude::PROFILE_ID.to_owned(),
            options: BTreeMap::new(),
        }),
        "claude start_grant",
    );
    assert!(started.url.contains("code_challenge_method=S256"));
    let (_, query) = must_some(started.url.split_once('?'), "query");
    let pairs = must_some(olp_code::crypto::parse_query_pairs(query), "pairs");
    let state = must_some(
        pairs
            .into_iter()
            .find(|(k, _)| k == "state")
            .map(|(_, v)| v),
        "state",
    );

    let grant = must_ok(
        adapter
            .exchange_grant(&GrantExchange {
                profile: claude::PROFILE_ID.to_owned(),
                options: BTreeMap::new(),
                session: started.session.clone(),
                input: format!("auth-code-123#{state}"),
            })
            .await,
        "claude exchange",
    );
    assert_eq!(grant.access_token, "sk-ant-oat01-initial-access");
    assert_eq!(grant.principal, claude::principal(&grant.facts));

    let refreshed = must_ok(
        adapter
            .refresh_grant(&GrantRefresh {
                profile: claude::PROFILE_ID.to_owned(),
                options: BTreeMap::new(),
                refresh_token: grant.refresh_token.clone(),
                facts: grant.facts.clone(),
            })
            .await,
        "claude refresh",
    );
    assert_eq!(refreshed.access_token, "sk-ant-oat01-refreshed-access");
    assert_eq!(refreshed.principal, grant.principal);

    assert!(adapter.sign(&SignRequest::default()).is_err());
}

#[tokio::test]
async fn claude_credential_import_parse_and_verify() {
    let now = fixed_now();
    let import_acct = ids::new_uuid_v7();
    let import_org = ids::new_uuid_v7();
    let import_json = serde_json::json!({
        "claudeAiOauth": {
            "accessToken": "sk-ant-oat01-imported-access",
            "refreshToken": "sk-ant-ort01-imported-refresh",
            "expiresAt": (now + Duration::hours(2)).timestamp_millis(),
            "scopes": ["user:profile", "user:inference"]
        }
    });
    let parsed = must_ok(
        claude::CredentialImport::parse(&import_json.to_string(), now),
        "claude import parse",
    );
    let verify_transport = MockTransport::new(vec![json_resp(
        200,
        &serde_json::json!({
            "account": {"uuid": import_acct},
            "organization": {"uuid": import_org}
        }),
    )]);
    let verified = must_ok(
        parsed.verify(&verify_transport).await,
        "claude import verify",
    );
    assert_eq!(verified.refresh_token, "sk-ant-ort01-imported-refresh");
    assert_eq!(
        verified.facts.get("account_uuid").map(String::as_str),
        Some(import_acct.as_str())
    );
}

#[tokio::test]
async fn codex_device_poll_refresh_and_fedramp_rejection() {
    let now = fixed_now();
    let exp = (now + Duration::hours(2)).timestamp();
    let access = make_codex_jwt("acct_codex_1", "user_codex_1", exp, false);
    let id_token = make_codex_jwt("acct_codex_1", "user_codex_1", exp, false);
    let refreshed_access = make_codex_jwt("acct_codex_1", "user_codex_1", exp + 3600, false);

    let transport = MockTransport::new(vec![
        json_resp(
            200,
            &serde_json::json!({
                "device_auth_id": "dev-auth-1",
                "user_code": "ABCD-1234",
                "interval": "5"
            }),
        ),
        HttpResponse {
            status: 403,
            header: BTreeMap::new(),
            body: b"{}".to_vec(),
        },
        json_resp(
            200,
            &serde_json::json!({
                "authorization_code": "code-xyz",
                "code_verifier": "verifier-xyz"
            }),
        ),
        json_resp(
            200,
            &serde_json::json!({
                "access_token": access,
                "refresh_token": "rt-codex-1",
                "id_token": id_token
            }),
        ),
        json_resp(
            200,
            &serde_json::json!({
                "access_token": refreshed_access,
                "refresh_token": "rt-codex-2"
            }),
        ),
    ]);
    let adapter = codex::CodexAuthAdapter::new(transport);
    let started = must_ok(
        adapter
            .start_grant(&GrantStart {
                profile: codex::PROFILE_ID.to_owned(),
                options: BTreeMap::new(),
            })
            .await,
        "codex start",
    );
    let device = must_some(started.device.as_ref(), "device info");
    assert_eq!(
        (device.user_code.as_str(), device.interval),
        ("ABCD-1234", 5)
    );

    let poll_req = GrantPoll {
        profile: codex::PROFILE_ID.to_owned(),
        options: BTreeMap::new(),
        session: started.session.clone(),
    };
    let Err(pending_err) = adapter.poll_grant(&poll_req, now).await else {
        panic!("expected pending error");
    };
    assert_eq!(pending_err.code, CODE_AUTHORIZATION_PENDING);

    let grant = must_ok(
        adapter.poll_grant(&poll_req, now).await,
        "codex poll success",
    );
    assert_eq!(
        grant.facts.get("account_id").map(String::as_str),
        Some("acct_codex_1")
    );

    let refreshed = must_ok(
        adapter
            .refresh_grant(
                &GrantRefresh {
                    profile: codex::PROFILE_ID.to_owned(),
                    options: BTreeMap::new(),
                    refresh_token: grant.refresh_token.clone(),
                    facts: grant.facts.clone(),
                },
                now,
            )
            .await,
        "codex refresh",
    );
    assert_eq!(refreshed.principal, grant.principal);
}

#[test]
fn codex_credential_import_and_fedramp_rejection() {
    let now = fixed_now();
    let exp = (now + Duration::hours(2)).timestamp();
    let access = make_codex_jwt("acct_codex_1", "user_codex_1", exp, false);
    let id_token = make_codex_jwt("acct_codex_1", "user_codex_1", exp, false);
    let fedramp_jwt = make_codex_jwt("acct_fed", "user_fed", exp, true);
    assert!(codex::TokenIdentity::parse(&fedramp_jwt, now).is_err());

    let import_json = serde_json::json!({
        "auth_mode": "chatgpt",
        "tokens": {
            "access_token": access,
            "refresh_token": "rt-imported",
            "id_token": id_token,
            "account_id": "acct_codex_1"
        }
    });
    let imported = must_ok(
        codex::CredentialImport::parse(&import_json.to_string(), now),
        "codex import parse",
    );
    assert_eq!(imported.refresh_request().refresh_token, "rt-imported");
}

#[tokio::test]
async fn antigravity_pkce_exchange_and_refresh() {
    let client_id = "1234567890-abc.apps.googleusercontent.com";
    let client_secret = "GOCSPX-secret-value-12345";
    let transport = MockTransport::new(vec![
        json_resp(
            200,
            &serde_json::json!({
                "access_token": "ya29.token-1",
                "refresh_token": "1//refresh-1",
                "token_type": "Bearer",
                "expires_in": 3600
            }),
        ),
        json_resp(200, &serde_json::json!({"sub": "google-sub-42"})),
        json_resp(
            200,
            &serde_json::json!({"cloudaicompanionProject": {"id": "cloud-proj-42"}}),
        ),
        json_resp(
            200,
            &serde_json::json!({
                "access_token": "ya29.token-2",
                "token_type": "Bearer",
                "expires_in": 3600
            }),
        ),
        json_resp(200, &serde_json::json!({"sub": "google-sub-42"})),
        json_resp(
            200,
            &serde_json::json!({"cloudaicompanionProject": "cloud-proj-42"}),
        ),
    ]);
    let observer = transport.clone();
    let adapter = antigravity::AntigravityAuthAdapter::new(transport);
    let started = must_ok(
        adapter.start_grant(&GrantStart {
            profile: antigravity::PROFILE_ID.to_owned(),
            options: BTreeMap::from([
                ("client_id".to_owned(), client_id.to_owned()),
                ("client_secret".to_owned(), client_secret.to_owned()),
            ]),
        }),
        "antigravity start",
    );
    let session_json: serde_json::Value =
        must_ok(serde_json::from_str(&started.session), "ag session");
    let state = must_some(
        session_json
            .get("state")
            .and_then(serde_json::Value::as_str),
        "state",
    );

    let callback = format!(
        "{}?code=auth-code-99&state={state}&iss={}",
        antigravity::REDIRECT_URI,
        olp_code::crypto::url_path_escape(antigravity::ISSUER)
    );
    let exchange_input = serde_json::json!({
        "callback_url": callback,
        "client_secret": client_secret
    })
    .to_string();
    let grant = must_ok(
        adapter
            .exchange_grant(&GrantExchange {
                profile: antigravity::PROFILE_ID.to_owned(),
                options: BTreeMap::from([("client_id".to_owned(), client_id.to_owned())]),
                session: started.session.clone(),
                input: exchange_input,
            })
            .await,
        "antigravity exchange",
    );
    assert_eq!(
        grant.principal,
        antigravity::principal("google-sub-42", "cloud-proj-42")
    );

    let refreshed = must_ok(
        adapter
            .refresh_grant(&GrantRefresh {
                profile: antigravity::PROFILE_ID.to_owned(),
                options: BTreeMap::from([("client_id".to_owned(), client_id.to_owned())]),
                refresh_token: grant.refresh_token.clone(),
                facts: grant.facts.clone(),
            })
            .await,
        "antigravity refresh",
    );
    assert_eq!(refreshed.access_token, "ya29.token-2");
    assert_eq!(refreshed.principal, grant.principal);

    let urls = observer.captured_urls();
    assert_eq!(urls.len(), 6);
    assert!(urls[0].contains("oauth2.googleapis.com/token"));
    assert!(urls[2].contains("loadCodeAssist"));
}

#[test]
fn api_key_plan_adapters_and_keyring_sealing() {
    let cases = [
        (
            plans::opencode_go(),
            plans::OPENCODE_GO_PROFILE,
            "oc-key-123456789",
        ),
        (plans::zai(), plans::ZAI_PROFILE, "zai-key-123456789"),
        (
            plans::minimax(),
            plans::MINIMAX_PROFILE,
            "sk-cp-minimax-12345",
        ),
        (plans::kimi(), plans::KIMI_PROFILE, "sk-kimi-123456789"),
        (
            plans::qwen_token_plan(),
            plans::QWEN_TOKEN_PLAN_PROFILE,
            "sk-sp-qwen-12345",
        ),
    ];
    for (adapter, profile, valid_key) in cases {
        let started = must_ok(
            adapter.start_grant(&GrantStart {
                profile: profile.to_owned(),
                options: BTreeMap::new(),
            }),
            "plan start",
        );
        let grant = must_ok(
            adapter.exchange_grant(&GrantExchange {
                profile: profile.to_owned(),
                options: BTreeMap::new(),
                session: started.session.clone(),
                input: valid_key.to_owned(),
            }),
            "plan exchange",
        );
        assert_eq!(grant.principal, plans::principal(profile, valid_key));
        assert!(adapter.sign(&SignRequest::default()).is_err());
    }

    let mm = plans::minimax();
    let mm_start = must_ok(
        mm.start_grant(&GrantStart {
            profile: plans::MINIMAX_PROFILE.to_owned(),
            options: BTreeMap::new(),
        }),
        "mm start",
    );
    assert!(
        mm.exchange_grant(&GrantExchange {
            profile: plans::MINIMAX_PROFILE.to_owned(),
            options: BTreeMap::new(),
            session: mm_start.session,
            input: "sk-api-not-subscription-key".to_owned(),
        })
        .is_err()
    );
}

#[test]
fn keyring_sealing_and_invalid_grant_refresh_mapping() {
    let keyring = must_ok(KeyRing::from_raw_keys(1, &[(1, [0x42u8; 32])]), "keyring");
    let cred = GrantCredential {
        access_token: "sk-ant-oat01-secret".to_owned(),
        facts: BTreeMap::from([("account_uuid".to_owned(), "acct-1".to_owned())]),
    };
    let (ver, sealed_cred) = must_ok(
        seal_grant_credential(&keyring, "inst-1", "cred-1", &cred),
        "seal cred",
    );
    let opened_cred = must_ok(
        open_grant_credential(&keyring, "inst-1", "cred-1", ver, &sealed_cred),
        "open cred",
    );
    assert_eq!(opened_cred, cred);
    assert!(open_grant_credential(&keyring, "inst-1", "cred-2", ver, &sealed_cred).is_err());

    let (ver_r, sealed_rt) = must_ok(
        seal_grant_refresh_token(&keyring, "inst-1", "rec-1", "rt-secret"),
        "seal rt",
    );
    assert_eq!(
        must_ok(
            open_grant_refresh_token(&keyring, "inst-1", "rec-1", ver_r, &sealed_rt),
            "open rt"
        ),
        "rt-secret"
    );

    let (ver_e, sealed_enr) = must_ok(
        seal_enrollment_session(&keyring, "inst-1", "enr-1", "{\"state\":\"abc\"}"),
        "seal enr",
    );
    assert_eq!(
        must_ok(
            open_enrollment_session(&keyring, "inst-1", "enr-1", ver_e, &sealed_enr),
            "open enr"
        ),
        "{\"state\":\"abc\"}"
    );

    let bad_err = must_ok(
        serde_json::to_vec(&serde_json::json!({"error": "invalid_grant"})),
        "err json",
    );
    let refresh_transport = MockTransport::new(vec![HttpResponse {
        status: 400,
        header: BTreeMap::new(),
        body: bad_err,
    }]);
    let rt = must_ok(tokio::runtime::Builder::new_current_thread().build(), "rt");
    let res = rt.block_on(
        codex::CodexAuthAdapter::new(refresh_transport).refresh_grant(
            &GrantRefresh {
                profile: codex::PROFILE_ID.to_owned(),
                options: BTreeMap::new(),
                refresh_token: "rt-expired".to_owned(),
                facts: BTreeMap::new(),
            },
            fixed_now(),
        ),
    );
    let Err(err) = res else {
        panic!("expected invalid_grant");
    };
    assert_eq!(err.code, CODE_INVALID_GRANT);
}
