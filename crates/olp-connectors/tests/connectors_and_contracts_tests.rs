use std::collections::BTreeMap;
use std::sync::Arc;

use bytes::Bytes;
use http::{HeaderMap, Method};
use olp_connectors::catalog;
use olp_connectors::{
    AuthMode, Authenticator, ConnectorConfig, ConnectorKind, DefaultSet, DuplexConfig,
    DuplexTemplate, InteractionConfig, InteractionContext, InteractionTemplate, InvokeError,
    InvokeRequest, Invoker, MediaConfig, MediaInput, MediaPart, MediaTemplate, ModelBinding,
    PROFILE_REVISION, ProbeReason, ProbeTarget, Prober, UnaryConfig, UnaryContext, UnaryTemplate,
    default_profile_endpoint, lookup_profile, profiles, supports,
};
use olp_domain::oif::{BlobReference, Limits, parse_json};
use olp_platform::egress::{EgressError, Policy};
use olp_platform::signing::{self, Key, Keyring};
use olp_protocols::wire::WireFormat;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

#[test]
fn all_11_connector_kinds_and_12_auth_modes_roundtrip() {
    assert_eq!(ConnectorKind::ALL.len(), 11);
    for kind in ConnectorKind::ALL {
        let s = kind.as_str();
        let parsed: ConnectorKind = match s.parse() {
            Ok(k) => k,
            Err(err) => panic!("failed to parse kind {s}: {err}"),
        };
        assert_eq!(parsed, kind);
    }

    assert_eq!(AuthMode::ALL.len(), 12);
    for mode in AuthMode::ALL {
        let s = mode.as_str();
        let parsed: AuthMode = match s.parse() {
            Ok(m) => m,
            Err(err) => panic!("failed to parse auth mode {s}: {err}"),
        };
        assert_eq!(parsed, mode);
    }

    assert!(!AuthMode::None.secret_required());
    assert!(!AuthMode::Adc.secret_required());
    assert!(!AuthMode::AzureDefault.secret_required());
    assert!(!AuthMode::DefaultChain.secret_required());
    assert!(AuthMode::ApiKey.secret_required());
    assert!(AuthMode::Static.secret_required());
    assert!(AuthMode::IbmIam.secret_required());
    assert!(AuthMode::ApiKey.supports_caller_source(ConnectorKind::OpenAi));
    assert!(!AuthMode::Static.supports_caller_source(ConnectorKind::Bedrock));
}

#[test]
fn data_driven_profiles_cover_kinds_dialects_and_url_resolution() {
    let all = profiles();
    assert!(all.len() >= 45, "expected 45+ profiles, got {}", all.len());

    for id in [
        "openai-chat",
        "anthropic-messages",
        "gemini-generation",
        "azure-legacy-chat",
        "azure-v1-responses",
        "vertex-gemini",
        "vertex-anthropic",
        "vertex-openai",
        "bedrock-converse",
        "bedrock-anthropic-invoke",
        "sagemaker-openai-chat",
        "watsonx-chat",
        "cohere-v2",
        "bedrock-knowledge-bases",
        "vertex-rag-engine",
        "azure-ai-search",
    ] {
        assert!(lookup_profile(id, PROFILE_REVISION).is_ok(), "missing {id}");
    }
    assert!(lookup_profile("unknown-profile", PROFILE_REVISION).is_err());

    let openai_cfg = ConnectorConfig::default();
    assert_eq!(
        openai_cfg
            .url(WireFormat::Chat, "gpt-4o", false)
            .ok()
            .as_deref(),
        Some("https://api.openai.com/v1/chat/completions")
    );

    let azure_cfg = ConnectorConfig {
        kind: ConnectorKind::AzureOpenAi,
        profile_id: "azure-legacy-chat".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::ApiKey,
        endpoint: "https://my-res.openai.azure.com".to_owned(),
        deployment: "gpt-4o-dep".to_owned(),
        api_version: "2024-10-21".to_owned(),
        vendor_id: "azure-openai".to_owned(),
        ..ConnectorConfig::default()
    };
    assert_eq!(
        azure_cfg
            .url(WireFormat::Chat, "gpt-4o-dep", false)
            .ok()
            .as_deref(),
        Some(
            "https://my-res.openai.azure.com/openai/deployments/gpt-4o-dep/chat/completions?api-version=2024-10-21"
        )
    );

    verify_vertex_and_bedrock_profiles();
    verify_sagemaker_watsonx_and_capabilities();
}

