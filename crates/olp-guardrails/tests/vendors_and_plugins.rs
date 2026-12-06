use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

use olp_guardrails::vendor::{
    Credential, VENDOR_TABLE, VendorRequest, VendorRole, parse as parse_vendor,
};
use olp_guardrails::{
    Action, Caller, Entry, Evaluation, ExternalRunner, GuardrailError, OnError, Outcome, Phase,
    PolicyRevision, Registry, Revision, Role, Segment, compile, parse_revision,
    pin_registry_plugins, validate_credential, webhook_signature,
};
use olp_platform::egress::{EgressClient, FingerprintConfig, Policy};
use olp_plugins::{
    CallOptions, Capabilities, GuardrailRedaction, GuardrailVerdict, InstalledPlugin, LoadedPlugin,
    Manifest, PluginError, PluginHost, PluginRuntime, PluginSource,
};
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

const SECRET: &str = "opaque-api-key";
const SAMPLE: &str = "sensitive value";

#[derive(Debug, Clone)]
struct CapturedReq {
    method: String,
    path: String,
    headers: HashMap<String, String>,
    body: String,
}

type Handler = Arc<dyn Fn(CapturedReq) -> (u16, String) + Send + Sync>;

async fn start_mock_server(handler: Handler) -> (String, tokio::task::JoinHandle<()>) {
    let Ok(listener) = TcpListener::bind("127.0.0.1:0").await else {
        panic!("bind mock server");
    };
    let Ok(addr) = listener.local_addr() else {
        panic!("local addr");
    };
    let handle = tokio::spawn(async move {
        loop {
            let Ok((mut stream, _)) = listener.accept().await else {
                break;
            };
            let h = Arc::clone(&handler);
            tokio::spawn(async move {
                serve_one(&mut stream, h).await;
            });
        }
    });
    (format!("http://127.0.0.1:{}", addr.port()), handle)
}

async fn serve_one(stream: &mut tokio::net::TcpStream, handler: Handler) {
    let mut buf = Vec::new();
    let mut tmp = [0u8; 4096];
    let header_end;
    loop {
        let Ok(n) = stream.read(&mut tmp).await else {
            return;
        };
        if n == 0 {
            return;
        }
        buf.extend_from_slice(&tmp[..n]);
        if let Some(pos) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
            header_end = pos + 4;
            break;
        }
    }
    let head = String::from_utf8_lossy(&buf[..header_end]).to_string();
    let mut lines = head.lines();
    let mut parts = lines.next().unwrap_or("").split_whitespace();
    let method = parts.next().unwrap_or("").to_owned();
    let path = parts.next().unwrap_or("").to_owned();
    let mut headers = HashMap::new();
    let mut content_length = 0usize;
    for line in lines {
        if let Some((k, v)) = line.split_once(':') {
            let key = k.trim().to_ascii_lowercase();
            let val = v.trim().to_owned();
            if key == "content-length" {
                content_length = val.parse().unwrap_or(0);
            }
            headers.insert(key, val);
        }
    }
    while buf.len() < header_end + content_length {
        let Ok(n) = stream.read(&mut tmp).await else {
            return;
        };
        if n == 0 {
            break;
        }
        buf.extend_from_slice(&tmp[..n]);
    }
    let body =
        String::from_utf8_lossy(&buf[header_end..(header_end + content_length).min(buf.len())])
            .to_string();
    let (status, resp_body) = handler(CapturedReq {
        method,
        path,
        headers,
        body,
    });
    let reason = match status {
        200 => "OK",
        401 => "Unauthorized",
        403 => "Forbidden",
        503 => "Service Unavailable",
        _ => "Error",
    };
    let resp = format!(
        "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{resp_body}",
        resp_body.len()
    );
    let _ = stream.write_all(resp.as_bytes()).await;
}

fn loopback_policy() -> Policy {
    let Ok(cidr) = "127.0.0.0/8".parse() else {
        panic!("valid cidr");
    };
    Policy {
        allowed_networks: vec![cidr],
        plain_http_hosts: vec!["127.0.0.1".to_owned()],
    }
}

fn test_client() -> Arc<EgressClient> {
    let Ok(client) = loopback_policy().build_client(
        &FingerprintConfig::default(),
        None,
        &[],
        Some(Duration::from_secs(5)),
    ) else {
        panic!("build egress client");
    };
    Arc::new(client)
}

fn test_credential() -> Credential {
    Credential {
        api_key: SECRET.to_owned(),
        client_id: "client".to_owned(),
        client_secret: "secret".to_owned(),
        access_key_id: "ACCESS".to_owned(),
        secret_access_key: "SECRET".to_owned(),
        session_token: String::new(),
    }
}

