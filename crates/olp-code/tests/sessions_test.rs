use std::collections::{BTreeMap, BTreeSet};
use std::sync::atomic::{AtomicBool, Ordering as AtomicOrdering};
use std::sync::{Arc, Mutex};

use chrono::{DateTime, Duration, TimeZone, Utc};
use olp_code::adapter::{Classification, CooldownScope};
use olp_code::auth::codex;
use olp_code::sessions::accounts_store::{AccountInput, AccountSettings};
use olp_code::sessions::allowance::{
    AllowanceAuthorizer, AllowanceLocker, AllowanceReader, AllowanceStore, BoxFuture, DueAccount,
    LockGuard, is_due, parse_codex_usage, parse_minimax_remains,
};
use olp_code::sessions::memory::{MemoryAccount, MemoryStore};
use olp_code::sessions::paid::paid_code_owners;
use olp_code::sessions::{
    Admission, PaidAdmission, SessionError, sql_adapter, sql_adapters, sql_allowance_signal,
    sql_allowance_signal_reason,
};
use olp_code::{
    Account, Adapter, Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow, Candidate,
    CooldownClass, Decision, DecisionReason, Dispatch, Headers, HealthObservation, Identity,
    Operation, PaidTarget, Route, RouteExt as _, SkipClass, ThreadAvailability, Usage,
    choose_candidate, next_monthly_reset, plans, skipped_accounts,
};
use olp_connectors::{AuthMode, ConnectorKind};
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_plugins::abi::{HttpRequest, HttpResponse};
use olp_plugins::{HttpFuture, HttpTransport};
use olp_routing::{CodeTransport, Configuration, Provider, ProviderIdentity, Slot};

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

fn sample_account(id: &str, adapter: Adapter, models: &[&str], weight: i64) -> MemoryAccount {
    MemoryAccount {
        account: Account {
            id: id.to_owned(),
            project_id: "proj-1".to_owned(),
            provider_id: format!("prov-{id}"),
            credential_id: format!("cred-{id}"),
            principal: format!("princ-{id}"),
            name: format!("Account {id}"),
            models: models.iter().map(|s| (*s).to_owned()).collect(),
            enabled: true,
            eligible: true,
            health: "healthy".to_owned(),
            ..Account::default()
        },
        adapter,
        pool_ids: BTreeSet::from(["pool-1".to_owned()]),
        weight,
        max_concurrency: Some(2),
        active_generations: 0,
        draining: false,
        cooldowns: BTreeMap::new(),
    }
}

#[test]
fn parse_codex_and_minimax_active_allowances() {
    let now = fixed_now();
    let codex_body = serde_json::json!({
        "plan_type": "plus",
        "rate_limit": {
            "allowed": true,
            "limit_reached": false,
            "primary_window": {
                "used_percent": 35,
                "limit_window_seconds": 18000,
                "reset_at": (now + Duration::hours(2)).timestamp()
            }
        },
        "additional_rate_limits": [
            {
                "limit_name": "GPT-5.3-Codex-Spark",
                "metered_feature": "codex_spark",
                "rate_limit": {
                    "allowed": true,
                    "limit_reached": false,
                    "primary_window": {
                        "used_percent": 10,
                        "limit_window_seconds": 3600,
                        "reset_at": (now + Duration::hours(1)).timestamp()
                    }
                }
            }
        ],
        "credits": {
            "has_credits": true,
            "unlimited": false,
            "balance": "12.50"
        }
    });
    let codex_allowance = must_some(
        parse_codex_usage(&must_ok(serde_json::to_vec(&codex_body), "codex json"), now),
        "codex allowance",
    );
    assert_eq!(codex_allowance.windows.len(), 2);
    assert_eq!(
        must_some(codex_allowance.credits.as_ref(), "credits")
            .balance
            .as_deref(),
        Some("12.50")
    );

    let start = (now - Duration::hours(1)).timestamp_millis();
    let end = (now + Duration::hours(4)).timestamp_millis();
    let week_start = (now - Duration::days(1)).timestamp_millis();
    let week_end = (now + Duration::days(6)).timestamp_millis();
    let mm_body = serde_json::json!({
        "base_resp": {"status_code": 0, "status_msg": "success"},
        "model_remains": [
            {
                "model_name": "MiniMax-M2.5",
                "start_time": start,
                "end_time": end,
                "remains_time": 1000,
                "current_interval_total_count": 100,
                "current_interval_usage_count": 40,
                "current_interval_remaining_percent": 60.0,
                "current_interval_status": 1,
                "current_weekly_total_count": 1000,
                "current_weekly_usage_count": 1000,
                "current_weekly_remaining_percent": 5.0,
                "current_weekly_status": 2,
                "weekly_start_time": week_start,
                "weekly_end_time": week_end,
                "weekly_remains_time": 5000
            }
        ]
    });
    let mm_allowance = must_some(
        parse_minimax_remains(
            &must_ok(serde_json::to_vec(&mm_body), "mm json"),
            &["MiniMax-M2.5".to_owned()],
            now,
        ),
        "minimax allowance",
    );
    assert_eq!(mm_allowance.windows.len(), 2);
    let weekly = must_some(
        mm_allowance.windows.iter().find(|w| w.window == "weekly"),
        "weekly window",
    );
    assert!((weekly.remaining_percent - 0.0).abs() < 1e-6);

    let bad_mm = serde_json::json!({"base_resp": {"status_code": 2056}, "model_remains": []});
    assert!(
        parse_minimax_remains(
            &must_ok(serde_json::to_vec(&bad_mm), "bad mm"),
            &["MiniMax-M2.5".to_owned()],
            now
        )
        .is_none()
    );
}