fn verify_vertex_and_bedrock_profiles() {
    let vertex_ep = default_profile_endpoint(
        ConnectorKind::VertexAi,
        "vertex-anthropic",
        "us-east5",
        "my-proj",
    );
    assert_eq!(
        vertex_ep,
        "https://us-east5-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-east5/publishers/anthropic"
    );
    let vertex_anth = ConnectorConfig {
        kind: ConnectorKind::VertexAi,
        profile_id: "vertex-anthropic".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::ServiceAccount,
        endpoint: vertex_ep,
        cloud_region: "us-east5".to_owned(),
        cloud_project: "my-proj".to_owned(),
        vendor_id: "google-vertex".to_owned(),
        ..ConnectorConfig::default()
    };
    assert!(vertex_anth.validate(&Policy::default()).is_ok());
    assert_eq!(
        vertex_anth
            .url(WireFormat::Anthropic, "claude-sonnet-4", true)
            .ok()
            .as_deref(),
        Some(
            "https://us-east5-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-east5/publishers/anthropic/models/claude-sonnet-4:streamRawPredict"
        )
    );
    let wrapped = match vertex_anth.wrap_body(
        br#"{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hi"}]}"#,
        WireFormat::Anthropic,
    ) {
        Ok(b) => b,
        Err(err) => panic!("wrap body failed: {err}"),
    };
    let wrapped_json: serde_json::Value = match serde_json::from_slice(&wrapped) {
        Ok(v) => v,
        Err(err) => panic!("parse wrapped json: {err}"),
    };
    assert_eq!(
        wrapped_json
            .get("anthropic_version")
            .and_then(serde_json::Value::as_str),
        Some("vertex-2023-10-16")
    );
    assert!(wrapped_json.get("model").is_none());

    let bedrock_ep =
        default_profile_endpoint(ConnectorKind::Bedrock, "bedrock-converse", "us-east-1", "");
    assert_eq!(
        bedrock_ep,
        "https://bedrock-runtime.us-east-1.amazonaws.com"
    );
    let bedrock_cfg = ConnectorConfig {
        kind: ConnectorKind::Bedrock,
        profile_id: "bedrock-converse".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::Static,
        endpoint: bedrock_ep,
        cloud_region: "us-east-1".to_owned(),
        vendor_id: "amazon-bedrock".to_owned(),
        ..ConnectorConfig::default()
    };
    assert_eq!(
        bedrock_cfg
            .url(WireFormat::Bedrock, "amazon.nova-pro-v1:0", true)
            .ok()
            .as_deref(),
        Some(
            "https://bedrock-runtime.us-east-1.amazonaws.com/model/amazon.nova-pro-v1%3A0/converse-stream"
        )
    );
}

fn verify_sagemaker_watsonx_and_capabilities() {
    let sm_cfg = ConnectorConfig {
        kind: ConnectorKind::SageMaker,
        profile_id: "sagemaker-openai-chat".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::Static,
        endpoint: default_profile_endpoint(
            ConnectorKind::SageMaker,
            "sagemaker-openai-chat",
            "us-west-2",
            "",
        ),
        cloud_region: "us-west-2".to_owned(),
        vendor_id: "amazon-sagemaker".to_owned(),
        ..ConnectorConfig::default()
    };
    assert_eq!(
        sm_cfg
            .url(WireFormat::Chat, "my-ep/my-comp", false)
            .ok()
            .as_deref(),
        Some(
            "https://runtime.sagemaker.us-west-2.amazonaws.com/endpoints/my-ep/inference-components/my-comp/openai/v1/chat/completions"
        )
    );

    let wx_cfg = ConnectorConfig {
        kind: ConnectorKind::Watsonx,
        profile_id: "watsonx-chat".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::IbmIam,
        endpoint: default_profile_endpoint(ConnectorKind::Watsonx, "watsonx-chat", "us-south", ""),
        cloud_region: "us-south".to_owned(),
        cloud_project: "proj-123".to_owned(),
        vendor_id: "ibm-watsonx".to_owned(),
        ..ConnectorConfig::default()
    };
    assert_eq!(
        wx_cfg
            .url(WireFormat::Chat, "ibm/granite-3-8b-instruct", true)
            .ok()
            .as_deref(),
        Some("https://us-south.ml.cloud.ibm.com/ml/v1/text/chat_stream?version=2025-10-25")
    );
    let wx_body = match wx_cfg.wrap_body(
        br#"{"model":"ibm/granite","stream":true,"tool_choice":"auto"}"#,
        WireFormat::Chat,
    ) {
        Ok(b) => b,
        Err(err) => panic!("watsonx wrap failed: {err}"),
    };
    let wx_json: serde_json::Value = match serde_json::from_slice(&wx_body) {
        Ok(v) => v,
        Err(err) => panic!("parse watsonx json: {err}"),
    };
    assert_eq!(
        wx_json.get("model_id").and_then(serde_json::Value::as_str),
        Some("ibm/granite")
    );
    assert_eq!(
        wx_json
            .get("project_id")
            .and_then(serde_json::Value::as_str),
        Some("proj-123")
    );
    assert_eq!(
        wx_json
            .get("tool_choice_option")
            .and_then(serde_json::Value::as_str),
        Some("auto")
    );
    assert!(wx_json.get("stream").is_none());

    assert!(supports(
        ConnectorKind::OpenAi,
        "openai",
        "generation",
        "openai",
        "streaming"
    ));
    assert!(supports(
        ConnectorKind::Bedrock,
        "amazon-bedrock",
        "bedrock_invoke",
        "bedrock",
        "unary"
    ));
    assert!(!supports(
        ConnectorKind::OpenAi,
        "openai",
        "bedrock_invoke",
        "bedrock",
        "unary"
    ));
}

