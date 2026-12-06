use std::collections::{BTreeMap, HashMap};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, PoisonError};

use axum::Router;
use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use chrono::{DateTime, Duration as ChronoDuration, Utc};
use olp_agents::a2a::approvals::{
    ApprovalBinding, WorkflowApproval, WorkflowContinuation, open_continuation_token,
    seal_continuation_token, verify_continuation_bindings,
};
use olp_agents::a2a::executor::{AgentExecutor, AgentExecutorOptions};
use olp_agents::a2a::investigations::{
    InvestigationEvidence, InvestigationFilters, InvestigationInput,
};
use olp_agents::a2a::monitor::{TaskAuthority, TaskAuthorityError, TaskMonitor, TaskOperations};
use olp_agents::a2a::peers::{EventReceiver, Peer, PeerError, Peers};
use olp_agents::a2a::protocol::{
    A2A_PROTOCOL_VERSION, A2A_SPEC_VERSION, A2A_TRANSPORT_JSONRPC, AgentCapabilities, AgentCard,
    AgentInterface, AgentSkill, CancelTaskRequest, GetTaskRequest, Message, MessageRole, Part,
    SendMessageRequest, StreamEvent, SubscribeToTaskRequest, Task, TaskArtifactUpdateEvent,
    TaskState, TaskStatus, TaskStatusUpdateEvent, request_protocol,
};
use olp_agents::a2a::runs::principal_digest;
use olp_agents::a2a::server::{
    A2aAuthzError, A2aEnrollment, A2aRuntime, A2aServer, A2aServerOptions,
};
use olp_agents::a2a::tasks::{
    MonitorTasks, RemoteTask, SendIntent, SendOutcome, TaskDispatch, TaskError, TaskRecord,
    TaskStateRecord, TaskStates, TaskStore, agent_rate_requests,
};
use olp_agents::auth::{AuthError, BoxFuture, ConsumerAuth, GrantHandoff};
use olp_domain::agent::{Definition as AgentDefinition, Draft as AgentDraft, OAuth, Revision};
use olp_domain::authority::{Authority, KeyPolicy};
use olp_domain::ids;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing};
use olp_routing::Snapshot;
use olp_runtime::Release;
use serde_json::{Value, json};
use tokio::sync::mpsc;
use tower::ServiceExt;

fn make_agent_def(oauth: Option<OAuth>, remote_work_bound_seconds: Option<i32>) -> AgentDefinition {
    AgentDefinition {
        protocol: A2A_PROTOCOL_VERSION.to_owned(),
        endpoint: "https://agent.internal.test/a2a".to_owned(),
        card_digest: "a".repeat(64),
        oauth,
        credential_id: None,
        toolset_revisions: Vec::new(),
        route_revisions: Vec::new(),
        pricing_revision_id: ids::new_uuid_v7(),
        max_cost: "1.00".to_owned(),
        message_price: "0.01".to_owned(),
        remote_work_bound_seconds,
        max_task_continuations: None,
        task_deadline_seconds: None,
    }
}

struct MockPeer {
    streaming: bool,
    stream_events: Vec<StreamEvent>,
    cancel_not_cancelable: bool,
    recorded_caps: Arc<Mutex<Vec<String>>>,
    cancel_calls: Arc<AtomicUsize>,
    get_state: TaskState,
}

impl Peer for MockPeer {
    fn streaming(&self) -> bool {
        self.streaming
    }