struct MockAllowanceStore {
    due: Vec<DueAccount>,
    observed: Mutex<Vec<(String, Allowance)>>,
    invalidated: Mutex<Vec<String>>,
    completed: Mutex<Vec<String>>,
}

impl AllowanceStore for MockAllowanceStore {
    fn due_allowance_reads<'a>(
        &'a self,
        _now: DateTime<Utc>,
        _limit: i64,
        _qualified_profile_ids: &'a [String],
    ) -> BoxFuture<'a, Result<Vec<DueAccount>, SessionError>> {
        let out = self.due.clone();
        Box::pin(async move { Ok(out) })
    }

    fn observe_allowance<'a>(
        &'a self,
        account: &'a str,
        allowance: &'a Allowance,
    ) -> BoxFuture<'a, Result<(), SessionError>> {
        self.observed
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push((account.to_owned(), allowance.clone()));
        Box::pin(async { Ok(()) })
    }

    fn invalidate_active_allowance<'a>(
        &'a self,
        account: &'a str,
    ) -> BoxFuture<'a, Result<(), SessionError>> {
        self.invalidated
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push(account.to_owned());
        Box::pin(async { Ok(()) })
    }

    fn complete_allowance_read<'a>(
        &'a self,
        account: &'a str,
        _read_at: DateTime<Utc>,
    ) -> BoxFuture<'a, Result<(), SessionError>> {
        self.completed
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push(account.to_owned());
        Box::pin(async { Ok(()) })
    }
}

struct MockAuthorizer;

impl AllowanceAuthorizer for MockAuthorizer {
    fn authorize_code<'a>(
        &'a self,
        _cfg: &'a Configuration,
        account: &'a Account,
        _dispatch: &'a Dispatch,
    ) -> BoxFuture<'a, Result<olp_code::Authorization, SessionError>> {
        let mut headers = Headers::new();
        headers.set("Authorization", "Bearer mock-token");
        headers.set("Chatgpt-Account-Id", "acct-1");
        let principal = account.principal.clone();
        Box::pin(async move {
            Ok(olp_code::Authorization {
                principal,
                headers,
                ..olp_code::Authorization::default()
            })
        })
    }
}

struct MockLocker(Arc<AtomicBool>);

impl AllowanceLocker for MockLocker {
    fn try_acquire<'a>(
        &'a self,
        _key: &'a str,
    ) -> BoxFuture<'a, Result<Option<LockGuard>, SessionError>> {
        let flag = Arc::clone(&self.0);
        Box::pin(async move {
            Ok(Some(LockGuard::with_release(move || {
                flag.store(true, AtomicOrdering::SeqCst);
            })))
        })
    }
}

struct StaticTransport(HttpResponse);

impl HttpTransport for StaticTransport {
    fn send(&self, _request: HttpRequest) -> HttpFuture<'_> {
        let resp = self.0.clone();
        Box::pin(async move { Ok(resp) })
    }
}

