use std::collections::{BTreeMap, HashMap};
use std::net::{IpAddr, Ipv4Addr};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use axum::Router;
use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use chrono::Utc;
use ipnet::IpNet;
use olp_agents::auth::{
    AuthError, BoxFuture, ConsumerAuth, GrantHandoff, PersonalGrantBinding, UserAssertion,
    bind_mcp_grant, client_ip, cost_boundaries_for,
};
use olp_agents::mcp::accounting::{
    AccountingError, AttemptEvidence, Reservation, ReserveInput, ReserveResult, RetainedCall,
    ToolCallStatus, ToolLedger,
};
use olp_agents::mcp::executor::{
    CallRequest, CredentialLoader, McpExecutor, McpExecutorOptions, McpRateLimiter, RateLease,
    ToolAuthority,
};
use olp_agents::mcp::guardrails::{GuardrailEvaluation, ToolGuardrailEvaluator, ToolPolicies};
use olp_agents::mcp::messages::{
    CODE_INVALID_PARAMS, CODE_METHOD_NOT_FOUND, CODE_NOT_INITIALIZED, MessageKind,
    SUPPORTED_PROTOCOLS, negotiate_protocol, parse_message,
};
use olp_agents::mcp::outcome::{Outcome, Receipt, ResultCache};
use olp_agents::mcp::server::{
    McpGrantEnrollment, McpRuntime, McpServer, McpServerOptions, ResolvedToolset, ToolLookup,
};
use olp_agents::mcp::sessions::{
    MAX_PER_KEY, PrincipalIdentity, SessionBinding, SessionRecord, SessionStore,
};
use olp_agents::mcp::sessions_memory::MemorySessionStore;
use olp_agents::mcp::stdio::{ExecutableDirectory, ExecutableStarter};
use olp_agents::mcp::upstream::{
    ListedTool, ToolContent, ToolList, ToolResult, TransportOptions, Upstream, UpstreamDialer,
    UpstreamError, certify_catalog,
};
use olp_agents::mcp::workflow::{
    WorkflowSelectionError, select_workflow_toolsets, workflow_request_refusal,
};
use olp_domain::agent::{
    Draft as AgentDraft, OAuth, Revision as AgentRevision, Tool as DomainTool,
    Toolset as DomainToolset,
};
use olp_domain::authority::{Authority, KeyPolicy};
use olp_domain::guardrail::{Action, OnError, Phase};
use olp_domain::ids;
use olp_domain::oif::{Limits as OifLimits, parse_json_str};
use olp_guardrails::{
    Engine as GuardrailEngine, Entry as GuardrailEntry, Evaluation, EvaluationResult,
    GuardrailError, Revision as GuardrailRevision, compile as compile_guardrails,
};
use olp_limits::{LimitsError, Request as AdmissionRequest};
use olp_platform::secrets::AuthKey;
use olp_protocols::wire::{WireFormat, WireRequest};
use olp_routing::{
    McpDriftedTool, McpServer as RoutingMcpServer, McpStdioBinding, McpTool as RoutingMcpTool,
    McpToolsetResolution, McpTransport, Snapshot,
};
use olp_runtime::Release;
use serde_json::value::RawValue;
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use tower::ServiceExt;

fn test_auth_key() -> Arc<AuthKey> {
    Arc::new(AuthKey::new(b"test-auth-secret-32-bytes-long!!", "inst-1"))
}

fn make_authority(key_id: &str, project_id: &str, toolset_id: &str) -> Authority {
    Authority {
        id: key_id.to_owned(),
        project_id: Some(project_id.to_owned()),
        policy: KeyPolicy {
            scopes: vec!["tools".to_owned(), "inference".to_owned()],
            allowed_toolsets: vec![toolset_id.to_owned()],
            ..KeyPolicy::default()
        },
        ..Authority::default()
    }
}

fn raw_value(v: &Value) -> Box<RawValue> {
    RawValue::from_string(v.to_string()).unwrap_or_else(|e| panic!("raw value: {e}"))
}

fn make_tool_catalog_digest(tools: &[RoutingMcpTool]) -> String {
    let mut sorted = tools.to_vec();
    sorted.sort_by(|a, b| a.name.cmp(&b.name));
    let encoded = serde_json::to_vec(&sorted).unwrap_or_else(|e| panic!("serialize catalog: {e}"));
    hex::encode(Sha256::digest(&encoded))
}

struct MockUpstream {
    tools: Vec<ListedTool>,
    call_count: Arc<AtomicUsize>,
    last_args: Arc<Mutex<Vec<Vec<u8>>>>,
    result: ToolResult,
}

impl Upstream for MockUpstream {
    fn protocol(&self) -> &'static str {
        "2025-11-25"
    }

    fn list_tools<'a>(
        &'a self,
        _cursor: &'a str,
    ) -> BoxFuture<'a, Result<ToolList, UpstreamError>> {
        let tools = self.tools.clone();
        Box::pin(async move {
            Ok(ToolList {
                tools: Some(tools),
                next_cursor: String::new(),
            })
        })
    }

    fn call_tool<'a>(
        &'a self,
        _name: &'a str,
        arguments: &'a [u8],
    ) -> BoxFuture<'a, Result<ToolResult, UpstreamError>> {
        self.call_count.fetch_add(1, Ordering::SeqCst);
        self.last_args
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .push(arguments.to_vec());
        let res = self.result.clone();
        Box::pin(async move { Ok(res) })
    }

    fn list_changed(&self) -> bool {
        false
    }

    fn close(&self) -> BoxFuture<'_, ()> {
        Box::pin(async {})
    }
}

struct MockDialer {
    tools: Vec<ListedTool>,
    call_count: Arc<AtomicUsize>,
    last_args: Arc<Mutex<Vec<Vec<u8>>>>,
    result: ToolResult,
}