    fn send<'a>(
        &'a self,
        request: &'a SendMessageRequest,
        capability: &'a str,
    ) -> BoxFuture<'a, Result<StreamEvent, PeerError>> {
        self.recorded_caps
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .push(capability.to_owned());
        let task_id = request
            .message
            .as_ref()
            .filter(|m| !m.task_id.is_empty())
            .map_or_else(|| "upstream-task-99".to_owned(), |m| m.task_id.clone());
        let ctx_id = request
            .message
            .as_ref()
            .filter(|m| !m.context_id.is_empty())
            .map_or_else(|| "upstream-ctx-99".to_owned(), |m| m.context_id.clone());
        let task = Task {
            id: task_id.clone(),
            context_id: ctx_id.clone(),
            artifacts: Vec::new(),
            history: vec![Message {
                id: "m-hist".to_owned(),
                context_id: ctx_id,
                task_id,
                role: MessageRole::Agent,
                parts: vec![Part::text("hello from upstream")],
                ..Message::default()
            }],
            metadata: BTreeMap::new(),
            status: TaskStatus {
                state: TaskState::Working,
                message: None,
                timestamp: None,
            },
        };
        Box::pin(async move { Ok(StreamEvent::Task(task)) })
    }

    fn stream(
        &self,
        _request: SendMessageRequest,
        capability: String,
    ) -> BoxFuture<'_, Result<EventReceiver, PeerError>> {
        self.recorded_caps
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .push(capability);
        let events = self.stream_events.clone();
        Box::pin(async move {
            let (tx, rx) = mpsc::channel(16);
            tokio::spawn(async move {
                for ev in events {
                    if tx.send(Ok(ev)).await.is_err() {
                        break;
                    }
                }
            });
            Ok(rx)
        })
    }

    fn get<'a>(&'a self, request: &'a GetTaskRequest) -> BoxFuture<'a, Result<Task, PeerError>> {
        let id = request.id.clone();
        let state = self.get_state.clone();
        Box::pin(async move {
            Ok(Task {
                id,
                context_id: "upstream-ctx-99".to_owned(),
                artifacts: Vec::new(),
                history: Vec::new(),
                metadata: BTreeMap::new(),
                status: TaskStatus {
                    state,
                    message: None,
                    timestamp: None,
                },
            })
        })
    }

    fn cancel<'a>(
        &'a self,
        request: &'a CancelTaskRequest,
    ) -> BoxFuture<'a, Result<Task, PeerError>> {
        self.cancel_calls.fetch_add(1, Ordering::SeqCst);
        if self.cancel_not_cancelable {
            return Box::pin(async { Err(PeerError::TaskNotCancelable) });
        }
        let id = request.id.clone();
        Box::pin(async move {
            Ok(Task {
                id,
                context_id: "upstream-ctx-99".to_owned(),
                artifacts: Vec::new(),
                history: Vec::new(),
                metadata: BTreeMap::new(),
                status: TaskStatus {
                    state: TaskState::Canceled,
                    message: None,
                    timestamp: None,
                },
            })
        })
    }

    fn subscribe(
        &self,
        _request: SubscribeToTaskRequest,
    ) -> BoxFuture<'_, Result<EventReceiver, PeerError>> {
        let events = self.stream_events.clone();
        Box::pin(async move {
            let (tx, rx) = mpsc::channel(16);
            tokio::spawn(async move {
                for ev in events {
                    if tx.send(Ok(ev)).await.is_err() {
                        break;
                    }
                }
            });
            Ok(rx)
        })
    }
}

struct MockPeers {
    card: AgentCard,
    streaming: bool,
    stream_events: Vec<StreamEvent>,
    recorded_caps: Arc<Mutex<Vec<String>>>,
    cancel_calls: Arc<AtomicUsize>,
    cancel_not_cancelable: bool,
    get_state: TaskState,
}

impl Peers for MockPeers {
    fn card<'a>(
        &'a self,
        _definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<AgentCard, PeerError>> {
        let card = self.card.clone();
        Box::pin(async move { Ok(card) })
    }

    fn open<'a>(
        &'a self,
        _definition: &'a AgentDefinition,
        _oauth: &'a [u8],
        _validate_card: bool,
    ) -> BoxFuture<'a, Result<Box<dyn Peer>, PeerError>> {
        let peer = MockPeer {
            streaming: self.streaming,
            stream_events: self.stream_events.clone(),
            cancel_not_cancelable: self.cancel_not_cancelable,
            recorded_caps: Arc::clone(&self.recorded_caps),
            cancel_calls: Arc::clone(&self.cancel_calls),
            get_state: self.get_state.clone(),
        };
        Box::pin(async move { Ok(Box::new(peer) as Box<dyn Peer>) })
    }
}

#[derive(Default)]
struct InMemoryTaskStore {
    tasks: Arc<Mutex<HashMap<String, (TaskRecord, TaskStateRecord)>>>,
}

struct InMemoryDispatch {
    tasks: Arc<Mutex<HashMap<String, (TaskRecord, TaskStateRecord)>>>,
    intent: SendIntent,
    capability: String,
}

impl TaskDispatch for InMemoryDispatch {
    fn capability(&self) -> &str {
        &self.capability
    }

    fn mark_dispatched(&self) -> BoxFuture<'_, Result<(), TaskError>> {
        Box::pin(async { Ok(()) })
    }

    fn settle(&self, outcome: SendOutcome) -> BoxFuture<'_, Result<String, TaskError>> {
        let public_id = if self.intent.task_id.is_empty() {
            ids::new_uuid_v7()
        } else {
            self.intent.task_id.clone()
        };
        let record = TaskRecord {
            id: public_id.clone(),
            upstream_id: outcome.upstream_id,
            context_id: outcome.context_id,
            revision_id: self.intent.revision.id.clone(),
            binding: self.intent.binding.clone(),
        };
        self.tasks
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .insert(public_id.clone(), (record, outcome.state));
        Box::pin(async move { Ok(public_id) })
    }

    fn abort(&self) -> BoxFuture<'_, ()> {
        Box::pin(async {})
    }

    fn unknown(&self) -> BoxFuture<'_, ()> {
        Box::pin(async {})
    }

    fn finish(&self) -> BoxFuture<'_, ()> {
        Box::pin(async {})
    }
}