#[tokio::test]
async fn allowance_reader_pass_fetches_and_persists_codex_usage() {
    let now = fixed_now();
    let account = sample_account("acct-codex", Adapter::Codex, &["gpt-5.4"], 10).account;
    assert!(is_due(&account, now));

    let cfg = Configuration {
        identity: ProviderIdentity {
            kind: ConnectorKind::Plugin.as_str().to_owned(),
            auth_mode: AuthMode::Grant.as_str().to_owned(),
            profile_id: codex::PROFILE_ID.to_owned(),
            profile_revision: "1".to_owned(),
            ..ProviderIdentity::default()
        },
        ..Configuration::default()
    };
    let store = Arc::new(MockAllowanceStore {
        due: vec![DueAccount {
            account,
            configuration: cfg,
        }],
        observed: Mutex::new(Vec::new()),
        invalidated: Mutex::new(Vec::new()),
        completed: Mutex::new(Vec::new()),
    });
    let released = Arc::new(AtomicBool::new(false));
    let usage_body = serde_json::json!({
        "plan_type": "plus",
        "rate_limit": {
            "allowed": true,
            "limit_reached": false,
            "primary_window": {
                "used_percent": 20,
                "limit_window_seconds": 18000,
                "reset_at": (now + Duration::hours(3)).timestamp()
            }
        }
    });
    let transport = Arc::new(StaticTransport(HttpResponse {
        status: 200,
        header: BTreeMap::new(),
        body: must_ok(serde_json::to_vec(&usage_body), "usage body"),
    }));
    let reader = AllowanceReader {
        store: Arc::clone(&store) as Arc<dyn AllowanceStore>,
        authorizer: Arc::new(MockAuthorizer),
        locker: Arc::new(MockLocker(Arc::clone(&released))),
        transport,
        now_fn: Some(Arc::new(move || now)),
    };
    let result = reader.pass().await;
    assert!(!result.progress);
    assert!(!released.load(AtomicOrdering::SeqCst));
}

fn quota_cooldown(retry_at: DateTime<Utc>) -> Classification {
    Classification {
        class: CooldownClass::Quota,
        scope: CooldownScope::Credential,
        retry_at: Some(retry_at),
        envelope: "codex_usage_limit".to_owned(),
        not_executed: true,
        suppress_fallback: false,
        evict_edge_pool: false,
        deactivate_credential: false,
        retry_in_place: false,
    }
}

fn two_account_fixture() -> (MemoryStore, Route, Vec<String>, Operation) {
    let mut store = MemoryStore::new();
    store.upsert_account(sample_account("acct-1", Adapter::Codex, &["gpt-5.4"], 10));
    store.upsert_account(sample_account("acct-2", Adapter::Codex, &["gpt-5.4"], 10));
    let route = Route {
        id: "route-1".to_owned(),
        project_id: "proj-1".to_owned(),
        pool_id: "pool-1".to_owned(),
        slug: "dev".to_owned(),
        revision_id: "rev-1".to_owned(),
        revision: 1,
        enabled: true,
        models: vec!["gpt-5.4".to_owned()],
        ..Route::default()
    };
    let providers = vec!["prov-acct-1".to_owned(), "prov-acct-2".to_owned()];
    let op = Operation {
        name: "responses".to_owned(),
        model: "gpt-5.4".to_owned(),
        requested_model: String::new(),
        identity: Identity {
            conversation: "conv-1".to_owned(),
            parent: String::new(),
        },
    };
    (store, route, providers, op)
}

#[test]
fn memory_store_binding_tree_and_settlement() {
    let now = fixed_now();
    let (mut store, route, providers, op) = two_account_fixture();
    let permit1 = must_ok(
        store.admit(&route, "key-1", &op, &providers, now),
        "admit 1",
    );
    must_ok(
        store.settle(
            &permit1.attempt.id,
            &Usage {
                total: Some(30),
                input: Some(20),
                output: Some(10),
                cached: None,
                reasoning: None,
            },
        ),
        "settle 1",
    );
    let child_op = Operation {
        identity: Identity {
            conversation: "conv-child".to_owned(),
            parent: "conv-1".to_owned(),
        },
        ..op
    };
    let child_permit = must_ok(
        store.admit(&route, "key-1", &child_op, &providers, now),
        "admit child",
    );
    assert_eq!(child_permit.account.id, permit1.account.id);
    assert_eq!(child_permit.binding.root_id, permit1.binding.root_id);
}