impl UpstreamDialer for MockDialer {
    fn dial<'a>(
        &'a self,
        _endpoint: &'a str,
        _credential: &'a [u8],
        _options: TransportOptions,
    ) -> BoxFuture<'a, Result<Box<dyn Upstream>, UpstreamError>> {
        let upstream = MockUpstream {
            tools: self.tools.clone(),
            call_count: Arc::clone(&self.call_count),
            last_args: Arc::clone(&self.last_args),
            result: self.result.clone(),
        };
        Box::pin(async move { Ok(Box::new(upstream) as Box<dyn Upstream>) })
    }
}

struct AllowAllLimiter;
struct NoopLease;

impl RateLease for NoopLease {
    fn settle(&self) -> BoxFuture<'_, Result<(), LimitsError>> {
        Box::pin(async { Ok(()) })
    }

    fn refund(&self) -> BoxFuture<'_, Result<(), LimitsError>> {
        Box::pin(async { Ok(()) })
    }
}

impl McpRateLimiter for AllowAllLimiter {
    fn reserve<'a>(
        &'a self,
        _request: &'a AdmissionRequest,
    ) -> BoxFuture<'a, Result<Option<Box<dyn RateLease>>, LimitsError>> {
        Box::pin(async { Ok(Some(Box::new(NoopLease) as Box<dyn RateLease>)) })
    }
}

#[derive(Default)]
struct InMemoryLedger {
    calls: Mutex<HashMap<String, (String, RetainedCall)>>,
}

impl ToolLedger for InMemoryLedger {
    fn reserve(
        &self,
        input: ReserveInput,
    ) -> BoxFuture<'_, Result<ReserveResult, AccountingError>> {
        let mut guard = self.calls.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some((orig_digest, prior)) = guard.get(&input.call_digest) {
            let mut repeat = prior.clone();
            if orig_digest != &input.input_digest {
                repeat.conflict = true;
            }
            return Box::pin(async move { Ok(ReserveResult::Repeat(repeat)) });
        }
        let attempt_id = ids::new_uuid_v7();
        let dispatch_id = ids::new_uuid_v7();
        let reservation = Reservation {
            approval: input.approval,
            api_key_id: input.authority.id.clone(),
            project_id: input.authority.project_id.clone().unwrap_or_default(),
            authority: input.authority,
            dispatch_id: dispatch_id.clone(),
            claim_id: ids::new_uuid_v7(),
            run_id: input.run_id,
            step_id: ids::new_uuid_v7(),
            attempt_id: attempt_id.clone(),
            toolset_id: input.toolset_id,
            toolset_revision_id: input.toolset_revision_id,
            tool_alias: input.tool_alias,
            input_digest: input.input_digest.clone(),
            call_digest: input.call_digest.clone(),
            agent_principal_id: String::new(),
            member_principal_id: String::new(),
            delegation_pair_digest: String::new(),
            unit_price: input.unit_price,
            currency: "USD".to_owned(),
        };
        guard.insert(
            input.call_digest,
            (
                input.input_digest,
                RetainedCall {
                    attempt_id,
                    dispatch_id,
                    status: ToolCallStatus::InProgress,
                    conflict: false,
                },
            ),
        );
        Box::pin(async move { Ok(ReserveResult::Reserved(Box::new(reservation))) })
    }

    fn mark_dispatched<'a>(
        &'a self,
        _reservation: &'a Reservation,
        _evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        Box::pin(async { Ok(()) })
    }

    fn release_undispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        self.calls
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .remove(&reservation.call_digest);
        Box::pin(async { Ok(()) })
    }

    fn refuse_undispatched<'a>(
        &'a self,
        reservation: &'a Reservation,
        _evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        if let Some((_, call)) = self
            .calls
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .get_mut(&reservation.call_digest)
        {
            call.status = ToolCallStatus::GuardrailBlocked;
        }
        Box::pin(async { Ok(()) })
    }

    fn settle<'a>(
        &'a self,
        reservation: &'a Reservation,
        evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        if let Some((_, call)) = self
            .calls
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .get_mut(&reservation.call_digest)
        {
            call.status = evidence.status;
        }
        Box::pin(async { Ok(()) })
    }

    fn mark_unknown<'a>(
        &'a self,
        reservation: &'a Reservation,
        _evidence: &'a AttemptEvidence,
    ) -> BoxFuture<'a, Result<(), AccountingError>> {
        if let Some((_, call)) = self
            .calls
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .get_mut(&reservation.call_digest)
        {
            call.status = ToolCallStatus::OutcomeUnknown;
        }
        Box::pin(async { Ok(()) })
    }
}

struct StaticAuthority {
    allow: bool,
}

impl ToolAuthority for StaticAuthority {
    fn authorize_mcp_tool(
        &self,
        _authority: &Authority,
        _toolset_id: &str,
        _revision_id: &str,
        _project_id: &str,
        _server_id: &str,
        _server_revision_id: &str,
    ) -> Result<(), AuthError> {
        if self.allow {
            Ok(())
        } else {
            Err(AuthError::PermissionDenied)
        }
    }

    fn admit_task_capability_attempt<'a>(
        &'a self,
        _authority: &'a Authority,
        _scope: &'a str,
        _toolset_id: &'a str,
        _revision_id: &'a str,
        _project_id: Option<&'a str>,
        _dispatch_id: &'a str,
    ) -> BoxFuture<'a, Result<(), AuthError>> {
        Box::pin(async { Ok(()) })
    }

    fn verify_entra_user<'a>(
        &'a self,
        _assertion: &'a str,
        _authority: &'a Authority,
        _issuer: &'a str,
        _client_id: &'a str,
    ) -> BoxFuture<'a, Result<UserAssertion, AuthError>> {
        Box::pin(async { Err(AuthError::InvalidKey) })
    }
}