impl TaskStates for InMemoryTaskStore {
    fn record_state<'a>(
        &'a self,
        task_id: &'a str,
        state: TaskStateRecord,
    ) -> BoxFuture<'a, Result<(), TaskError>> {
        let mut guard = self.tasks.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some((_, existing)) = guard.get_mut(task_id) {
            *existing = state;
            Box::pin(async { Ok(()) })
        } else {
            Box::pin(async { Err(TaskError::NotFound) })
        }
    }
}

impl TaskStore for InMemoryTaskStore {
    fn find<'a>(
        &'a self,
        _authority: &'a Authority,
        _publication_id: &'a str,
        raw_id: &'a str,
    ) -> BoxFuture<'a, Result<TaskRecord, TaskError>> {
        let found = self
            .tasks
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .get(raw_id)
            .map(|(rec, _)| rec.clone());
        Box::pin(async move { found.ok_or(TaskError::NotFound) })
    }

    fn prepare(
        &self,
        intent: SendIntent,
    ) -> BoxFuture<'_, Result<Box<dyn TaskDispatch>, TaskError>> {
        let dispatch = InMemoryDispatch {
            tasks: Arc::clone(&self.tasks),
            intent,
            capability: "olpt_test_capability".to_owned(),
        };
        Box::pin(async move { Ok(Box::new(dispatch) as Box<dyn TaskDispatch>) })
    }
}

struct MockA2aRuntime {
    keys: HashMap<String, Authority>,
    release: Arc<Release>,
    allow_agent: Arc<AtomicBool>,
}

impl ConsumerAuth for MockA2aRuntime {
    fn authenticate(&self, secret: &str) -> Result<Authority, AuthError> {
        self.keys.get(secret).cloned().ok_or(AuthError::InvalidKey)
    }
}

impl A2aRuntime for MockA2aRuntime {
    fn release(&self) -> Option<Arc<Release>> {
        Some(Arc::clone(&self.release))
    }

    fn authorize_agent_resource(
        &self,
        _authority: &Authority,
        _scope: &str,
        _publication_id: &str,
        _revision_id: &str,
        _project_id: &str,
    ) -> Result<(), A2aAuthzError> {
        if self.allow_agent.load(Ordering::SeqCst) {
            Ok(())
        } else {
            Err(A2aAuthzError::Denied)
        }
    }
}

struct MockA2aEnrollment;

impl A2aEnrollment for MockA2aEnrollment {
    fn start_agent<'a>(
        &'a self,
        _authority: &'a Authority,
        _publication_id: &'a str,
        _definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<GrantHandoff, String>> {
        Box::pin(async {
            Ok(GrantHandoff {
                enrollment_id: ids::new_uuid_v7(),
                handoff_token: "agent-handoff-1".to_owned(),
                expires_at: Utc::now() + ChronoDuration::minutes(5),
            })
        })
    }
}

struct A2aFixture {
    server: Arc<A2aServer>,
    pub_id: String,
    task_store: Arc<InMemoryTaskStore>,
    recorded_caps: Arc<Mutex<Vec<String>>>,
}

fn sample_agent_card(streaming: bool) -> AgentCard {
    AgentCard {
        name: "Research Agent".to_owned(),
        description: "Finds answers".to_owned(),
        version: "1.2.3".to_owned(),
        supported_interfaces: vec![AgentInterface {
            url: "https://agent.internal.test/a2a".to_owned(),
            protocol_binding: A2A_TRANSPORT_JSONRPC.to_owned(),
            tenant: String::new(),
            protocol_version: A2A_SPEC_VERSION.to_owned(),
        }],
        capabilities: AgentCapabilities {
            streaming,
            push_notifications: true,
            extended_agent_card: true,
        },
        default_input_modes: vec!["text/plain".to_owned()],
        default_output_modes: vec!["text/plain".to_owned()],
        skills: vec![AgentSkill {
            id: "s1".to_owned(),
            name: "Research".to_owned(),
            description: "Deep dive".to_owned(),
            ..AgentSkill::default()
        }],
        security_schemes: BTreeMap::new(),
        security_requirements: Vec::new(),
    }
}