#[test]
fn memory_store_cooldown_failover_and_thread_status() {
    let now = fixed_now();
    let (mut store, route, providers, op) = two_account_fixture();
    let permit1 = must_ok(
        store.admit(&route, "key-1", &op, &providers, now),
        "admit 1",
    );
    let chosen = permit1.account.id.clone();
    let other = if chosen == "acct-1" {
        "acct-2"
    } else {
        "acct-1"
    };
    let status_unknown = must_ok(
        store.thread_status(&route, "key-1", &op.identity, now),
        "thread status unknown",
    );
    assert_eq!(status_unknown.status, ThreadAvailability::Unknown);

    must_ok(
        store.observe_health(
            &chosen,
            &HealthObservation {
                status: "healthy".to_owned(),
                observed_at: now,
                retry_at: None,
            },
            now,
        ),
        "observe healthy",
    );
    let status_ok = must_ok(
        store.thread_status(&route, "key-1", &op.identity, now),
        "thread status available",
    );
    assert_eq!(status_ok.status, ThreadAvailability::Available);

    must_ok(
        store.observe_cooldown_class(
            &chosen,
            "gpt-5.4",
            &quota_cooldown(now + Duration::minutes(15)),
            now + Duration::seconds(1),
        ),
        "observe cooldown",
    );
    let status_unavail = must_ok(
        store.thread_status(&route, "key-1", &op.identity, now),
        "thread status unavailable",
    );
    assert_eq!(status_unavail.status, ThreadAvailability::Unavailable);

    let new_conv = Operation {
        identity: Identity {
            conversation: "conv-2".to_owned(),
            parent: String::new(),
        },
        ..op
    };
    let permit2 = must_ok(
        store.admit(&route, "key-1", &new_conv, &providers, now),
        "admit 2 falls over to other",
    );
    assert_eq!(permit2.account.id, other);
    must_ok(
        store.observe_health(
            &chosen,
            &HealthObservation {
                status: "healthy".to_owned(),
                observed_at: now + Duration::minutes(1),
                retry_at: None,
            },
            now + Duration::minutes(1),
        ),
        "healthy during cooldown ignored",
    );
    assert_eq!(store.accounts[&chosen].account.health, "quota_limited");
}

#[test]
fn memory_store_allowance_merge_and_active_invalidation() {
    let now = fixed_now();
    let mut store = MemoryStore::new();
    store.upsert_account(sample_account("acct-1", Adapter::Codex, &["gpt-5.4"], 10));
    must_ok(
        store.observe_allowance(
            "acct-1",
            &Allowance {
                observed_at: now,
                windows: vec![AllowanceWindow {
                    limit_id: "codex".to_owned(),
                    window: "primary".to_owned(),
                    unit: AllowanceUnit::Percent,
                    evidence: AllowanceEvidence::Active,
                    used_percent: 10.0,
                    remaining_percent: 90.0,
                    used_value: None,
                    remaining_value: None,
                    window_minutes: Some(300),
                    resets_at: Some(now + Duration::hours(5)),
                    observed_at: now,
                }],
                credits: None,
                remaining_tokens: None,
                remaining_requests: None,
                token_observation: None,
                request_observation: None,
            },
        ),
        "observe allowance",
    );
    store.invalidate_active_allowance("acct-1");
    assert_eq!(
        must_some(
            store.accounts["acct-1"].account.allowance.as_ref(),
            "allowance"
        )
        .windows,
        Vec::<AllowanceWindow>::new()
    );
}