fn test_caller() -> Caller {
    Caller {
        credential: Some(Arc::new(|_| {
            Box::pin(async {
                Ok(br#"{"api_key":"opaque-api-key","signing_key":"01234567890123456789012345678901","access_key_id":"ACCESS","secret_access_key":"SECRET","client_id":"client","client_secret":"secret"}"#.to_vec())
            })
        })),
        model: None,
        plugin: None,
    }
}

fn cfg_with(endpoint: &str, extra: &Value) -> Value {
    let mut base = json!({
        "endpoint": endpoint,
        "credential_ref": "credential",
        "content_egress": true
    });
    if let (Some(dst), Some(src)) = (base.as_object_mut(), extra.as_object()) {
        for (k, v) in src {
            dst.insert(k.clone(), v.clone());
        }
    }
    base
}

const VENDOR_CONTRACT_CASES: &[(&str, &str, &str, &str, &str)] = &[
    (
        "aim",
        "{}",
        r#"{"required_action":{},"analysis_result":{}}"#,
        r#"{"required_action":{"action_type":"block_action"}}"#,
        "{}",
    ),
    (
        "akto",
        r#"{"parameters":{"account_id":"a","vxlan_id":"v"}}"#,
        r#"{"data":{"guardrailsResult":{"Allowed":true}}}"#,
        r#"{"data":{"guardrailsResult":{"Allowed":false}}}"#,
        "{}",
    ),
    (
        "alice",
        "{}",
        r#"{"verdict":"ALLOW"}"#,
        r#"{"verdict":"BLOCK"}"#,
        "{}",
    ),
    (
        "aporia",
        "{}",
        r#"{"action":"passthrough"}"#,
        r#"{"action":"block"}"#,
        "{}",
    ),
    (
        "azure.content_safety",
        r#"{"threshold":2}"#,
        r#"{"categoriesAnalysis":[{"category":"Hate","severity":0},{"category":"SelfHarm","severity":0},{"category":"Sexual","severity":0},{"category":"Violence","severity":0}]}"#,
        r#"{"categoriesAnalysis":[{"category":"Hate","severity":4},{"category":"SelfHarm","severity":0},{"category":"Sexual","severity":0},{"category":"Violence","severity":0}]}"#,
        "{}",
    ),
    (
        "azure.prompt_shields",
        "{}",
        r#"{"userPromptAnalysis":{"attackDetected":false},"documentsAnalysis":[]}"#,
        r#"{"userPromptAnalysis":{"attackDetected":true},"documentsAnalysis":[]}"#,
        "{}",
    ),
    (
        "bedrock",
        r#"{"region":"us-east-1","guardrail":"id","version":"1"}"#,
        r#"{"action":"NONE"}"#,
        r#"{"action":"GUARDRAIL_INTERVENED"}"#,
        "{}",
    ),
    (
        "cato_networks",
        "{}",
        r#"{"required_action":{},"analysis_result":{}}"#,
        r#"{"required_action":{"action_type":"block_action"}}"#,
        "{}",
    ),
    (
        "cisco_ai_defense",
        "{}",
        r#"{"is_safe":true,"action":"allow"}"#,
        r#"{"is_safe":false,"action":"block"}"#,
        "{}",
    ),
    (
        "compresr",
        r#"{"parameters":{"query":"q"}}"#,
        r#"{"data":{"compressed_context":"sensitive value"}}"#,
        r#"{"data":{"compressed_context":"safe"}}"#,
        "{}",
    ),
    (
        "crowdstrike_aidr",
        "{}",
        r#"{"result":{"blocked":false}}"#,
        r#"{"result":{"blocked":true}}"#,
        "{}",
    ),
    (
        "deepkeep",
        r#"{"parameters":{"firewall_id":"fw"}}"#,
        r#"{"action":"NONE"}"#,
        r#"{"action":"BLOCKED"}"#,
        "{}",
    ),
    (
        "dynamoai",
        r#"{"parameters":{"policy_ids":["p"],"model_id":"m"}}"#,
        r#"{"finalAction":"NONE"}"#,
        r#"{"finalAction":"BLOCK"}"#,
        "{}",
    ),
    (
        "enkryptai",
        "{}",
        r#"{"summary":{"toxicity":[],"policy_violation":0}}"#,
        r#"{"summary":{"toxicity":[],"policy_violation":1}}"#,
        "{}",
    ),
    (
        "generic_guardrail_api",
        "{}",
        r#"{"action":"NONE"}"#,
        r#"{"action":"BLOCKED"}"#,
        "{}",
    ),
    (
        "grayswan",
        "{}",
        r#"{"violation":0.2}"#,
        r#"{"violation":0.9}"#,
        "{}",
    ),
    (
        "guardrails_ai",
        "{}",
        r#"{"validationPassed":true}"#,
        r#"{"validationPassed":false}"#,
        "{}",
    ),
    (
        "headroom",
        r#"{"parameters":{"model":"m"}}"#,
        r#"{"messages":[{"role":"user","content":"sensitive value"}]}"#,
        r#"{"messages":[{"role":"user","content":"safe"}]}"#,
        "{}",
    ),
    (
        "hiddenlayer",
        "{}",
        r#"{"evaluation":{"action":"Allow"}}"#,
        r#"{"evaluation":{"action":"Block"}}"#,
        "{}",
    ),
    (
        "ibm_guardrails",
        r#"{"parameters":{"detector_id":"pii"}}"#,
        r"[[]]",
        r#"[[{"detection_type":"pii","detection":"email","score":0.9}]]"#,
        "{}",
    ),
    (
        "javelin",
        "{}",
        r#"{"assessments":[{"t":{"request_reject":false}}]}"#,
        r#"{"assessments":[{"t":{"request_reject":true}}]}"#,
        "{}",
    ),
    (
        "lakera",
        "{}",
        r#"{"flagged":false}"#,
        r#"{"flagged":true}"#,
        "{}",
    ),
    (
        "lakera_v1",
        "{}",
        r#"{"results":[{"flagged":false}]}"#,
        r#"{"results":[{"flagged":true}]}"#,
        "{}",
    ),
    (
        "lasso",
        "{}",
        r#"{"violations_detected":false}"#,
        r#"{"violations_detected":true,"findings":{"jailbreak":[{"action":"BLOCK"}]}}"#,
        "{}",
    ),
    (
        "microsoft_purview",
        r#"{"parameters":{"application_id":"a","application_name":"OLP"}}"#,
        r#"{"policyActions":[]}"#,
        r##"{"policyActions":[{"@odata.type":"#microsoft.graph.restrictAccessAction","restrictionAction":"block"}]}"##,
        r#"{"policyActions":[{}]}"#,
    ),
    (
        "model_armor",
        r#"{"template":"projects/p/locations/us/templates/t"}"#,
        r#"{"sanitizationResult":{"filterMatchState":"NO_MATCH_FOUND","invocationResult":"SUCCESS"}}"#,
        r#"{"sanitizationResult":{"filterMatchState":"MATCH_FOUND","invocationResult":"SUCCESS"}}"#,
        "{}",
    ),
    (
        "noma",
        "{}",
        r#"{"aggregatedScanResult":false}"#,
        r#"{"aggregatedScanResult":true}"#,
        "{}",
    ),
    (
        "noma_v2",
        "{}",
        r#"{"action":"NONE"}"#,
        r#"{"action":"BLOCKED"}"#,
        "{}",
    ),
    (
        "onyx",
        "{}",
        r#"{"allowed":true}"#,
        r#"{"allowed":false}"#,
        "{}",
    ),
    (
        "openai_moderation",
        "{}",
        r#"{"results":[{"flagged":false}]}"#,
        r#"{"results":[{"flagged":true}]}"#,
        "{}",
    ),
    (
        "ovalix",
        r#"{"parameters":{"application_id":"a","checkpoint_id":"c","actor":"u"}}"#,
        r#"{"action_type":"allow"}"#,
        r#"{"action_type":"block"}"#,
        "{}",
    ),
    (
        "pangea",
        "{}",
        r#"{"status":"Success","result":{"blocked":false}}"#,
        r#"{"status":"Success","result":{"blocked":true}}"#,
        "{}",
    ),
    (
        "panw_prisma_airs",
        "{}",
        r#"{"action":"allow"}"#,
        r#"{"action":"block"}"#,
        "{}",
    ),
    (
        "pillar",
        "{}",
        r#"{"flagged":false}"#,
        r#"{"flagged":true}"#,
        "{}",
    ),
    (
        "presidio",
        "{}",
        r"[]",
        r#"[{"entity_type":"EMAIL","start":0,"end":4,"score":0.9}]"#,
        "null",
    ),
    (
        "prompt_security",
        "{}",
        r#"{"result":{"prompt":{"action":"allow"}}}"#,
        r#"{"result":{"prompt":{"action":"block"}}}"#,
        "{}",
    ),
    (
        "promptguard",
        "{}",
        r#"{"decision":"allow"}"#,
        r#"{"decision":"block"}"#,
        "{}",
    ),
    (
        "qostodian_nexus",
        r#"{"parameters":{"source":"OLP"}}"#,
        r#"{"action":"NONE"}"#,
        r#"{"action":"BLOCKED"}"#,
        "{}",
    ),
    (
        "qualifire",
        r#"{"parameters":{"prompt_injections":true}}"#,
        r#"{"evaluationResults":[{"results":[{"flagged":false}]}]}"#,
        r#"{"evaluationResults":[{"results":[{"flagged":true}]}]}"#,
        "{}",
    ),
    (
        "repelloai",
        r#"{"parameters":{"asset_id":"asset"}}"#,
        r#"{"verdict":"passed"}"#,
        r#"{"verdict":"blocked"}"#,
        "{}",
    ),
    (
        "rubrik",
        "{}",
        r"{}",
        r#"{"choices":[{"message":{"content":"refused"}}]}"#,
        "null",
    ),
    (
        "singulr",
        r#"{"parameters":{"application_id":"a","guardrail_id":"g"}}"#,
        r#"{"should_block":false}"#,
        r#"{"should_block":true}"#,
        "{}",
    ),
    (
        "straiker",
        "{}",
        r#"{"action":"NONE"}"#,
        r#"{"action":"BLOCKED"}"#,
        "{}",
    ),
    (
        "vigil_guard",
        "{}",
        r#"{"decision":"ALLOWED"}"#,
        r#"{"decision":"BLOCKED"}"#,
        "{}",
    ),
    (
        "xecguard",
        "{}",
        r#"{"decision":"SAFE"}"#,
        r#"{"decision":"UNSAFE"}"#,
        "{}",
    ),
    (
        "zscaler_ai_guard",
        "{}",
        r#"{"statusCode":200,"action":"ALLOW"}"#,
        r#"{"statusCode":200,"action":"BLOCK"}"#,
        "{}",
    ),
];

fn vendor_contract_cases() -> Vec<(
    &'static str,
    Value,
    &'static str,
    &'static str,
    &'static str,
)> {
    VENDOR_CONTRACT_CASES
        .iter()
        .map(|&(vendor, extra, allow, trigger, fail)| {
            let parsed = serde_json::from_str(extra).unwrap_or(Value::Null);
            (vendor, parsed, allow, trigger, fail)
        })
        .collect()
}

#[test]
fn all_47_vendors_registered_and_reject_unknown_parameters() {
    assert_eq!(VENDOR_TABLE.len(), 47);
    let endpoint = "https://guardrail.example/scan";
    for entry in VENDOR_TABLE {
        let bad = cfg_with(endpoint, &json!({"parameters": {"unexpected": true}}));
        assert!(
            parse_vendor(entry.name, &bad).is_err(),
            "vendor {} accepted unknown parameter",
            entry.name
        );
    }

    for (kind, extra) in [
        ("aporia", json!({"parameters": {"api_key": "inline"}})),
        ("dynamoai", json!({"parameters": {"policy_ids": [""]}})),
        (
            "lakera_v1",
            json!({"parameters": {"category_thresholds": {"unknown": 0.5}}}),
        ),
        (
            "hiddenlayer",
            json!({"parameters": {"project_id": "bad\r\nheader"}}),
        ),
        (
            "grayswan",
            json!({"parameters": {"violation_threshold": 1.1}}),
        ),
        ("ibm_guardrails", json!({"parameters": {}})),
        ("zscaler_ai_guard", json!({"parameters": {"policy_id": -1}})),
        ("qualifire", json!({})),
        ("ovalix", json!({"parameters": {"application_id": "app"}})),
        ("microsoft_purview", json!({})),
        ("akto", json!({})),
        ("deepkeep", json!({})),
        ("repelloai", json!({})),
        (
            "compresr",
            json!({"parameters": {"query": "q", "target_compression_ratio": 1.5}}),
        ),
        ("lakera", json!({"region": "us-east-1"})),
        ("bedrock", json!({"region": "us-east-1", "guardrail": "id"})),
        ("azure.content_safety", json!({"threshold": 8})),
        ("model_armor", json!({"template": "organizations/o"})),
        (
            "hiddenlayer",
            json!({"auth_endpoint": "ftp://auth.example"}),
        ),
    ] {
        assert!(
            parse_vendor(kind, &cfg_with(endpoint, &extra)).is_err(),
            "accepted invalid config for {kind}"
        );
    }

    assert!(validate_credential(br#"{"api_key":"k"}"#).is_ok());
    assert!(validate_credential(br#"{"signing_key":"01234567890123456789012345678901"}"#).is_ok());
    assert!(validate_credential(br#"{"signing_key":"too-short"}"#).is_err());
}

#[tokio::test]
async fn all_47_vendor_contracts_allow_flag_and_reject_malformed() {
    let client = test_client();
    let cred = test_credential();
    let req = VendorRequest {
        output: false,
        document: false,
        role: VendorRole::User,
        text: SAMPLE.to_owned(),
    };
    let cases = vendor_contract_cases();
    assert_eq!(cases.len(), 46);

    for (kind, extra, allow, flag, malformed) in cases {
        for (mode, body, expect_err, expect_flag) in [
            ("allow", allow, false, false),
            ("flag", flag, false, true),
            ("malformed", malformed, true, false),
        ] {
            let reply = body.to_owned();
            let (url, server) = start_mock_server(Arc::new(move |captured| {
                assert_eq!(captured.method, "POST");
                assert!(captured.body.contains(SAMPLE));
                assert!(!captured.body.contains(SECRET));
                (200, reply.clone())
            }))
            .await;
            let spec = parse_vendor(kind, &cfg_with(&url, &extra)).expect("parse");
            let res = spec.call(&client, &cred, &req).await;
            server.abort();
            if expect_err {
                assert!(res.is_err(), "{kind}/{mode} accepted malformed");
            } else {
                let dec = res.unwrap_or_else(|e| panic!("{kind}/{mode} failed: {e}"));
                assert_eq!(dec.flagged(), expect_flag, "{kind}/{mode}");
            }
        }
    }
}

#[tokio::test]
async fn conduct_and_hiddenlayer_oauth_protocols() {
    let client = test_client();
    let cred = test_credential();

    let (url, server) = start_mock_server(Arc::new(|req| {
        let parsed: Value = serde_json::from_str(&req.body).expect("json");
        assert_eq!(parsed["method"], "tools/call");
        assert_eq!(
            req.headers.get("x-workspace-id").map(String::as_str),
            Some("ws1")
        );
        (
            200,
            json!({
                "jsonrpc": "2.0",
                "id": parsed["id"],
                "result": {"content": [{"type": "text", "text": "[ws:ws1] BLOCKED - policy"}]}
            })
            .to_string(),
        )
    }))
    .await;
    let conduct = parse_vendor(
        "conduct",
        &cfg_with(&url, &json!({"parameters": {"workspace_id": "ws1"}})),
    )
    .expect("parse");
    let dec = conduct
        .call(
            &client,
            &cred,
            &VendorRequest {
                output: false,
                document: false,
                role: VendorRole::User,
                text: "hi".to_owned(),
            },
        )
        .await
        .expect("conduct");
    server.abort();
    assert!(dec.flagged());
    assert_eq!(dec.categories(), &["conduct.policy"]);

    let tokens = Arc::new(AtomicUsize::new(0));
    let scans = Arc::new(AtomicUsize::new(0));
    let t_clone = Arc::clone(&tokens);
    let s_clone = Arc::clone(&scans);
    let (hl_url, hl_server) = start_mock_server(Arc::new(move |req| {
        if req.path.starts_with("/oauth2/token") {
            t_clone.fetch_add(1, Ordering::SeqCst);
            assert!(req.path.contains("grant_type=client_credentials"));
            assert!(req.headers.get("authorization").is_some_and(|v| v.starts_with("Basic ")));
            return (200, r#"{"access_token":"sealed-tok"}"#.to_owned());
        }
        s_clone.fetch_add(1, Ordering::SeqCst);
        assert_eq!(
            req.headers.get("authorization").map(String::as_str),
            Some("Bearer sealed-tok")
        );
        (
            200,
            r#"{"evaluation":{"action":"Redact"},"modified_data":{"input":{"messages":[{"content":"safe"}]}}}"#
                .to_owned(),
        )
    }))
    .await;
    let hl = parse_vendor(
        "hiddenlayer",
        &cfg_with(
            &format!("{hl_url}/scan"),
            &json!({"auth_endpoint": format!("{hl_url}/oauth2/token")}),
        ),
    )
    .expect("parse hl");
    let hl_dec = hl
        .call(
            &client,
            &cred,
            &VendorRequest {
                output: false,
                document: false,
                role: VendorRole::User,
                text: "secret".to_owned(),
            },
        )
        .await
        .expect("hl call");
    hl_server.abort();
    assert_eq!(tokens.load(Ordering::SeqCst), 1);
    assert_eq!(scans.load(Ordering::SeqCst), 1);
    assert_eq!(hl_dec.spans()[0].replacement, "safe");
}

#[tokio::test]
async fn presidio_utf8_offsets_and_bedrock_sigv4() {
    let client = test_client();
    let cred = test_credential();

    let (p_url, p_server) = start_mock_server(Arc::new(|req| {
        assert_eq!(req.path, "/analyze");
        (
            200,
            r#"[{"entity_type":"EMAIL","start":1,"end":4,"score":1.0}]"#.to_owned(),
        )
    }))
    .await;
    let presidio = parse_vendor("presidio", &cfg_with(&p_url, &json!({}))).expect("parse");
    let p_dec = presidio
        .call(
            &client,
            &cred,
            &VendorRequest {
                output: false,
                document: false,
                role: VendorRole::User,
                text: "éabc".to_owned(),
            },
        )
        .await
        .expect("presidio");
    p_server.abort();
    assert_eq!(p_dec.spans()[0].start, 2);
    assert_eq!(p_dec.spans()[0].end, 5);

    let (b_url, b_server) = start_mock_server(Arc::new(|req| {
        assert_eq!(req.path, "/guardrail/id/version/1/apply");
        let auth = req.headers.get("authorization").map_or("", String::as_str);
        assert!(auth.starts_with("AWS4-HMAC-SHA256 Credential=ACCESS/"));
        assert!(auth.contains("/us-east-1/bedrock/aws4_request"));
        assert!(req.headers.contains_key("x-amz-date"));
        (
            200,
            r#"{"action":"GUARDRAIL_INTERVENED","outputs":[{"text":"clean"}]}"#.to_owned(),
        )
    }))
    .await;
    let bedrock = parse_vendor(
        "bedrock",
        &cfg_with(
            &b_url,
            &json!({"region":"us-east-1","guardrail":"id","version":"1"}),
        ),
    )
    .expect("bedrock");
    let b_dec = bedrock
        .call(
            &client,
            &cred,
            &VendorRequest {
                output: false,
                document: false,
                role: VendorRole::User,
                text: "bad".to_owned(),
            },
        )
        .await
        .expect("bedrock call");
    b_server.abort();
    assert_eq!(b_dec.spans()[0].replacement, "clean");
}

#[tokio::test]
async fn external_runner_circuit_isolation_and_fail_policies() {
    let calls = Arc::new(AtomicUsize::new(0));
    let c_clone = Arc::clone(&calls);
    let (url, server) = start_mock_server(Arc::new(move |_| {
        c_clone.fetch_add(1, Ordering::SeqCst);
        (200, r#"{"content":"sensitive","results":[{}]}"#.to_owned())
    }))
    .await;
    let runner = Arc::new(ExternalRunner::new(loopback_policy(), 8).expect("runner"));
    let evaluator = runner.for_caller(test_caller());

    for on_error in [OnError::FailOpen, OnError::FailClosed] {
        let id = format!("{on_error:?}");
        let rev = Revision {
            revision: 1,
            id: id.clone(),
            guardrail_id: "g".to_owned(),
            project_id: "p".to_owned(),
            name: "g".to_owned(),
            kind: "openai_moderation".to_owned(),
            configuration: cfg_with(&url, &json!({})),
            timeout_ms: 1000,
            on_error,
        };
        let mut defs = BTreeMap::new();
        defs.insert(id.clone(), rev);
        let engine = compile(
            &[Entry {
                guardrail_id: "g".to_owned(),
                revision_id: id,
                phase: Phase::Input,
                action: Action::Block,
                monitor: false,
                mandatory: false,
            }],
            &defs,
        )
        .expect("compile")
        .expect("engine")
        .bind(&evaluator);
        for _ in 0..6 {
            let (res, err) = engine
                .evaluate(
                    &Evaluation::new(Phase::Input, vec![Segment::text("s", "secret")]),
                    None,
                )
                .await;
            assert_eq!(err.is_some(), on_error == OnError::FailClosed);
            let encoded = serde_json::to_string(&res.decisions).expect("json");
            assert!(!encoded.contains("sensitive") && !encoded.contains("secret"));
        }
    }
    server.abort();
    assert_eq!(calls.load(Ordering::SeqCst), 10);
}

#[tokio::test]
async fn webhook_hmac_signature_verified() {
    let runner = Arc::new(ExternalRunner::new(loopback_policy(), 8).expect("runner"));
    let evaluator = runner.for_caller(test_caller());

    let (wh_url, wh_server) = start_mock_server(Arc::new(|req| {
        let sig = req
            .headers
            .get("x-olp-signature")
            .cloned()
            .unwrap_or_default();
        let ts: i64 = sig
            .split(',')
            .next()
            .and_then(|p| p.strip_prefix("t="))
            .and_then(|s| s.parse().ok())
            .expect("timestamp");
        let expected = webhook_signature(
            b"01234567890123456789012345678901",
            chrono::DateTime::from_timestamp(ts, 0).expect("ts"),
            req.body.as_bytes(),
        );
        assert_eq!(sig, expected);
        (
            200,
            r#"{"action":"block","categories":["webhook.denied"]}"#.to_owned(),
        )
    }))
    .await;
    let wh_rev = Revision {
        revision: 1,
        id: "wh".to_owned(),
        guardrail_id: "wh".to_owned(),
        project_id: "p".to_owned(),
        name: "wh".to_owned(),
        kind: "webhook".to_owned(),
        configuration: cfg_with(&wh_url, &json!({})),
        timeout_ms: 1000,
        on_error: OnError::FailClosed,
    };
    let mut defs = BTreeMap::new();
    defs.insert("wh".to_owned(), wh_rev);
    let wh_engine = compile(
        &[Entry {
            guardrail_id: "wh".to_owned(),
            revision_id: "wh".to_owned(),
            phase: Phase::Input,
            action: Action::Block,
            monitor: false,
            mandatory: false,
        }],
        &defs,
    )
    .expect("compile")
    .expect("engine")
    .bind(&evaluator);
    let (res, err) = wh_engine
        .evaluate(
            &Evaluation::new(Phase::Input, vec![Segment::text("s", "hello")]),
            None,
        )
        .await;
    wh_server.abort();
    assert_eq!(err, Some(GuardrailError::Blocked));
    assert_eq!(res.decisions[0].categories, vec!["webhook.denied"]);
}

#[tokio::test]
async fn partial_vendor_repair_fails_closed() {
    let runner = Arc::new(ExternalRunner::new(loopback_policy(), 8).expect("runner"));
    let evaluator = runner.for_caller(test_caller());

    let (pr_url, pr_server) = start_mock_server(Arc::new(|req| {
        let parsed: Value = serde_json::from_str(&req.body).expect("json");
        if parsed["texts"][0] == "private first" {
            (
                200,
                r#"{"action":"GUARDRAIL_INTERVENED","texts":["safe"]}"#.to_owned(),
            )
        } else {
            (200, r#"{"action":"BLOCKED"}"#.to_owned())
        }
    }))
    .await;
    let pr_rev = Revision {
        revision: 1,
        id: "pr".to_owned(),
        guardrail_id: "pr".to_owned(),
        project_id: "p".to_owned(),
        name: "pr".to_owned(),
        kind: "generic_guardrail_api".to_owned(),
        configuration: cfg_with(&pr_url, &json!({})),
        timeout_ms: 1000,
        on_error: OnError::FailOpen,
    };
    let mut pr_defs = BTreeMap::new();
    pr_defs.insert("pr".to_owned(), pr_rev);
    let pr_engine = compile(
        &[Entry {
            guardrail_id: "pr".to_owned(),
            revision_id: "pr".to_owned(),
            phase: Phase::Input,
            action: Action::Redact,
            monitor: false,
            mandatory: false,
        }],
        &pr_defs,
    )
    .expect("compile")
    .expect("engine")
    .bind(&evaluator);
    let (res, err) = pr_engine
        .evaluate(
            &Evaluation::new(
                Phase::Input,
                vec![
                    Segment::text("first", "private first"),
                    Segment::text("second", "unsafe second"),
                ],
            ),
            None,
        )
        .await;
    pr_server.abort();
    assert_eq!(err, Some(GuardrailError::Blocked));
    assert!(!res.changed);
    assert_eq!(res.decisions[0].outcome, Outcome::FailedClosed);
}

struct MockLoadedGuardrail {
    digest: String,
}

impl LoadedPlugin for MockLoadedGuardrail {
    fn digest(&self) -> &str {
        &self.digest
    }

    fn call_raw(
        &self,
        options: CallOptions,
        params: Option<Value>,
    ) -> olp_plugins::BoxFuture<'_, Result<Value, PluginError>> {
        Box::pin(async move {
            assert_eq!(options.method, "guardrail");
            assert!(options.suppress_diagnostics);
            let Some(req) = params else {
                return Err(PluginError::Runtime("missing params".to_owned()));
            };
            let text = req["segments"][0]["text"].as_str().unwrap_or("");
            let seg_id = req["segments"][0]["id"].as_str().unwrap_or("s");
            let verdict = if let Some(start) = text.find("redactme") {
                GuardrailVerdict {
                    action: "redact".to_owned(),
                    categories: vec!["plugin.custom".to_owned()],
                    redactions: vec![GuardrailRedaction {
                        segment: seg_id.to_owned(),
                        start,
                        end: start + "redactme".len(),
                        replacement: "[PLUGIN]".to_owned(),
                    }],
                }
            } else {
                GuardrailVerdict {
                    action: "pass".to_owned(),
                    categories: vec![],
                    redactions: vec![],
                }
            };
            serde_json::to_value(verdict).map_err(|e| PluginError::Runtime(e.to_string()))
        })
    }

    fn close(&self) {}
}

struct MockRuntime;
impl PluginRuntime for MockRuntime {
    fn load<'a>(
        &'a self,
        wasm_bytes: &'a [u8],
    ) -> olp_plugins::BoxFuture<'a, Result<Arc<dyn LoadedPlugin>, PluginError>> {
        let digest = String::from_utf8_lossy(wasm_bytes).to_string();
        Box::pin(
            async move { Ok(Arc::new(MockLoadedGuardrail { digest }) as Arc<dyn LoadedPlugin>) },
        )
    }

    fn inspect<'a>(
        &'a self,
        _wasm_bytes: &'a [u8],
    ) -> olp_plugins::BoxFuture<'a, Result<Manifest, PluginError>> {
        Box::pin(async move {
            Ok(Manifest {
                name: "demo-guard".to_owned(),
                version: "1.0.0".to_owned(),
                capabilities: Capabilities {
                    guardrail: true,
                    route_predicate: false,
                },
                ..Manifest::default()
            })
        })
    }

    fn close(&self) {}
}

struct MockSource {
    digest: String,
}
impl PluginSource for MockSource {
    fn fetch<'a>(
        &'a self,
        digest: &'a str,
    ) -> olp_plugins::BoxFuture<'a, Result<InstalledPlugin, PluginError>> {
        let want = self.digest.clone();
        let got = digest.to_owned();
        Box::pin(async move {
            assert_eq!(got, want);
            Ok(InstalledPlugin {
                digest: got.clone(),
                wasm_bytes: got.into_bytes(),
                manifest: Manifest {
                    name: "demo-guard".to_owned(),
                    version: "1.0.0".to_owned(),
                    capabilities: Capabilities {
                        guardrail: true,
                        route_predicate: false,
                    },
                    ..Manifest::default()
                },
            })
        })
    }
}

#[tokio::test]
async fn wasm_plugin_host_pinning_and_guardrail_evaluation() {
    let digest = "a".repeat(64);
    let host = Arc::new(PluginHost::new(
        Arc::new(MockRuntime),
        Arc::new(MockSource {
            digest: digest.clone(),
        }),
    ));
    let rev = Revision {
        revision: 1,
        id: "plug-rev".to_owned(),
        guardrail_id: "plug".to_owned(),
        project_id: "p".to_owned(),
        name: "demo-guard".to_owned(),
        kind: "plugin".to_owned(),
        configuration: json!({"plugin_id": "demo-guard", "plugin_version": digest}),
        timeout_ms: 1000,
        on_error: OnError::FailClosed,
    };
    assert!(parse_revision(&rev).is_ok());

    let mut reg = Registry::default();
    reg.definitions.insert(rev.id.clone(), rev);
    reg.policies.insert(
        "pol".to_owned(),
        PolicyRevision {
            id: "pol".to_owned(),
            policy_id: "pol".to_owned(),
            project_id: "p".to_owned(),
            entries: vec![Entry {
                guardrail_id: "plug".to_owned(),
                revision_id: "plug-rev".to_owned(),
                phase: Phase::Input,
                action: Action::Redact,
                monitor: false,
                mandatory: false,
            }],
            ..PolicyRevision::default()
        },
    );
    assert!(reg.validate().is_ok());

    let pins = pin_registry_plugins(&host, &reg).await.expect("pin");
    assert_eq!(pins.len(), 1);
    assert_eq!(host.pin_count(&digest), 1);

    let runner = Arc::new(ExternalRunner::without_http());
    let evaluator = runner.for_caller(Caller::default().with_plugin_host(Arc::clone(&host)));
    let (_, engine) = reg.compile_policy("pol").expect("compile policy");
    let bound = engine.expect("engine").bind(&evaluator);

    let (res, err) = bound
        .evaluate(
            &Evaluation::new(
                Phase::Input,
                vec![Segment::text("u", "hello redactme world").with_role(Role::User)],
            ),
            None,
        )
        .await;
    assert!(err.is_none());
    assert!(res.changed);
    assert_eq!(res.segments[0].text, "hello [PLUGIN] world");
    assert_eq!(res.decisions[0].outcome, Outcome::Redacted);
    assert_eq!(res.decisions[0].categories, vec!["plugin.custom"]);

    drop(pins);
    assert_eq!(host.pin_count(&digest), 0);
}