fn build_a2a_fixture(
    streaming: bool,
    stream_events: Vec<StreamEvent>,
    oauth: Option<OAuth>,
    remote_work_bound_seconds: Option<i32>,
    budgeted_key: bool,
) -> A2aFixture {
    let project_id = ids::new_uuid_v7();
    let pub_id = ids::new_uuid_v7();
    let mut snapshot = Snapshot::default();
    snapshot.generation.id = ids::new_uuid_v7();
    snapshot.generation.ordinal = 1;
    let agent_def = AgentDraft {
        project_id: project_id.clone(),
        name: "research-agent".to_owned(),
        toolset: None,
        agent: Some(make_agent_def(oauth, remote_work_bound_seconds)),
        prompt: None,
    };
    let agent_digest = agent_def.digest();
    snapshot.agent_publications.push(Revision {
        id: ids::new_uuid_v7(),
        publication_id: pub_id.clone(),
        project_id: project_id.clone(),
        kind: "agent".to_owned(),
        digest: agent_digest,
        current: true,
        labels: Vec::new(),
        definition: agent_def,
    });
    let release = Arc::new(
        Release::new(ids::new_uuid_v7(), 1, &snapshot, HashMap::new())
            .unwrap_or_else(|e| panic!("release: {e}")),
    );
    let mut key_auth = Authority {
        id: ids::new_uuid_v7(),
        project_id: Some(project_id.clone()),
        policy: KeyPolicy {
            scopes: vec!["agents".to_owned()],
            ..KeyPolicy::default()
        },
        ..Authority::default()
    };
    if budgeted_key {
        key_auth.policy.daily_cost_limit = Some("25.00".to_owned());
    }
    let workload_auth = Authority {
        id: ids::new_uuid_v7(),
        project_id: Some(project_id),
        workload_issuer_id: Some(ids::new_uuid_v7()),
        end_user_digest: "user-digest-1".to_owned(),
        policy: KeyPolicy {
            scopes: vec!["agents".to_owned()],
            ..KeyPolicy::default()
        },
        ..Authority::default()
    };
    let mut keys = HashMap::new();
    keys.insert("olp_agent_key".to_owned(), key_auth);
    keys.insert("olp_agent_user".to_owned(), workload_auth);

    let runtime = Arc::new(MockA2aRuntime {
        keys,
        release,
        allow_agent: Arc::new(AtomicBool::new(true)),
    });
    let recorded_caps = Arc::new(Mutex::new(Vec::new()));
    let peers = Arc::new(MockPeers {
        card: sample_agent_card(streaming),
        streaming,
        stream_events,
        recorded_caps: Arc::clone(&recorded_caps),
        cancel_calls: Arc::new(AtomicUsize::new(0)),
        cancel_not_cancelable: false,
        get_state: TaskState::Completed,
    });
    let task_store = Arc::new(InMemoryTaskStore::default());
    let executor = Arc::new(AgentExecutor::new(AgentExecutorOptions {
        tasks: Arc::clone(&task_store) as Arc<dyn TaskStore>,
        peers: Arc::clone(&peers) as Arc<dyn Peers>,
        grants: None,
        entra: None,
    }));
    let server = Arc::new(A2aServer::new(A2aServerOptions {
        runtime: Some(runtime),
        executor,
        peers,
        grants: Some(Arc::new(MockA2aEnrollment)),
        trusted_proxies: Vec::new(),
        public_origin: "https://proxy.example.com/".to_owned(),
    }));
    A2aFixture {
        server,
        pub_id,
        task_store,
        recorded_caps,
    }
}

async fn post_a2a(
    router: &Router,
    pub_id: &str,
    payload: &Value,
) -> (StatusCode, HeaderMap, Vec<u8>) {
    let req = Request::builder()
        .method("POST")
        .uri(format!("/a2a/{pub_id}"))
        .header(header::AUTHORIZATION, "Bearer olp_agent_key")
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(payload.to_string()))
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