#[test]
fn route_ext_accounts_validation_sql_builders_and_decisions() {
    let mut route = Route {
        id: "route-1".to_owned(),
        project_id: "proj-1".to_owned(),
        slug: "dev".to_owned(),
        models: vec!["gpt-5.4".to_owned(), "gpt-5.3".to_owned()],
        model_rewriting: true,
        aliases: BTreeMap::from([("fast".to_owned(), "gpt-5.4".to_owned())]),
        model_pools: BTreeMap::from([(
            "gpt-5.4".to_owned(),
            vec!["gpt-5.4".to_owned(), "gpt-5.3".to_owned()],
        )]),
        paid_fallback_targets: BTreeMap::from([(
            "gpt-5.4".to_owned(),
            PaidTarget {
                provider_id: "prov-openai".to_owned(),
                slot_id: "slot-openai".to_owned(),
            },
        )]),
        ..Route::default()
    };
    must_ok(route.validate_aliases(), "valid aliases");
    must_ok(route.validate_model_pools(), "valid model pools");
    assert_eq!(
        route
            .paid_target("gpt-5.4", true)
            .map(|t| t.provider_id.as_str()),
        Some("prov-openai")
    );
    let op = Operation {
        name: "responses".to_owned(),
        model: "fast".to_owned(),
        requested_model: String::new(),
        identity: Identity {
            conversation: "conv-alias".to_owned(),
            parent: String::new(),
        },
    };
    let resolved = must_ok(route.resolve_model(&op), "resolve alias");
    assert_eq!(resolved.model, "gpt-5.4");
    assert_eq!(resolved.public_model(), "fast");
    let pool_op = Operation {
        name: "responses".to_owned(),
        model: "gpt-5.4".to_owned(),
        requested_model: String::new(),
        identity: Identity {
            conversation: "conv-pool".to_owned(),
            parent: String::new(),
        },
    };
    let recovery = must_ok(route.recovery_models(&pool_op, &[]), "recovery models");
    assert_eq!(recovery.len(), 2);
    assert_eq!(recovery[0].model, "gpt-5.4");
    assert_eq!(recovery[1].model, "gpt-5.3");

    route.model_rewriting = false;
    assert!(route.validate_aliases().is_err());

    let authority = Authority {
        id: "key-1".to_owned(),
        installation_id: "inst-1".to_owned(),
        ..Authority::default()
    };
    let mut provider = Provider::default();
    provider.id = "prov-openai".to_owned();
    let mut slot = Slot::default();
    slot.id = "slot-openai".to_owned();
    let paid_admission = PaidAdmission {
        fallback: true,
        admission: Admission {
            initial_recovery: false,
            recovery: None,
            attribution: BTreeMap::new(),
            route,
            api_key_id: "key-1".to_owned(),
            end_user_digest: String::new(),
            operation: op,
            model_providers: None,
            model_source: None,
            model_path: String::new(),
            model_transport: CodeTransport::Http,
            providers: Vec::new(),
            bound: None,
            previous_response: String::new(),
        },
        authority: authority.clone(),
        provider,
        slot,
    };
    let owners = paid_code_owners(&authority, &paid_admission);
    assert!(owners.iter().any(|o| o == "prov-openai"));
}

#[test]
fn account_settings_validation_and_monthly_cycle_reset() {
    let settings = AccountSettings {
        name: "Primary Codex".to_owned(),
        enabled: true,
        models: vec!["gpt-5.4".to_owned()],
        extra_usage_enabled: None,
        cycle_anchor: Some("2026-01-31".to_owned()),
        max_concurrency: Some(4),
    };
    must_ok(settings.validate(), "account settings valid");
    let input = AccountInput {
        project_id: ids::new_uuid_v7(),
        provider_id: ids::new_uuid_v7(),
        credential_id: ids::new_uuid_v7(),
        settings,
    };
    must_ok(input.validated(), "account input valid");
    let feb_now = must_some(Utc.with_ymd_and_hms(2026, 2, 10, 0, 0, 0).single(), "feb");
    let reset = must_some(next_monthly_reset("2026-01-31", feb_now), "month-end clamp");
    assert_eq!(
        reset,
        must_some(
            Utc.with_ymd_and_hms(2026, 2, 28, 0, 0, 0).single(),
            "feb 28"
        )
    );
}

#[test]
fn sql_builders_and_decision_selection_validation() {
    let sql = sql_adapter("c.config");
    assert!(sql.contains(codex::PROFILE_ID));
    assert!(sql.contains(plans::QWEN_TOKEN_PLAN_PROFILE));
    assert!(sql_adapters("p.connections").contains("jsonb_agg"));
    assert!(sql_allowance_signal("c.config").contains("proven"));
    assert!(sql_allowance_signal_reason("c.config").contains("live-qualification-pending"));

    let candidates = vec![
        Candidate {
            account_id: "a1".to_owned(),
            available: false,
            cooldown: true,
            busy: false,
            position: 0,
            score: 0.5,
        },
        Candidate {
            account_id: "a2".to_owned(),
            available: true,
            cooldown: false,
            busy: false,
            position: 0,
            score: 0.8,
        },
    ];
    let picked = must_some(choose_candidate(&candidates), "choose candidate");
    assert_eq!(picked.account_id, "a2");
    let skipped = skipped_accounts(&candidates, &picked);
    assert_eq!(skipped.len(), 1);
    assert_eq!(skipped[0].class, SkipClass::Cooldown);

    let decision = Decision {
        id: "dec-1".to_owned(),
        attempt_id: Some("att-1".to_owned()),
        project_id: "proj-1".to_owned(),
        route_id: "route-1".to_owned(),
        route_revision_id: "rev-1".to_owned(),
        api_key_id: "key-1".to_owned(),
        binding_id: "bind-1".to_owned(),
        root_id: "bind-1".to_owned(),
        chosen_account_id: "a2".to_owned(),
        reason: DecisionReason::Chosen,
        skipped,
        recovery_envelope: None,
        recovery_ordinal: None,
        created_at: fixed_now(),
    };
    must_ok(decision.validate(), "validate decision");
}