#[test]
fn execution_contracts_compile_and_bind_unary_media_duplex_and_interaction() {
    verify_unary_contract();
    verify_media_contract();
    verify_duplex_contract();
    verify_interaction_contract();
}

fn verify_unary_contract() {
    let mut voyage_cfg = ConnectorConfig {
        kind: ConnectorKind::OpenAiCompatible,
        profile_id: "voyage-embeddings".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::ApiKey,
        endpoint: "https://api.voyageai.com/v1".to_owned(),
        vendor_id: "voyage".to_owned(),
        ..ConnectorConfig::default()
    };
    voyage_cfg.bindings.insert(
        "embed-route".to_owned(),
        ModelBinding {
            model: "voyage-3".to_owned(),
            ..ModelBinding::default()
        },
    );
    let unary_tpl = match UnaryTemplate::compile(UnaryConfig {
        provider: voyage_cfg,
        provider_id: "prov-1".to_owned(),
        revision_id: "rev-1".to_owned(),
        model: "embed-route".to_owned(),
        operation: "embeddings".to_owned(),
        allow_provider_fetched_documents: false,
    }) {
        Ok(t) => t,
        Err(err) => panic!("unary compile failed: {err}"),
    };
    let req = match UnaryTemplate::parse_request(
        "openai-embeddings",
        br#"{"model":"embed-route","input":"hello world","dimensions":512}"#,
        1024,
    ) {
        Ok(r) => r,
        Err(err) => panic!("unary parse failed: {err}"),
    };
    let plan = match unary_tpl.bind(
        req,
        &UnaryContext {
            route: "embed-route".to_owned(),
            ..UnaryContext::default()
        },
    ) {
        Ok(p) => p,
        Err(err) => panic!("unary bind failed: {err}"),
    };
    assert_eq!(plan.receipt().class, "qualified_interaction");
    let lowered: serde_json::Value = match serde_json::from_slice(plan.body()) {
        Ok(v) => v,
        Err(err) => panic!("parse lowered body: {err}"),
    };
    assert_eq!(
        lowered
            .get("output_dimension")
            .and_then(serde_json::Value::as_i64),
        Some(512)
    );
    assert_eq!(
        lowered.get("model").and_then(serde_json::Value::as_str),
        Some("voyage-3")
    );
}