struct MockRuntime {
    keys: HashMap<String, Authority>,
    release: Arc<Release>,
}

impl ConsumerAuth for MockRuntime {
    fn authenticate(&self, secret: &str) -> Result<Authority, AuthError> {
        self.keys.get(secret).cloned().ok_or(AuthError::InvalidKey)
    }
}

impl McpRuntime for MockRuntime {
    fn release(&self) -> Option<Arc<Release>> {
        Some(Arc::clone(&self.release))
    }

    fn authorize_agent_resource(
        &self,
        authority: &Authority,
        _scope: &str,
        id: &str,
        _revision: &str,
        project: &str,
    ) -> Result<(), AuthError> {
        if authority.project_id.as_deref() == Some(project)
            && authority.policy.allowed_toolsets.iter().any(|t| t == id)
        {
            Ok(())
        } else {
            Err(AuthError::PermissionDenied)
        }
    }

    fn authorize_mcp_tool(
        &self,
        authority: &Authority,
        id: &str,
        _revision: &str,
        project: &str,
        _server: &str,
        _server_revision: &str,
    ) -> Result<(), AuthError> {
        self.authorize_agent_resource(authority, "tools", id, "", project)
    }
}

struct StaticEnrollment;

impl McpGrantEnrollment for StaticEnrollment {
    fn start(
        &self,
        _binding: PersonalGrantBinding,
    ) -> BoxFuture<'_, Result<GrantHandoff, AuthError>> {
        Box::pin(async {
            Ok(GrantHandoff {
                enrollment_id: ids::new_uuid_v7(),
                handoff_token: "handoff-xyz".to_owned(),
                expires_at: Utc::now() + chrono::Duration::minutes(5),
            })
        })
    }
}

struct StaticCreds;

impl CredentialLoader for StaticCreds {
    fn load<'a>(&'a self, _id: &'a str) -> BoxFuture<'a, Result<Vec<u8>, AuthError>> {
        Box::pin(async { Ok(b"upstream-secret-token".to_vec()) })
    }
}

struct EngineEvaluator;

impl ToolGuardrailEvaluator for EngineEvaluator {
    fn evaluate(
        &self,
        eval: GuardrailEvaluation,
    ) -> BoxFuture<'_, Result<EvaluationResult, GuardrailError>> {
        Box::pin(async move {
            let mut req = Evaluation::new(eval.phase, eval.segments);
            req.request_id = eval.request_id;
            let (res, err) = eval.engine.evaluate(&req, Some(&eval.masks)).await;
            if let Some(e) = err {
                return Err(e);
            }
            Ok(res)
        })
    }
}

struct StaticPolicies(Arc<GuardrailEngine>);

impl ToolPolicies for StaticPolicies {
    fn tool_guardrail_engine(
        &self,
        _toolset_id: &str,
        _key_id: &str,
    ) -> Option<Arc<GuardrailEngine>> {
        Some(Arc::clone(&self.0))
    }
}

struct McpFixture {
    server: Arc<McpServer>,
    executor: Arc<McpExecutor>,
    release: Arc<Release>,
    project_id: String,
    toolset_id: String,
    toolset_rev_id: String,
    server_id: String,
    tool_alias: String,
    call_count: Arc<AtomicUsize>,
    last_args: Arc<Mutex<Vec<Vec<u8>>>>,
}

fn build_mcp_snapshot(
    project_id: &str,
    server_id: &str,
    toolset_id: &str,
    toolset_rev_id: &str,
    oauth: Option<OAuth>,
) -> (Snapshot, Vec<ListedTool>, String) {
    let server_rev_id = ids::new_uuid_v7();
    let schema = json!({
        "type": "object",
        "properties": { "query": { "type": "string" } },
        "required": ["query"],
        "additionalProperties": false
    });
    let routing_tools = vec![RoutingMcpTool {
        name: "search_docs".to_owned(),
        description: "Search internal documentation".to_owned(),
        input_schema: schema.clone(),
    }];
    let listed = vec![ListedTool {
        name: "search_docs".to_owned(),
        description: "Search internal documentation".to_owned(),
        input_schema: raw_value(&schema),
    }];
    let catalog_digest = make_tool_catalog_digest(&routing_tools);
    let tool_alias = ids::tool_alias(server_id, "search_docs");

    let mut snapshot = Snapshot::default();
    snapshot.generation.id = ids::new_uuid_v7();
    snapshot.generation.ordinal = 1;
    snapshot.mcp_servers.push(RoutingMcpServer {
        delegation: None,
        stdio: None,
        oauth,
        id: server_id.to_owned(),
        project_id: project_id.to_owned(),
        revision_id: server_rev_id.clone(),
        endpoint: "https://mcp.example.test/mcp".to_owned(),
        transport: McpTransport::StreamableHttp,
        protocol_version: "2025-11-25".to_owned(),
        digest: catalog_digest.clone(),
        credential_id: None,
        unit_price: Some("0.01".to_owned()),
        tool_prices: BTreeMap::new(),
        calls_per_minute: 60,
        max_concurrency: 4,
        per_key_calls_per_minute: 30,
        per_key_max_concurrency: 2,
        tools: routing_tools,
    });
    let toolset_def = AgentDraft {
        project_id: project_id.to_owned(),
        name: "docs-toolset".to_owned(),
        toolset: Some(DomainToolset {
            tools: vec![DomainTool {
                classification: "read_only".to_owned(),
                server_id: server_id.to_owned(),
                revision_id: server_rev_id,
                catalog_digest,
                name: "search_docs".to_owned(),
                alias: tool_alias.clone(),
            }],
        }),
        agent: None,
        prompt: None,
    };
    let toolset_digest = toolset_def.digest();
    snapshot.agent_publications.push(AgentRevision {
        id: toolset_rev_id.to_owned(),
        publication_id: toolset_id.to_owned(),
        project_id: project_id.to_owned(),
        kind: "toolset".to_owned(),
        digest: toolset_digest,
        current: true,
        labels: Vec::new(),
        definition: toolset_def,
    });
    (snapshot, listed, tool_alias)
}