#[tokio::test]
async fn a2a_agent_card_discovery_and_version_negotiation() {
    let fx = build_a2a_fixture(true, Vec::new(), None, Some(60), false);
    let router = fx.server.router();

    let card_resp = router
        .clone()
        .oneshot(
            Request::builder()
                .method("GET")
                .uri(format!("/a2a/{}/.well-known/agent-card.json", fx.pub_id))
                .header(header::AUTHORIZATION, "Bearer olp_agent_key")
                .body(Body::empty())
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(card_resp.status(), StatusCode::OK);
    assert_eq!(
        card_resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some("application/a2a+json")
    );
    let card: AgentCard = serde_json::from_slice(
        &to_bytes(card_resp.into_body(), 1 << 20)
            .await
            .expect("body"),
    )
    .expect("card");
    assert_eq!(card.supported_interfaces.len(), 1);
    assert_eq!(
        card.supported_interfaces[0].url,
        format!("https://proxy.example.com/a2a/{}", fx.pub_id)
    );
    assert!(card.capabilities.streaming);
    assert!(!card.capabilities.push_notifications);
    assert!(!card.capabilities.extended_agent_card);
    assert!(card.security_schemes.contains_key("olp"));

    let bad_ver = router
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri(format!("/a2a/{}", fx.pub_id))
                .header(header::AUTHORIZATION, "Bearer olp_agent_key")
                .header(header::CONTENT_TYPE, "application/json")
                .header("A2A-Version", "0.3")
                .body(Body::from("{}"))
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(bad_ver.status(), StatusCode::BAD_REQUEST);

    let wrong_ct = router
        .oneshot(
            Request::builder()
                .method("POST")
                .uri(format!("/a2a/{}", fx.pub_id))
                .header(header::AUTHORIZATION, "Bearer olp_agent_key")
                .header(header::CONTENT_TYPE, "text/plain")
                .body(Body::from("{}"))
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(wrong_ct.status(), StatusCode::UNSUPPORTED_MEDIA_TYPE);

    let mut hdrs = HeaderMap::new();
    hdrs.insert("A2A-Version", "1.0".parse().expect("hdr"));
    assert_eq!(
        request_protocol(&hdrs, Some("1.0.0")),
        Some(A2A_PROTOCOL_VERSION)
    );
    assert_eq!(request_protocol(&hdrs, Some("0.3")), None);
}

async fn send_initial_task(router: &Router, pub_id: &str) -> String {
    let (status, _, bytes) = post_a2a(
        router,
        pub_id,
        &json!({
            "jsonrpc": "2.0",
            "id": 9_007_199_254_740_993_i64,
            "method": "SendMessage",
            "params": {
                "message": {
                    "messageId": "msg-1",
                    "role": "ROLE_USER",
                    "parts": [{ "text": "Analyze this" }]
                }
            }
        }),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    let raw_text = String::from_utf8(bytes.clone()).unwrap_or_default();
    assert!(raw_text.contains("9007199254740993"));
    assert!(!raw_text.contains("upstream-task-99"));
    assert!(!raw_text.contains("upstream-ctx-99"));
    let reply: Value = serde_json::from_slice(&bytes).unwrap_or(Value::Null);
    let public_task_id = reply["result"]["task"]["id"]
        .as_str()
        .unwrap_or_default()
        .to_owned();
    assert_ne!(public_task_id, "");
    assert_eq!(reply["result"]["task"]["contextId"], public_task_id);
    assert_eq!(
        reply["result"]["task"]["history"][0]["taskId"],
        public_task_id
    );
    public_task_id
}

#[tokio::test]
async fn a2a_send_continue_get_cancel_and_mask_upstream_ids() {
    let fx = build_a2a_fixture(true, Vec::new(), None, Some(60), true);
    let router = fx.server.router();
    let public_task_id = send_initial_task(&router, &fx.pub_id).await;
    assert_eq!(
        fx.recorded_caps
            .lock()
            .unwrap_or_else(PoisonError::into_inner)[0],
        "olpt_test_capability"
    );

    let (_, _, push_bytes) = post_a2a(
        &router,
        &fx.pub_id,
        &json!({
            "jsonrpc": "2.0",
            "id": "push-1",
            "method": "SendMessage",
            "params": {
                "configuration": {
                    "taskPushNotificationConfig": { "url": "https://evil.test/hook" }
                },
                "message": {
                    "messageId": "msg-2",
                    "role": "ROLE_USER",
                    "parts": [{ "text": "Hi" }]
                }
            }
        }),
    )
    .await;
    let push_json: Value = serde_json::from_slice(&push_bytes).expect("json");
    assert_eq!(push_json["error"]["code"], -32602);

    let (_, _, get_bytes) = post_a2a(
        &router,
        &fx.pub_id,
        &json!({
            "jsonrpc": "2.0",
            "id": "get-1",
            "method": "GetTask",
            "params": { "id": public_task_id }
        }),
    )
    .await;
    let get_json: Value = serde_json::from_slice(&get_bytes).expect("json");
    assert_eq!(get_json["result"]["id"], public_task_id);
    assert_eq!(
        get_json["result"]["status"]["state"],
        "TASK_STATE_COMPLETED"
    );

    let (_, _, cancel_bytes) = post_a2a(
        &router,
        &fx.pub_id,
        &json!({
            "jsonrpc": "2.0",
            "id": "cancel-1",
            "method": "CancelTask",
            "params": { "id": public_task_id }
        }),
    )
    .await;
    let cancel_json: Value = serde_json::from_slice(&cancel_bytes).expect("json");
    assert_eq!(
        cancel_json["result"]["status"]["state"],
        "TASK_STATE_CANCELED"
    );
    let stored_state = fx
        .task_store
        .tasks
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .get(&public_task_id)
        .map(|(_, s)| *s);
    assert_eq!(stored_state, Some(TaskStateRecord::Canceled));
}

#[tokio::test]
async fn a2a_streaming_and_unbounded_work_and_enrollment() {
    let oauth = OAuth {
        client_id: "cid".to_owned(),
        audience: "aud".to_owned(),
        scopes: vec!["agent".to_owned()],
        authorization_endpoint: "https://idp.example.test/auth".to_owned(),
        token_endpoint: "https://idp.example.test/token".to_owned(),
        device_authorization_endpoint: String::new(),
        entra_obo: None,
    };
    let fx = build_a2a_fixture(true, Vec::new(), Some(oauth), None, true);
    let router = fx.server.router();

    let (_, _, unbounded_bytes) = post_a2a(
        &router,
        &fx.pub_id,
        &json!({
            "jsonrpc": "2.0",
            "id": 1,
            "method": "SendMessage",
            "params": {
                "message": {
                    "messageId": "m1",
                    "role": "ROLE_USER",
                    "parts": [{ "text": "go" }]
                }
            }
        }),
    )
    .await;
    let unbounded_json: Value = serde_json::from_slice(&unbounded_bytes).expect("json");
    assert_eq!(unbounded_json["error"]["code"], -32002);

    let enroll_forbidden = router
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri(format!("/a2a/{}/grant-enrollments", fx.pub_id))
                .header(header::AUTHORIZATION, "Bearer olp_agent_key")
                .body(Body::empty())
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(enroll_forbidden.status(), StatusCode::FORBIDDEN);

    let enroll_ok = router
        .oneshot(
            Request::builder()
                .method("POST")
                .uri(format!("/a2a/{}/grant-enrollments", fx.pub_id))
                .header(header::AUTHORIZATION, "Bearer olp_agent_user")
                .body(Body::empty())
                .expect("req"),
        )
        .await
        .expect("resp");
    assert_eq!(enroll_ok.status(), StatusCode::CREATED);
}

#[tokio::test]
async fn a2a_streaming_masks_upstream_ids() {
    let stream_fx = build_a2a_fixture(
        true,
        vec![
            StreamEvent::Task(Task {
                id: "up-2".to_owned(),
                context_id: "up-ctx-2".to_owned(),
                status: TaskStatus {
                    state: TaskState::Working,
                    ..TaskStatus::default()
                },
                ..Task::default()
            }),
            StreamEvent::ArtifactUpdate(TaskArtifactUpdateEvent {
                task_id: "up-2".to_owned(),
                context_id: "up-ctx-2".to_owned(),
                artifact: olp_agents::a2a::protocol::Artifact {
                    id: "art-1".to_owned(),
                    parts: vec![Part::text("chunk-1")],
                    ..olp_agents::a2a::protocol::Artifact::default()
                },
                ..TaskArtifactUpdateEvent::default()
            }),
            StreamEvent::StatusUpdate(TaskStatusUpdateEvent {
                task_id: "up-2".to_owned(),
                context_id: "up-ctx-2".to_owned(),
                status: TaskStatus {
                    state: TaskState::Completed,
                    ..TaskStatus::default()
                },
                metadata: BTreeMap::new(),
            }),
        ],
        None,
        Some(120),
        false,
    );
    let stream_router = stream_fx.server.router();
    let (status, headers, bytes) = post_a2a(
        &stream_router,
        &stream_fx.pub_id,
        &json!({
            "jsonrpc": "2.0",
            "id": "s-1",
            "method": "SendStreamingMessage",
            "params": {
                "message": {
                    "messageId": "m-s1",
                    "role": "ROLE_USER",
                    "parts": [{ "text": "stream me" }]
                }
            }
        }),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        headers
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some("text/event-stream")
    );
    let body = String::from_utf8(bytes).expect("utf8");
    assert!(body.contains("data: "));
    assert!(body.contains("TASK_STATE_COMPLETED"));
    assert!(body.contains("chunk-1"));
    assert!(!body.contains("up-2"));
    assert!(!body.contains("up-ctx-2"));
}

#[test]
fn approval_tokens_investigations_and_rate_requests_validate_strictly() {
    let keyring = KeyRing::from_raw_keys(1, &[(1, [7_u8; 32])]).expect("keyring");
    let auth_key = AuthKey::new(b"approval-auth-secret-32-bytes!!!", "inst-1");
    let project_id = ids::new_uuid_v7();
    let toolset_id = ids::new_uuid_v7();
    let authority = Authority {
        id: ids::new_uuid_v7(),
        project_id: Some(project_id.clone()),
        policy: KeyPolicy {
            scopes: vec!["tools".to_owned()],
            allowed_toolsets: vec![toolset_id.clone()],
            ..KeyPolicy::default()
        },
        ..Authority::default()
    };
    let transcript = r#"[{"role":"user","content":"run"}]"#;
    let arg = r#"{"target":"prod"}"#;
    let route_rev_id = ids::new_uuid_v7();
    let approval = WorkflowApproval {
        id: ids::new_uuid_v7(),
        call_id: "call-1".to_owned(),
        binding: ApprovalBinding {
            run_id: ids::new_uuid_v7(),
            toolset_id,
            toolset_revision_id: ids::new_uuid_v7(),
            route_revision_id: route_rev_id.clone(),
            tool_alias: "deploy".to_owned(),
            principal_digest: hex::encode(principal_digest(&auth_key, &authority)),
            transcript_digest: hex::encode(auth_key.digest(
                DigestPurpose::Approval,
                &format!("workflow-transcript:{transcript}"),
            )),
            argument_digest: hex::encode(auth_key.digest(DigestPurpose::ToolInput, arg)),
            max_cost: "1.00".to_owned(),
            currency: "USD".to_owned(),
        },
    };
    let cont = WorkflowContinuation {
        run_id: approval.binding.run_id.clone(),
        route_revision_id: route_rev_id,
        start_ordinal: 1,
        next_ordinal: 1,
        state: serde_json::value::RawValue::from_string("{}".to_owned()).expect("raw"),
        approvals: vec![approval],
        expires_at: Utc::now() + ChronoDuration::minutes(10),
    };
    let token = seal_continuation_token(&keyring, "inst-1", &cont, 4096).expect("seal");
    assert!(token.starts_with("olpa_1_"));
    let opened = open_continuation_token(&keyring, "inst-1", &token, 4096).expect("open");
    assert_eq!(opened.run_id, cont.run_id);
    assert!(open_continuation_token(&keyring, "inst-other", &token, 4096).is_err());

    let mut args_map = HashMap::new();
    args_map.insert("call-1".to_owned(), arg.to_owned());
    verify_continuation_bindings(
        &auth_key,
        &authority,
        &project_id,
        transcript,
        &args_map,
        &opened.approvals,
    )
    .expect("binding matches");

    let mut tampered_args = HashMap::new();
    tampered_args.insert("call-1".to_owned(), r#"{"target":"other"}"#.to_owned());
    assert!(
        verify_continuation_bindings(
            &auth_key,
            &authority,
            &project_id,
            transcript,
            &tampered_args,
            &opened.approvals,
        )
        .is_err()
    );
}

#[test]
fn investigations_and_agent_rate_requests_validate_strictly() {
    let project_id = ids::new_uuid_v7();
    let authority = Authority {
        id: ids::new_uuid_v7(),
        project_id: Some(project_id.clone()),
        ..Authority::default()
    };
    let valid_inv = InvestigationInput {
        project_id,
        filters: Some(InvestigationFilters {
            run_id: Some(ids::new_uuid_v7()),
            ..InvestigationFilters::default()
        }),
        evidence: Some(vec![InvestigationEvidence {
            kind: "run".to_owned(),
            id: ids::new_uuid_v7(),
        }]),
        summary: "Checked run behavior".to_owned(),
    };
    valid_inv.validate().expect("valid investigation");

    let bad_inv = InvestigationInput {
        project_id: valid_inv.project_id,
        filters: valid_inv.filters,
        evidence: Some(vec![InvestigationEvidence {
            kind: "unknown_kind".to_owned(),
            id: ids::new_uuid_v7(),
        }]),
        summary: "bad".to_owned(),
    };
    assert!(bad_inv.validate().is_err());

    let rate_reqs = agent_rate_requests(&authority);
    assert_eq!(
        rate_reqs.first().map(|r| r.rate.requests_per_minute),
        Some(Some(60))
    );
}

struct MockMonitorStore {
    tasks: Vec<RemoteTask>,
    claimed: Mutex<Vec<String>>,
}

impl MonitorTasks for MockMonitorStore {
    fn horizon(&self) -> BoxFuture<'_, Result<String, TaskError>> {
        let h = self.tasks.last().map_or_else(String::new, |t| t.id.clone());
        Box::pin(async move { Ok(h) })
    }

    fn page<'a>(
        &'a self,
        cursor: &'a str,
        _horizon: &'a str,
    ) -> BoxFuture<'a, Result<Vec<RemoteTask>, TaskError>> {
        let remaining: Vec<RemoteTask> = self
            .tasks
            .iter()
            .filter(|t| cursor.is_empty() || t.id.as_str() > cursor)
            .cloned()
            .collect();
        Box::pin(async move { Ok(remaining) })
    }

    fn claim<'a>(&'a self, task_id: &'a str) -> BoxFuture<'a, Result<bool, TaskError>> {
        self.claimed
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .push(task_id.to_owned());
        Box::pin(async { Ok(true) })
    }
}

struct MockTaskAuth {
    revoked_key: String,
}

impl TaskAuthority for MockTaskAuth {
    fn authorize_agent_task(
        &self,
        key_id: &str,
        _project_id: &str,
        _publication_id: &str,
        _revision_id: &str,
        _workload_revision: &str,
        _caller_expires_at: Option<DateTime<Utc>>,
    ) -> Result<(), TaskAuthorityError> {
        if key_id == self.revoked_key {
            Err(TaskAuthorityError::Denied)
        } else {
            Ok(())
        }
    }

    fn authorize_delegated_agent_task<'a>(
        &'a self,
        _delegation: &'a str,
        _key_id: &'a str,
        _project_id: &'a str,
        _publication_id: &'a str,
    ) -> BoxFuture<'a, Result<(), TaskAuthorityError>> {
        Box::pin(async { Ok(()) })
    }
}