fn verify_media_contract() {
    let media_tpl = match MediaTemplate::compile(MediaConfig {
        provider: ConnectorConfig::default(),
        provider_id: "prov-1".to_owned(),
        revision_id: "rev-1".to_owned(),
        model: "gpt-image-1".to_owned(),
        operation: "image_generation".to_owned(),
    }) {
        Ok(t) => t,
        Err(err) => panic!("media compile failed: {err}"),
    };
    let src_doc = match parse_json(
        br#"{"model":"img-route","prompt":"a cat"}"#,
        Limits::default(),
    ) {
        Ok(d) => d,
        Err(err) => panic!("parse media doc: {err}"),
    };
    let bound_media = match media_tpl.bind(&MediaInput {
        route: "img-route".to_owned(),
        mode: "unary".to_owned(),
        source: Some(src_doc),
        json: br#"{"model":"gpt-image-1","prompt":"a cat"}"#.to_vec(),
        parts: Vec::new(),
        caller_parts: Vec::new(),
    }) {
        Ok(b) => b,
        Err(err) => panic!("media bind failed: {err}"),
    };
    assert_eq!(bound_media.receipt.operation, "image_generation");

    let tx_tpl = match MediaTemplate::compile(MediaConfig {
        provider: ConnectorConfig::default(),
        provider_id: "prov-1".to_owned(),
        revision_id: "rev-1".to_owned(),
        model: "whisper-1".to_owned(),
        operation: "transcription".to_owned(),
    }) {
        Ok(t) => t,
        Err(err) => panic!("transcription compile failed: {err}"),
    };
    let blob = match BlobReference::new("blob-1", "a".repeat(64), "audio/mpeg", 128) {
        Ok(b) => b,
        Err(err) => panic!("blob ref failed: {err}"),
    };
    let part_model = MediaPart {
        name: "model".to_owned(),
        text: Some("whisper-1".to_owned()),
        blob: BlobReference::default(),
        filename: String::new(),
        content_type: String::new(),
    };
    let part_file = MediaPart {
        name: "file".to_owned(),
        text: None,
        blob,
        filename: "clip.mp3".to_owned(),
        content_type: "audio/mpeg".to_owned(),
    };
    assert!(
        tx_tpl
            .bind(&MediaInput {
                route: "tx-route".to_owned(),
                mode: "unary".to_owned(),
                source: None,
                json: Vec::new(),
                parts: vec![part_model.clone(), part_file.clone()],
                caller_parts: vec![part_model, part_file],
            })
            .is_ok()
    );
}

fn verify_duplex_contract() {
    let vertex_live_cfg = ConnectorConfig {
        kind: ConnectorKind::VertexAi,
        profile_id: "vertex-realtime".to_owned(),
        profile_revision: PROFILE_REVISION.to_owned(),
        auth_mode: AuthMode::Adc,
        endpoint:
            "https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1"
                .to_owned(),
        cloud_region: "us-central1".to_owned(),
        cloud_project: "p".to_owned(),
        vendor_id: "google-vertex".to_owned(),
        ..ConnectorConfig::default()
    };
    let duplex_tpl = match DuplexTemplate::compile(&DuplexConfig {
        provider: vertex_live_cfg,
        model: "gemini-2.0-flash-live".to_owned(),
    }) {
        Ok(t) => t,
        Err(err) => panic!("duplex compile failed: {err}"),
    };
    assert!(duplex_tpl.setup_ack());
    let setup_frame = br#"{"setup":{"model":"alias-model"}}"#;
    let inspected = match duplex_tpl.inspect_setup(setup_frame, 4096) {
        Ok(s) => s,
        Err(err) => panic!("duplex inspect failed: {err}"),
    };
    assert_eq!(inspected.model, "alias-model");
    let bound_frame = match duplex_tpl.bind_setup(
        setup_frame,
        "projects/p/locations/us-central1/publishers/google/models/gemini-2.0-flash-live",
    ) {
        Ok(f) => f,
        Err(err) => panic!("duplex bind failed: {err}"),
    };
    assert!(String::from_utf8_lossy(&bound_frame).contains("gemini-2.0-flash-live"));
}

fn verify_interaction_contract() {
    let mut chat_cfg = ConnectorConfig::default();
    chat_cfg.operation_defaults.insert(
        "generation".to_owned(),
        DefaultSet {
            dialect: "openai-chat".to_owned(),
            values: BTreeMap::from([("temperature".to_owned(), serde_json::json!(0.2))]),
            native_options: BTreeMap::new(),
        },
    );
    let interaction_tpl = match InteractionTemplate::compile(InteractionConfig {
        provider: chat_cfg,
        provider_id: "prov-1".to_owned(),
        revision_id: "rev-1".to_owned(),
        model: "gpt-4o".to_owned(),
        max_body_bytes: 0,
        max_event_bytes: 0,
    }) {
        Ok(t) => t,
        Err(err) => panic!("interaction compile failed: {err}"),
    };
    let plan = match interaction_tpl.bind_native(
        br#"{"model":"route-alias","messages":[{"role":"user","content":"hi"}]}"#,
        &InteractionContext {
            route: "route-alias".to_owned(),
            allow_provider_state: false,
            ..InteractionContext::default()
        },
    ) {
        Ok(p) => p,
        Err(err) => panic!("interaction bind failed: {err}"),
    };
    let out_json: serde_json::Value = match serde_json::from_slice(plan.prepared.document().bytes())
    {
        Ok(v) => v,
        Err(err) => panic!("parse interaction body: {err}"),
    };
    assert_eq!(
        out_json.get("model").and_then(serde_json::Value::as_str),
        Some("gpt-4o")
    );
    assert_eq!(
        out_json
            .get("temperature")
            .and_then(serde_json::Value::as_f64),
        Some(0.2)
    );

    let stateful_err = interaction_tpl.bind_native(
        br#"{"model":"route-alias","store":true,"messages":[]}"#,
        &InteractionContext {
            route: "route-alias".to_owned(),
            allow_provider_state: false,
            ..InteractionContext::default()
        },
    );
    assert!(stateful_err.is_err());
}