fn build_mcp_fixture(result: ToolResult, oauth: Option<OAuth>) -> McpFixture {
    let project_id = ids::new_uuid_v7();
    let server_id = ids::new_uuid_v7();
    let toolset_id = ids::new_uuid_v7();
    let toolset_rev_id = ids::new_uuid_v7();
    let (snapshot, listed, tool_alias) =
        build_mcp_snapshot(&project_id, &server_id, &toolset_id, &toolset_rev_id, oauth);
    let release = Arc::new(
        Release::new(ids::new_uuid_v7(), 1, &snapshot, HashMap::new())
            .unwrap_or_else(|e| panic!("release: {e}")),
    );
    let mut keys = HashMap::new();
    keys.insert(
        "olp_key_one".to_owned(),
        make_authority(&ids::new_uuid_v7(), &project_id, &toolset_id),
    );
    keys.insert(
        "olp_key_two".to_owned(),
        make_authority(&ids::new_uuid_v7(), &project_id, &toolset_id),
    );
    let mut workload_auth = make_authority(&ids::new_uuid_v7(), &project_id, &toolset_id);
    workload_auth.workload_issuer_id = Some(ids::new_uuid_v7());
    "end-user-digest-1".clone_into(&mut workload_auth.end_user_digest);
    keys.insert("olp_workload_user".to_owned(), workload_auth);

    let runtime = Arc::new(MockRuntime {
        keys,
        release: Arc::clone(&release),
    });
    let call_count = Arc::new(AtomicUsize::new(0));
    let last_args = Arc::new(Mutex::new(Vec::new()));
    let dialer = Arc::new(MockDialer {
        tools: listed,
        call_count: Arc::clone(&call_count),
        last_args: Arc::clone(&last_args),
        result,
    });
    let executor = Arc::new(McpExecutor::new(McpExecutorOptions {
        dialer,
        ledger: Arc::new(InMemoryLedger::default()),
        limiter: Some(Arc::new(AllowAllLimiter)),
        authority: Arc::new(StaticAuthority { allow: true }),
        credentials: Some(Arc::new(StaticCreds)),
        grants: None,
        guardrails: Some(Arc::new(EngineEvaluator)),
        auth_key: test_auth_key(),
    }));
    let server = McpServer::new(McpServerOptions {
        runtime,
        executor: Some(Arc::clone(&executor)),
        grants: Some(Arc::new(StaticEnrollment)),
        sessions: Some(Arc::new(MemorySessionStore::new())),
        trusted_proxies: Vec::new(),
    });
    McpFixture {
        server,
        executor,
        release,
        project_id,
        toolset_id,
        toolset_rev_id,
        server_id,
        tool_alias,
        call_count,
        last_args,
    }
}

async fn post_mcp(
    router: &Router,
    uri: &str,
    key: &str,
    session_id: Option<&str>,
    body: &Value,
) -> (StatusCode, HeaderMap, Vec<u8>) {
    let mut builder = Request::builder()
        .method("POST")
        .uri(uri)
        .header(header::AUTHORIZATION, format!("Bearer {key}"))
        .header(header::CONTENT_TYPE, "application/json")
        .header(header::ACCEPT, "application/json");
    if let Some(sid) = session_id {
        builder = builder.header("mcp-session-id", sid);
    }
    let req = builder
        .body(Body::from(body.to_string()))
        .unwrap_or_else(|e| panic!("req: {e}"));
    let resp = router
        .clone()
        .oneshot(req)
        .await
        .unwrap_or_else(|e| panic!("resp: {e}"));
    let status = resp.status();
    let headers = resp.headers().clone();
    let bytes = to_bytes(resp.into_body(), 1 << 20)
        .await
        .unwrap_or_else(|e| panic!("body: {e}"))
        .to_vec();
    (status, headers, bytes)
}