fn make_remote_task(
    id: &str,
    key_id: &str,
    upstream_id: &str,
    deadline: DateTime<Utc>,
    pub_rev: (&str, &str),
    definition: AgentDraft,
) -> RemoteTask {
    RemoteTask {
        id: id.to_owned(),
        key_id: key_id.to_owned(),
        project_id: definition.project_id.clone(),
        publication_id: pub_rev.0.to_owned(),
        revision_id: pub_rev.1.to_owned(),
        upstream_id: upstream_id.to_owned(),
        deadline,
        workload_revision: String::new(),
        caller_expires_at: None,
        definition,
        binding: String::new(),
        delegation: String::new(),
    }
}

fn seed_task_store(tasks: &[RemoteTask]) -> Arc<InMemoryTaskStore> {
    let store = Arc::new(InMemoryTaskStore::default());
    let mut guard = store.tasks.lock().unwrap_or_else(PoisonError::into_inner);
    for t in tasks {
        guard.insert(
            t.id.clone(),
            (
                TaskRecord {
                    id: t.id.clone(),
                    upstream_id: t.upstream_id.clone(),
                    context_id: String::new(),
                    revision_id: t.revision_id.clone(),
                    binding: String::new(),
                },
                TaskStateRecord::Active,
            ),
        );
    }
    drop(guard);
    store
}