async fn spawn_mock_openai_server() -> (std::net::SocketAddr, tokio::task::JoinHandle<()>) {
    let listener = match TcpListener::bind("127.0.0.1:0").await {
        Ok(l) => l,
        Err(err) => panic!("bind loopback failed: {err}"),
    };
    let addr = match listener.local_addr() {
        Ok(a) => a,
        Err(err) => panic!("local_addr failed: {err}"),
    };
    let server = tokio::spawn(async move {
        for _ in 0..8 {
            let Ok((mut socket, _)) = listener.accept().await else {
                break;
            };
            let mut buf = vec![0u8; 4096];
            let Ok(n) = socket.read(&mut buf).await else {
                break;
            };
            let req = String::from_utf8_lossy(&buf[..n]);
            let req_lower = req.to_ascii_lowercase();
            let resp = if req.starts_with("POST /v1/chat/completions ") {
                if req_lower.contains("authorization: bearer sk-live-secret") {
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 25\r\n\r\n{\"id\":\"cmpl-1\",\"ok\":true}"
                } else {
                    "HTTP/1.1 401 Unauthorized\r\nContent-Length: 12\r\n\r\nunauthorized"
                }
            } else if req.starts_with("GET /v1/models ") {
                if req_lower.contains("authorization: bearer sk-bad") {
                    "HTTP/1.1 401 Unauthorized\r\nContent-Length: 19\r\n\r\nrejected sk-bad key"
                } else {
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 43\r\n\r\n{\"data\":[{\"id\":\"gpt-4o\"},{\"id\":\"gpt-4.1\"}]}"
                }
            } else if req.starts_with("GET /v1/redirect ") {
                "HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1/other\r\nContent-Length: 0\r\n\r\n"
            } else {
                "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"
            };
            let _ = socket.write_all(resp.as_bytes()).await;
        }
    });
    (addr, server)
}

#[tokio::test]
async fn ssrf_safe_invoke_and_probe_against_mock_local_server() {
    let (addr, server) = spawn_mock_openai_server().await;
    let cfg = ConnectorConfig {
        endpoint: format!("http://{addr}/v1"),
        ..ConnectorConfig::default()
    };

    let strict_auth = match Authenticator::standard(&Policy::default()) {
        Ok(a) => Arc::new(a),
        Err(err) => panic!("strict auth init failed: {err}"),
    };
    let strict_invoker = Invoker::new(Policy::default(), Arc::clone(&strict_auth));
    let ssrf_err = strict_invoker
        .invoke(InvokeRequest {
            config: cfg.clone(),
            wire: WireFormat::Chat,
            model: "gpt-4o".to_owned(),
            stream: false,
            method: Method::POST,
            override_url: None,
            headers: HeaderMap::new(),
            body: Bytes::from_static(br#"{"model":"gpt-4o","messages":[]}"#),
            secret: b"sk-live-secret".to_vec(),
            network_secret: Vec::new(),
            timeout: None,
            max_response_bytes: None,
        })
        .await;
    assert!(matches!(
        ssrf_err,
        Err(InvokeError::Egress(
            EgressError::InvalidEndpoint(_) | EgressError::UnsafeDestination
        ))
    ));

    let loopback_net = match "127.0.0.0/8".parse() {
        Ok(n) => n,
        Err(err) => panic!("parse cidr: {err}"),
    };
    let local_policy = Policy {
        allowed_networks: vec![loopback_net],
        plain_http_hosts: vec!["127.0.0.1".to_owned()],
    };
    let local_auth = match Authenticator::standard(&local_policy) {
        Ok(a) => Arc::new(a),
        Err(err) => panic!("local auth init failed: {err}"),
    };
    let invoker = Invoker::new(local_policy.clone(), Arc::clone(&local_auth));
    let invoke_res = match invoker
        .invoke(InvokeRequest {
            config: cfg.clone(),
            wire: WireFormat::Chat,
            model: "gpt-4o".to_owned(),
            stream: false,
            method: Method::POST,
            override_url: None,
            headers: HeaderMap::new(),
            body: Bytes::from_static(br#"{"model":"gpt-4o","messages":[]}"#),
            secret: b"sk-live-secret".to_vec(),
            network_secret: Vec::new(),
            timeout: None,
            max_response_bytes: None,
        })
        .await
    {
        Ok(r) => r,
        Err(err) => panic!("allowlisted invoke failed: {err}"),
    };
    assert_eq!(invoke_res.status, 200);
    assert!(invoke_res.sensitive.contains("sk-live-secret"));

    let prober = Prober::new(local_policy, local_auth);
    assert_prober_behaviors(&prober, &cfg).await;
    server.abort();
}

async fn assert_prober_behaviors(prober: &Prober, cfg: &ConnectorConfig) {
    let ok_probe = match prober
        .probe(&ProbeTarget {
            provider_id: "prov-local".to_owned(),
            config: cfg.clone(),
            credential: b"sk-live-secret".to_vec(),
            network_secret: Vec::new(),
            probe_model: None,
            custom_path: None,
        })
        .await
    {
        Ok(p) => p,
        Err(err) => panic!("probe failed: {err}"),
    };
    assert_eq!(ok_probe.status, 200);
    assert_eq!(ok_probe.discovered_models, vec!["gpt-4o", "gpt-4.1"]);

    let Err(bad_cred) = prober
        .probe(&ProbeTarget {
            provider_id: "prov-local".to_owned(),
            config: cfg.clone(),
            credential: b"sk-bad".to_vec(),
            network_secret: Vec::new(),
            probe_model: None,
            custom_path: None,
        })
        .await
    else {
        panic!("expected 401 failure");
    };
    assert_eq!(bad_cred.reason, ProbeReason::CredentialInvalid);
    assert!(!bad_cred.detail.contains("sk-bad"));
    assert!(bad_cred.detail.contains("[REDACTED]"));

    let Err(redir_err) = prober
        .probe(&ProbeTarget {
            provider_id: "prov-local".to_owned(),
            config: cfg.clone(),
            credential: b"sk-live-secret".to_vec(),
            network_secret: Vec::new(),
            probe_model: None,
            custom_path: Some("redirect".to_owned()),
        })
        .await
    else {
        panic!("expected redirect refusal");
    };
    assert_eq!(redir_err.reason, ProbeReason::RedirectRefused);
}

#[test]
fn signed_embedded_catalog_verifies_and_rejects_tampering() {
    let signed = match catalog::embedded() {
        Ok(s) => s,
        Err(err) => panic!("embedded catalog verification failed: {err}"),
    };
    assert_eq!(signed.catalog.api_version, catalog::API_VERSION);
    assert_eq!(signed.catalog.currency, "USD");
    assert_ne!(signed.catalog.vendors.len(), 0);
    assert_eq!(signed.sha256.len(), 64);

    // Real model lookup by ID and alias
    let nova = signed
        .catalog
        .lookup_model("amazon-bedrock", "us.amazon.nova-2-lite-v1:0");
    assert!(nova.is_some());

    // Custom key signing & tamper detection
    let doc = match signing::encode_document(&signed.catalog) {
        Ok(d) => d,
        Err(err) => panic!("encode catalog failed: {err}"),
    };
    let dev_key = match signing::parse_seed("BNHFPXb/+yFwldjgk+QqwBHjBKirR5WthosOdbN69EA=") {
        Ok(k) => k,
        Err(err) => panic!("parse seed: {err}"),
    };
    let sig = match signing::sign(&[], "cat-2026a", &dev_key, &doc) {
        Ok(s) => s,
        Err(err) => panic!("sign catalog: {err}"),
    };
    let ring = match Keyring::new(vec![Key {
        id: "cat-2026a".to_owned(),
        public: dev_key.verifying_key(),
    }]) {
        Ok(r) => r,
        Err(err) => panic!("keyring: {err}"),
    };
    let verified = match catalog::load(&doc, &sig, &ring) {
        Ok(c) => c,
        Err(err) => panic!("load verified catalog: {err}"),
    };
    assert_eq!(verified.key_id, "cat-2026a");

    let mut tampered = doc;
    tampered[0] = b' ';
    assert!(catalog::load(&tampered, &sig, &ring).is_err());
}