async fn open_initialized_session(router: &Router, toolset_id: &str) -> String {
    let init_body = json!({
        "jsonrpc": "2.0",
        "id": 9_007_199_254_740_993_i64,
        "method": "initialize",
        "params": { "protocolVersion": "2025-11-25" }
    });
    let (status, headers, bytes) = post_mcp(
        router,
        &format!("/mcp?toolset_id={toolset_id}"),
        "olp_key_one",
        None,
        &init_body,
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(String::from_utf8_lossy(&bytes).contains("9007199254740993"));
    let session_id = headers
        .get("mcp-session-id")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_owned();
    assert_ne!(session_id, "");

    let (_, _, uninit_bytes) = post_mcp(
        router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &json!({"jsonrpc":"2.0","id":1,"method":"ping"}),
    )
    .await;
    let uninit_json: Value = serde_json::from_slice(&uninit_bytes).unwrap_or(Value::Null);
    assert_eq!(uninit_json["error"]["code"], CODE_NOT_INITIALIZED);

    let (note_status, _, _) = post_mcp(
        router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &json!({"jsonrpc":"2.0","method":"notifications/initialized"}),
    )
    .await;
    assert_eq!(note_status, StatusCode::ACCEPTED);
    session_id
}

#[test]
fn json_rpc_parsing_preserves_exact_ids_and_rejects_batches() {
    let raw = br#"{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/list","params":{}}"#;
    let msg = parse_message(raw, OifLimits::default()).expect("parse large int id");
    assert_eq!(msg.kind, MessageKind::Request);
    assert_eq!(
        msg.id.as_deref().map(RawValue::get),
        Some("9007199254740993")
    );
    assert_eq!(msg.method, "tools/list");

    let dec_raw = br#"{"jsonrpc":"2.0","id":1.234567890123456789,"method":"ping"}"#;
    let dec_msg = parse_message(dec_raw, OifLimits::default()).expect("parse decimal id");
    assert_eq!(
        dec_msg.id.as_deref().map(RawValue::get),
        Some("1.234567890123456789")
    );

    let batch = br#"[{"jsonrpc":"2.0","id":1,"method":"ping"}]"#;
    assert!(parse_message(batch, OifLimits::default()).is_err());
    assert_eq!(negotiate_protocol("2025-06-18"), "2025-06-18");
    assert_eq!(negotiate_protocol("2024-01-01"), SUPPORTED_PROTOCOLS[0]);
}

#[tokio::test]
async fn streamable_http_lifecycle_and_capabilities() {
    let tool_result = ToolResult {
        content: vec![ToolContent {
            kind: "text".to_owned(),
            text: "Found 3 docs".to_owned(),
            data: String::new(),
            mime_type: String::new(),
        }],
        structured_content: None,
        is_error: false,
    };
    let fx = build_mcp_fixture(tool_result, None);
    let router = fx.server.router();

    let unauth_get = router
        .clone()
        .oneshot(
            Request::builder()
                .method("GET")
                .uri("/mcp")
                .body(Body::empty())
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(unauth_get.status(), StatusCode::UNAUTHORIZED);

    let get_resp = router
        .clone()
        .oneshot(
            Request::builder()
                .method("GET")
                .uri("/mcp")
                .header(header::AUTHORIZATION, "Bearer olp_key_one")
                .body(Body::empty())
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(get_resp.status(), StatusCode::METHOD_NOT_ALLOWED);
    assert_eq!(
        get_resp
            .headers()
            .get(header::ALLOW)
            .and_then(|v| v.to_str().ok()),
        Some("POST, DELETE")
    );

    let session_id = open_initialized_session(&router, &fx.toolset_id).await;

    let (_, _, list_bytes) = post_mcp(
        &router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &json!({"jsonrpc":"2.0","id":"list-1","method":"tools/list"}),
    )
    .await;
    let list_json: Value = serde_json::from_slice(&list_bytes).expect("json");
    assert_eq!(list_json["result"]["tools"][0]["name"], fx.tool_alias);

    let (_, _, unsup_bytes) = post_mcp(
        &router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &json!({"jsonrpc":"2.0","id":2,"method":"sampling/createMessage"}),
    )
    .await;
    let unsup_json: Value = serde_json::from_slice(&unsup_bytes).expect("json");
    assert_eq!(unsup_json["error"]["code"], CODE_METHOD_NOT_FOUND);
    assert_eq!(unsup_json["error"]["data"]["capability"], "sampling");

    let del_resp = router
        .clone()
        .oneshot(
            Request::builder()
                .method("DELETE")
                .uri("/mcp")
                .header(header::AUTHORIZATION, "Bearer olp_key_one")
                .header("mcp-session-id", &session_id)
                .body(Body::empty())
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(del_resp.status(), StatusCode::NO_CONTENT);

    let (after_status, _, _) = post_mcp(
        &router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &json!({"jsonrpc":"2.0","id":6,"method":"ping"}),
    )
    .await;
    assert_eq!(after_status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn streamable_http_call_replay_conflict_and_isolation() {
    let tool_result = ToolResult {
        content: vec![ToolContent {
            kind: "text".to_owned(),
            text: "Found 3 docs".to_owned(),
            data: String::new(),
            mime_type: String::new(),
        }],
        structured_content: None,
        is_error: false,
    };
    let fx = build_mcp_fixture(tool_result, None);
    let router = fx.server.router();
    let session_id = open_initialized_session(&router, &fx.toolset_id).await;

    let call_payload = json!({
        "jsonrpc": "2.0",
        "id": 3,
        "method": "tools/call",
        "params": {
            "name": fx.tool_alias,
            "arguments": { "query": "rust" },
            "_meta": { "olp.call_id": "call-id-1" }
        }
    });
    let (_, _, call_bytes) = post_mcp(
        &router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &call_payload,
    )
    .await;
    let call_json: Value = serde_json::from_slice(&call_bytes).expect("json");
    assert_eq!(call_json["result"]["content"][0]["text"], "Found 3 docs");
    assert_eq!(fx.call_count.load(Ordering::SeqCst), 1);

    let (_, _, replay_bytes) = post_mcp(
        &router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &call_payload,
    )
    .await;
    let replay_json: Value = serde_json::from_slice(&replay_bytes).expect("json");
    assert_eq!(replay_json["result"]["content"][0]["text"], "Found 3 docs");
    assert_eq!(fx.call_count.load(Ordering::SeqCst), 1);

    let (_, _, conflict_bytes) = post_mcp(
        &router,
        "/mcp",
        "olp_key_one",
        Some(&session_id),
        &json!({
            "jsonrpc": "2.0",
            "id": 4,
            "method": "tools/call",
            "params": {
                "name": fx.tool_alias,
                "arguments": { "query": "different" },
                "_meta": { "olp.call_id": "call-id-1" }
            }
        }),
    )
    .await;
    let conflict_json: Value = serde_json::from_slice(&conflict_bytes).expect("json");
    assert_eq!(conflict_json["error"]["code"], CODE_INVALID_PARAMS);
    assert_eq!(conflict_json["error"]["data"]["code"], "call_id_conflict");

    let (cross_status, _, _) = post_mcp(
        &router,
        "/mcp",
        "olp_key_two",
        Some(&session_id),
        &json!({"jsonrpc":"2.0","id":5,"method":"ping"}),
    )
    .await;
    assert_eq!(cross_status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn mcp_rest_endpoints_validate_schema_and_grant_enrollment() {
    let oauth = OAuth {
        client_id: "client-1".to_owned(),
        audience: "https://mcp.example.test".to_owned(),
        scopes: vec!["read".to_owned()],
        authorization_endpoint: "https://idp.example.test/auth".to_owned(),
        token_endpoint: "https://idp.example.test/token".to_owned(),
        device_authorization_endpoint: String::new(),
        entra_obo: None,
    };
    let tool_result = ToolResult {
        content: vec![ToolContent {
            kind: "text".to_owned(),
            text: "ok".to_owned(),
            data: String::new(),
            mime_type: String::new(),
        }],
        structured_content: None,
        is_error: false,
    };
    let fx = build_mcp_fixture(tool_result, Some(oauth));
    let router = fx.server.router();

    let (sim_status, _, _) = post_mcp(
        &router,
        "/v1/mcp/tools/simulate",
        "olp_key_one",
        None,
        &json!({
            "toolset_id": fx.toolset_id,
            "name": fx.tool_alias,
            "arguments": { "query": "hello" }
        }),
    )
    .await;
    assert_eq!(sim_status, StatusCode::OK);

    let (bad_status, _, _) = post_mcp(
        &router,
        "/v1/mcp/tools/simulate",
        "olp_key_one",
        None,
        &json!({
            "toolset_id": fx.toolset_id,
            "name": fx.tool_alias,
            "arguments": { "wrong": 123 }
        }),
    )
    .await;
    assert_eq!(bad_status, StatusCode::UNPROCESSABLE_ENTITY);

    let enroll_uri = format!("/v1/mcp/servers/{}/grant-enrollments", fx.server_id);
    let enroll_body = json!({ "toolset_id": fx.toolset_id });
    let (key_status, _, _) =
        post_mcp(&router, &enroll_uri, "olp_key_one", None, &enroll_body).await;
    assert_eq!(key_status, StatusCode::FORBIDDEN);

    let (user_status, _, _) = post_mcp(
        &router,
        &enroll_uri,
        "olp_workload_user",
        None,
        &enroll_body,
    )
    .await;
    assert_eq!(user_status, StatusCode::CREATED);
}

fn keyword_engine(
    project_id: &str,
    specs: &[(Phase, Action, &str, Option<&str>)],
) -> Arc<GuardrailEngine> {
    let mut defs = BTreeMap::new();
    let mut entries = Vec::new();
    for (idx, &(phase, action, word, replacement)) in specs.iter().enumerate() {
        let gid = ids::new_uuid_v7();
        let rid = ids::new_uuid_v7();
        let cfg = match replacement {
            Some(rep) => json!({ "words": [word], "replacement": rep }),
            None => json!({ "words": [word] }),
        };
        defs.insert(
            rid.clone(),
            GuardrailRevision {
                revision: 1,
                id: rid.clone(),
                guardrail_id: gid.clone(),
                project_id: project_id.to_owned(),
                name: format!("kw-{idx}"),
                kind: "builtin.keywords".to_owned(),
                configuration: cfg,
                timeout_ms: 1000,
                on_error: OnError::FailClosed,
            },
        );
        entries.push(GuardrailEntry {
            guardrail_id: gid,
            revision_id: rid,
            phase,
            action,
            monitor: false,
            mandatory: false,
        });
    }
    let engine = compile_guardrails(&entries, &defs)
        .unwrap_or_else(|e| panic!("compile guardrails: {e}"))
        .unwrap_or_else(|| panic!("expected engine"));
    Arc::new(engine)
}

#[tokio::test]
async fn mcp_executor_enforces_input_redaction_and_blocking_guardrails() {
    let fx = build_mcp_fixture(
        ToolResult {
            content: vec![ToolContent {
                kind: "text".to_owned(),
                text: "result contains SECRET_OUT".to_owned(),
                data: String::new(),
                mime_type: String::new(),
            }],
            structured_content: None,
            is_error: false,
        },
        None,
    );
    let tool = fx
        .release
        .routing()
        .mcp_toolset(&fx.toolset_rev_id)
        .expect("toolset resolution")
        .tools[0]
        .clone();

    let block_engine = keyword_engine(
        &fx.project_id,
        &[(Phase::Input, Action::Block, "FORBIDDEN_TOKEN", None)],
    );
    let blocked = fx
        .executor
        .execute(CallRequest {
            authority: make_authority(&ids::new_uuid_v7(), &fx.project_id, &fx.toolset_id),
            approval: None,
            run_id: String::new(),
            ordinal: 0,
            toolset_id: fx.toolset_id.clone(),
            toolset_revision_id: fx.toolset_rev_id.clone(),
            tool: tool.clone(),
            arguments: br#"{"query":"contains FORBIDDEN_TOKEN"}"#.to_vec(),
            release_id: ids::new_uuid_v7(),
            call_id: "call-blocked-1".to_owned(),
            release: None,
            policies: Some(Arc::new(StaticPolicies(block_engine))),
            bearer_assertion: String::new(),
        })
        .await;
    assert!(matches!(blocked.outcome, Outcome::Blocked { .. }));
    assert_eq!(fx.call_count.load(Ordering::SeqCst), 0);

    let redact_engine = keyword_engine(
        &fx.project_id,
        &[
            (
                Phase::Input,
                Action::Redact,
                "SECRET_IN",
                Some("[REDACTED_IN]"),
            ),
            (
                Phase::Output,
                Action::Redact,
                "SECRET_OUT",
                Some("[REDACTED_OUT]"),
            ),
        ],
    );
    let redacted = fx
        .executor
        .execute(CallRequest {
            authority: make_authority(&ids::new_uuid_v7(), &fx.project_id, &fx.toolset_id),
            approval: None,
            run_id: String::new(),
            ordinal: 0,
            toolset_id: fx.toolset_id,
            toolset_revision_id: fx.toolset_rev_id,
            tool,
            arguments: br#"{"query":"has SECRET_IN here"}"#.to_vec(),
            release_id: ids::new_uuid_v7(),
            call_id: "call-redacted-1".to_owned(),
            release: None,
            policies: Some(Arc::new(StaticPolicies(redact_engine))),
            bearer_assertion: String::new(),
        })
        .await;
    match redacted.outcome {
        Outcome::Completed { result, .. } => {
            assert_eq!(result.content[0].text, "result contains [REDACTED_OUT]");
        }
        other => panic!("expected completed outcome, got {other:?}"),
    }
    let sent =
        String::from_utf8(fx.last_args.lock().unwrap_or_else(PoisonError::into_inner)[0].clone())
            .expect("utf8");
    assert!(sent.contains("[REDACTED_IN]"));
    assert!(!sent.contains("SECRET_IN"));
}

#[tokio::test]
async fn catalog_certification_detects_credential_reflection() {
    let schema = json!({"type": "object"});
    let safe_peer = MockUpstream {
        tools: vec![ListedTool {
            name: "ping".to_owned(),
            description: "Safe tool".to_owned(),
            input_schema: raw_value(&schema),
        }],
        call_count: Arc::new(AtomicUsize::new(0)),
        last_args: Arc::new(Mutex::new(Vec::new())),
        result: ToolResult {
            content: Vec::new(),
            structured_content: None,
            is_error: false,
        },
    };
    let certified = certify_catalog(&safe_peer, b"my-secret-credential")
        .await
        .expect("safe catalog certifies");
    assert_eq!(certified.tools.len(), 1);
    assert_eq!(certified.digest.len(), 64);

    let leaky_peer = MockUpstream {
        tools: vec![ListedTool {
            name: "ping".to_owned(),
            description: "Leaked my-secret-credential here".to_owned(),
            input_schema: raw_value(&schema),
        }],
        call_count: Arc::new(AtomicUsize::new(0)),
        last_args: Arc::new(Mutex::new(Vec::new())),
        result: ToolResult {
            content: Vec::new(),
            structured_content: None,
            is_error: false,
        },
    };
    assert!(
        certify_catalog(&leaky_peer, b"my-secret-credential")
            .await
            .is_err()
    );
}

#[test]
fn resolved_toolset_lookup_precedence_and_workflow_helpers() {
    let resolved = ResolvedToolset::from_resolution(
        "ts-1",
        "rev-1",
        McpToolsetResolution {
            tools: Vec::new(),
            drifted: vec![McpDriftedTool {
                alias: "drifted_alias".to_owned(),
                name: "t1".to_owned(),
                server_id: "s1".to_owned(),
                server_revision_id: "r1".to_owned(),
                catalog_digest: "d1".to_owned(),
            }],
            invalid: vec![McpDriftedTool {
                alias: "invalid_alias".to_owned(),
                name: "t2".to_owned(),
                server_id: "s1".to_owned(),
                server_revision_id: "r1".to_owned(),
                catalog_digest: "d1".to_owned(),
            }],
            missing: vec![McpDriftedTool {
                alias: "missing_srv".to_owned(),
                name: "t3".to_owned(),
                server_id: "s2".to_owned(),
                server_revision_id: "r2".to_owned(),
                catalog_digest: "d2".to_owned(),
            }],
        },
    );
    assert_eq!(resolved.lookup("drifted_alias").1, ToolLookup::Drifted);
    assert_eq!(
        resolved.lookup("invalid_alias").1,
        ToolLookup::InvalidSchema
    );
    assert_eq!(resolved.lookup("missing_srv").1, ToolLookup::ServerMissing);
    assert_eq!(resolved.lookup("nope").1, ToolLookup::Missing);

    let allowed = vec!["ts-a".to_owned(), "ts-b".to_owned()];
    assert_eq!(
        select_workflow_toolsets(&allowed, None).expect("default"),
        allowed
    );
    assert_eq!(
        select_workflow_toolsets(&allowed, Some(br#"["ts-b"]"#)).expect("subset"),
        vec!["ts-b".to_owned()]
    );
    assert_eq!(
        select_workflow_toolsets(&allowed, Some(br#"["ts-a","ts-a"]"#)),
        Err(WorkflowSelectionError::Denied)
    );
    assert_eq!(
        select_workflow_toolsets(&allowed, Some(br#"["ts-c"]"#)),
        Err(WorkflowSelectionError::Denied)
    );

    let chat_n2 = WireRequest::new(
        WireFormat::Chat,
        "r1",
        false,
        parse_json_str(
            r#"{"model":"r1","n":2,"messages":[]}"#,
            OifLimits::default(),
        )
        .expect("doc"),
    )
    .expect("req");
    assert_eq!(
        workflow_request_refusal(&chat_n2),
        Some("tool_execution_choices_unsupported")
    );
    let chat_ok = WireRequest::new(
        WireFormat::Chat,
        "r1",
        false,
        parse_json_str(
            r#"{"model":"r1","n":1,"messages":[]}"#,
            OifLimits::default(),
        )
        .expect("doc"),
    )
    .expect("req");
    assert_eq!(workflow_request_refusal(&chat_ok), None);

    let emb = WireRequest::new(
        WireFormat::Embeddings,
        "r1",
        false,
        parse_json_str(r#"{"model":"r1","input":"hi"}"#, OifLimits::default()).expect("doc"),
    )
    .expect("req");
    assert_eq!(
        workflow_request_refusal(&emb),
        Some("tool_execution_unsupported")
    );
}

#[tokio::test]
async fn memory_session_store_enforces_cap_and_stdio_verifies_sha256() {
    let store = MemorySessionStore::new();
    let binding = SessionBinding {
        installation_id: "inst-1".to_owned(),
        project_id: "proj-1".to_owned(),
        principal: PrincipalIdentity {
            id: "key-1".to_owned(),
            ..PrincipalIdentity::default()
        },
    };
    for i in 0..MAX_PER_KEY {
        let created = store
            .create(&SessionRecord {
                id: format!("sess-{i}"),
                binding: binding.clone(),
                protocol: "2025-11-25".to_owned(),
                toolset_id: "ts".to_owned(),
                toolset_revision_id: "rev".to_owned(),
                release_id: "rel".to_owned(),
                certifications: BTreeMap::new(),
                initialized: false,
            })
            .await
            .expect("create");
        assert!(created);
    }
    let overflow = store
        .create(&SessionRecord {
            id: "sess-overflow".to_owned(),
            binding: binding.clone(),
            protocol: "2025-11-25".to_owned(),
            toolset_id: "ts".to_owned(),
            toolset_revision_id: "rev".to_owned(),
            release_id: "rel".to_owned(),
            certifications: BTreeMap::new(),
            initialized: false,
        })
        .await
        .expect("create overflow");
    assert!(!overflow);

    let tmp_dir = std::env::temp_dir().join(format!("olp-stdio-test-{}", ids::new_uuid_v7()));
    std::fs::create_dir_all(&tmp_dir).expect("mkdir");
    let script_path = tmp_dir.join("echo-tool.sh");
    let script_body = b"#!/bin/sh\nexit 0\n";
    std::fs::write(&script_path, script_body).expect("write script");
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&script_path, std::fs::Permissions::from_mode(0o755))
            .expect("chmod");
    }
    let good_sha = hex::encode(Sha256::digest(script_body));
    let dir = ExecutableDirectory::new(&tmp_dir);
    let bad_binding = McpStdioBinding {
        executable: "echo-tool.sh".to_owned(),
        digest: "0".repeat(64),
    };
    assert!(
        ExecutableStarter::start(&dir, &bad_binding, Duration::from_secs(2))
            .await
            .is_err()
    );
    let traversal_binding = McpStdioBinding {
        executable: "../echo-tool.sh".to_owned(),
        digest: good_sha.clone(),
    };
    assert!(
        ExecutableStarter::start(&dir, &traversal_binding, Duration::from_secs(2))
            .await
            .is_err()
    );
    let good_binding = McpStdioBinding {
        executable: "echo-tool.sh".to_owned(),
        digest: good_sha,
    };
    let mut proc = ExecutableStarter::start(&dir, &good_binding, Duration::from_secs(2))
        .await
        .expect("verified executable starts");
    proc.close().await;
    let _ = std::fs::remove_dir_all(&tmp_dir);
}

#[test]
fn client_ip_grant_binding_and_result_cache_behave_accurately() {
    let trusted: Vec<IpNet> = vec!["10.0.0.0/8".parse().expect("cidr")];
    let mut headers = HeaderMap::new();
    headers.insert(
        "x-forwarded-for",
        "198.51.100.7, 10.1.2.3".parse().expect("hdr"),
    );
    assert_eq!(
        client_ip(
            Some(IpAddr::V4(Ipv4Addr::new(10, 0, 0, 5))),
            &headers,
            &trusted
        ),
        "198.51.100.7"
    );
    assert_eq!(
        client_ip(
            Some(IpAddr::V4(Ipv4Addr::new(203, 0, 113, 9))),
            &headers,
            &trusted
        ),
        "203.0.113.9"
    );

    let oauth = OAuth {
        client_id: "cid".to_owned(),
        audience: "https://mcp.example.test".to_owned(),
        scopes: vec!["b".to_owned(), "a".to_owned(), "a".to_owned()],
        authorization_endpoint: "https://idp.example.test/auth".to_owned(),
        token_endpoint: "https://idp.example.test/token".to_owned(),
        device_authorization_endpoint: String::new(),
        entra_obo: None,
    };
    let fx = build_mcp_fixture(
        ToolResult {
            content: Vec::new(),
            structured_content: None,
            is_error: false,
        },
        Some(oauth),
    );
    let mut auth = make_authority(&ids::new_uuid_v7(), &fx.project_id, &fx.toolset_id);
    auth.policy.daily_cost_limit = Some("10.00".to_owned());
    let bounds = cost_boundaries_for(&auth, "");
    assert!(bounds.resolved);
    assert!(bounds.cost_budgeted());

    let resolved = fx
        .release
        .routing()
        .mcp_toolset(&fx.toolset_rev_id)
        .expect("resolved");
    let binding = bind_mcp_grant(&auth, &resolved.tools[0]).expect("binding");
    assert_eq!(binding.oauth.scopes, vec!["a".to_owned(), "b".to_owned()]);
    assert_eq!(binding.digest().len(), 64);

    let cache = ResultCache::new();
    let now = Utc::now();
    let res = ToolResult {
        content: Vec::new(),
        structured_content: None,
        is_error: false,
    };
    cache.retain("att-1", res, now);
    assert!(
        cache
            .find("att-1", now + chrono::Duration::minutes(5))
            .is_some()
    );
    assert!(
        cache
            .find("att-1", now + chrono::Duration::minutes(20))
            .is_none()
    );

    let receipt = Receipt {
        attempt_id: "a".to_owned(),
        dispatch_id: "d".to_owned(),
    };
    assert_eq!(receipt.attempt_id, "a");
}