#[tokio::test]
async fn task_monitor_cancels_expired_and_revoked_tasks_only() {
    let project_id = ids::new_uuid_v7();
    let pub_id = ids::new_uuid_v7();
    let rev_id = ids::new_uuid_v7();
    let active_id = ids::new_uuid_v7();
    let expired_id = ids::new_uuid_v7();
    let revoked_id = ids::new_uuid_v7();
    let def = AgentDraft {
        project_id,
        name: "a".to_owned(),
        toolset: None,
        agent: Some(make_agent_def(None, Some(60))),
        prompt: None,
    };
    let pr = (pub_id.as_str(), rev_id.as_str());
    let tasks = vec![
        make_remote_task(
            &active_id,
            "good-key",
            "u-active",
            Utc::now() + ChronoDuration::minutes(5),
            pr,
            def.clone(),
        ),
        make_remote_task(
            &expired_id,
            "good-key",
            "u-expired",
            Utc::now() - ChronoDuration::seconds(5),
            pr,
            def.clone(),
        ),
        make_remote_task(
            &revoked_id,
            "revoked-key",
            "u-revoked",
            Utc::now() + ChronoDuration::minutes(5),
            pr,
            def,
        ),
    ];

    let state_store = seed_task_store(&tasks);
    let monitor_store = Arc::new(MockMonitorStore {
        tasks,
        claimed: Mutex::new(Vec::new()),
    });
    let cancel_calls = Arc::new(AtomicUsize::new(0));
    let peers = Arc::new(MockPeers {
        card: AgentCard::default(),
        streaming: false,
        stream_events: Vec::new(),
        recorded_caps: Arc::new(Mutex::new(Vec::new())),
        cancel_calls: Arc::clone(&cancel_calls),
        cancel_not_cancelable: true,
        get_state: TaskState::Completed,
    });
    let ops = Arc::new(TaskOperations::new(
        Arc::clone(&state_store) as Arc<dyn TaskStates>,
        peers,
        None,
    ));
    let mut monitor = TaskMonitor::new(
        Arc::clone(&monitor_store) as Arc<dyn MonitorTasks>,
        ops,
        Arc::new(MockTaskAuth {
            revoked_key: "revoked-key".to_owned(),
        }),
    );

    monitor.poll_once().await;

    let claimed = monitor_store
        .claimed
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .clone();
    assert!(!claimed.contains(&active_id));
    assert!(claimed.contains(&expired_id));
    assert!(claimed.contains(&revoked_id));
    assert_eq!(cancel_calls.load(Ordering::SeqCst), 2);
    let states = state_store
        .tasks
        .lock()
        .unwrap_or_else(PoisonError::into_inner);
    assert_eq!(
        states.get(&active_id).map(|(_, s)| *s),
        Some(TaskStateRecord::Active)
    );
    assert_eq!(
        states.get(&expired_id).map(|(_, s)| *s),
        Some(TaskStateRecord::Completed)
    );
    assert_eq!(
        states.get(&revoked_id).map(|(_, s)| *s),
        Some(TaskStateRecord::Completed)
    );
}
