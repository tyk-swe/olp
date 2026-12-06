use std::collections::{BTreeMap, HashMap, HashSet};
use std::error::Error;
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::{Duration, Instant};

use chrono::{Duration as ChronoDuration, Utc};
use olp_domain::authority::{
    AdmissionLimits, AttributionBudgets, Authority, BudgetPolicy, KeyPolicy, LimitTemplates,
    RouteGroups,
};
use olp_platform::secrets::store::Reference as SecretReference;
use olp_platform::secrets::{AuthKey, DigestPurpose};
use olp_routing::{
    Behavior, Configuration, CostLimits, Eligibility, Limits, Provider, Route, Slot, Snapshot,
    Supply, Target, types::ConfigurationOptions,
};
use olp_runtime::{
    AUTHORITY_STALE_AFTER, AgentResourceAuthority, AuthorityState, BoxFuture, Credentials,
    ExternalCredentialsCache, ExternalSecrets, KeyRecord, MAX_EXTERNAL_CREDENTIALS, ManagerConfig,
    McpToolAuthority, MountedProvider, POLL_INTERVAL, ReplicaProgress, RuntimeError,
    RuntimeManager, RuntimeSnapshot, allows_resource, bind_limit_templates, bind_route_groups,
    convert_usage_signals, install_mounted, parse_lsn, supply_budgets,
};
use olp_usage::rates::{Price, RoutingDiscount, RoutingPrice};
use olp_usage::signals::{Inputs as UsageInputs, Performance as UsagePerf};

type TestResult = Result<(), Box<dyn Error>>;

fn sample_snapshot() -> Snapshot {
    let gen_id = "00000000-0000-4000-8000-000000000001";
    let prov_id = "00000000-0000-4000-8000-000000000010";
    let prov_rev_id = "00000000-0000-4000-8000-000000000011";
    let slot_id = "00000000-0000-4000-8000-000000000020";
    let cred_id = "00000000-0000-4000-8000-000000000030";
    let route_id = "00000000-0000-4000-8000-000000000040";
    let route_rev_id = "00000000-0000-4000-8000-000000000041";
    let target_id = "00000000-0000-4000-8000-000000000050";
    let project_id = "00000000-0000-4000-8000-000000000060";

    let mut slot = Slot::default();
    slot.id = String::from(slot_id);
    slot.name = String::from("default");
    slot.enabled = true;
    slot.priority = 1;
    slot.weight = 1;
    slot.credential_id = Some(String::from(cred_id));
    slot.credential_version = Some(1);
    slot.limits = Limits {
        supply: Supply {
            daily_cost_limit: Some(String::from("5.00")),
            ..Supply::default()
        },
        ..Limits::default()
    };

    let mut provider = Provider::default();
    provider.id = String::from(prov_id);
    provider.revision_id = String::from(prov_rev_id);
    provider.name = String::from("openai-main");
    provider.enabled = true;
    provider.default_slot_id = String::from(slot_id);
    provider.active_credential = Some(String::from(cred_id));
    provider.slots = vec![slot];
    provider.limits = Some(Limits {
        supply: Supply {
            monthly_cost_limit: Some(String::from("25.00")),
            ..Supply::default()
        },
        ..Limits::default()
    });
    provider.identity.kind = String::from("openai");
    provider.identity.profile_id = String::from("openai-chat");
    provider.identity.profile_revision = String::from("1");
    provider.identity.auth_mode = String::from("api_key");
    provider.identity.endpoint = String::from("https://api.openai.com/v1");

    let mut target = Target::default();
    target.id = String::from(target_id);
    target.routing_id = String::from(target_id);
    target.provider_id = String::from(prov_id);
    target.provider_model = String::from("gpt-4o");
    target.priority = 1;
    target.weight = 1;
    target.timeout = 30_000;

    let mut route = Route::default();
    route.id = String::from(route_id);
    route.routing_id = String::from(route_id);
    route.revision_id = String::from(route_rev_id);
    route.project_id = Some(String::from(project_id));
    route.slug = String::from("chat-default");
    route.operations = vec![String::from("generation")];
    route.overall_timeout = 60_000;
    route.max_attempts = 2;
    route.fidelity.mode = String::from("transformed");
    route.targets = vec![target];
    route.behavior = Behavior {
        budget: Some(CostLimits {
            daily_cost_limit: Some(String::from("1.00")),
            monthly_cost_limit: None,
        }),
        ..Behavior::default()
    };

    let mut snap = Snapshot::default();
    snap.generation.id = String::from(gen_id);
    snap.generation.ordinal = 1;
    snap.providers = BTreeMap::from([(String::from(prov_id), provider)]);
    snap.routes = BTreeMap::from([(String::from("chat-default"), route)]);
    snap
}

#[test]
fn snapshot_compilation_arc_swap_and_signal_bridge() -> TestResult {
    let prov_id = "00000000-0000-4000-8000-000000000010";
    let slot_id = "00000000-0000-4000-8000-000000000020";
    let cred_id = "00000000-0000-4000-8000-000000000030";
    let route_id = "00000000-0000-4000-8000-000000000040";
    let snap = sample_snapshot();
    let creds = HashMap::from([(String::from(cred_id), b"sk-test-1".to_vec())]);
    let runtime = RuntimeSnapshot::new("rel-1", 7, &snap, creds)?;
    assert_eq!(runtime.sequence, 7);
    assert_ne!(runtime.digest, "");
    assert_eq!(runtime.credential(cred_id), Some(b"sk-test-1".as_slice()));

    let budgets = supply_budgets(&snap);
    assert_eq!(budgets.len(), 3);
    assert!(
        budgets
            .iter()
            .any(|b| b.kind == "connection" && b.owner_id == prov_id)
    );
    assert!(
        budgets
            .iter()
            .any(|b| b.kind == "slot" && b.owner_id == slot_id)
    );
    assert!(
        budgets
            .iter()
            .any(|b| b.kind == "route" && b.owner_id == route_id)
    );

    let now = Utc::now();
    let price = Price {
        provider_id: Some("prov-1".to_owned()),
        provider_kind: "openai".to_owned(),
        model: "gpt-4o".to_owned(),
        operation: "chat.completions".to_owned(),
        input_per_million: Some("2.50".to_owned()),
        output_per_million: Some("10.00".to_owned()),
        currency: "USD".to_owned(),
        ..Price::default()
    };
    let d_prov = RoutingDiscount::from_parts(
        "d-prov".to_owned(),
        "openai".to_owned(),
        None,
        Some("prov-1".to_owned()),
        "0.9".to_owned(),
        now,
        now,
    )?;
    let d_kind = RoutingDiscount::from_parts(
        "d-kind".to_owned(),
        "openai".to_owned(),
        None,
        None,
        "0.95".to_owned(),
        now,
        now,
    )?;
    let mut usage = UsageInputs::default();
    usage.prices = vec![RoutingPrice::from_parts(price, "rev-1".to_owned(), 1, now)];
    usage.discounts = vec![d_prov, d_kind];
    usage.performance = HashMap::from([(
        "prov-1\0gpt-4o\0chat.completions".to_owned(),
        UsagePerf {
            sample_count: 42,
            latency_ms: 180.0,
            throughput: Some(65.0),
            observed_at: now,
        },
    )]);
    usage.refreshed_at = now;

    let bridged = convert_usage_signals(&usage);
    assert_eq!(bridged.prices.len(), 1);
    assert_eq!(bridged.discounts[0].scope_priority, 3);
    assert_eq!(bridged.discounts[1].scope_priority, 1);
    assert_eq!(bridged.performance.len(), 1);

    let with_pb = runtime.with_pricebook(Arc::new(usage));
    let mgr = RuntimeManager::new(ManagerConfig::default());
    let before = mgr.snapshot();
    assert_eq!(before.sequence, 0);
    mgr.install_snapshot(with_pb);
    let after = mgr.snapshot();
    assert_eq!(after.sequence, 7);
    assert_eq!(after.routing_signals().prices.len(), 1);
    assert_eq!(mgr.desired_generation(), 7);
    assert_eq!(before.sequence, 0);
    Ok(())
}

fn build_auth_state(
    auth_key: &AuthKey,
    t0: Instant,
    now_utc: chrono::DateTime<Utc>,
) -> AuthorityState {
    let mut base_auth = Authority {
        id: "key-1".to_owned(),
        project_id: Some("proj-1".to_owned()),
        ..Authority::default()
    };
    base_auth.policy.scopes = vec![
        "inference".to_owned(),
        "agents".to_owned(),
        "tools".to_owned(),
    ];

    let mut workload_auth = base_auth.clone();
    "key-wk".clone_into(&mut workload_auth.id);
    workload_auth.workload_issuer_id = Some("issuer-1".to_owned());

    let mut state = AuthorityState {
        loaded: true,
        read_at_monotonic: t0,
        read_at_utc: Some(now_utc),
        id: "auth-1".to_owned(),
        sequence: 3,
        ..AuthorityState::default()
    };
    state.keys.insert(
        "lookup1".to_owned(),
        KeyRecord {
            expires_at: None,
            authority: base_auth.clone(),
            digest: auth_key
                .digest(DigestPurpose::ApiKey, "olp_lookup1_secret1")
                .to_vec(),
        },
    );
    state
        .agent_principals
        .insert("key-1".to_owned(), base_auth.clone());
    state.keys.insert(
        "lookup2".to_owned(),
        KeyRecord {
            expires_at: Some(now_utc - ChronoDuration::seconds(1)),
            authority: base_auth,
            digest: auth_key
                .digest(DigestPurpose::ApiKey, "olp_lookup2_oldsec")
                .to_vec(),
        },
    );
    state.keys.insert(
        "lookup3".to_owned(),
        KeyRecord {
            expires_at: None,
            authority: workload_auth,
            digest: auth_key
                .digest(DigestPurpose::ApiKey, "olp_lookup3_wksec")
                .to_vec(),
        },
    );
    state.agent_resources.insert(
        "pub-1".to_owned(),
        AgentResourceAuthority {
            project_id: "proj-1".to_owned(),
            kind: "agent".to_owned(),
            revisions: HashSet::from(["rev-1".to_owned()]),
        },
    );
    state.mcp_tools.insert(
        "tool-rev-1".to_owned(),
        McpToolAuthority {
            publication_id: "toolset-1".to_owned(),
            revision_id: "tool-rev-1".to_owned(),
            project_id: "proj-1".to_owned(),
            servers: HashMap::from([("srv-1".to_owned(), "srv-rev-1".to_owned())]),
        },
    );
    state
}

#[test]
fn authentication_and_strict_60s_staleness_fence() -> TestResult {
    let auth_key = Arc::new(AuthKey::new(&[0x42_u8; 32], "inst-1"));
    let mgr = RuntimeManager::new(ManagerConfig {
        installation: "inst-1".to_owned(),
        auth: Some(Arc::clone(&auth_key)),
        ..ManagerConfig::default()
    });
    let t0 = Instant::now();
    let now_utc = Utc::now();

    assert!(matches!(
        mgr.authenticate_at("olp_lookup1_secret1", t0, now_utc),
        Err(RuntimeError::StaleAuthority)
    ));

    mgr.install_authority(build_auth_state(&auth_key, t0, now_utc));

    let at_59s = t0 + Duration::from_secs(59);
    let authed = mgr.authenticate_at("olp_lookup1_secret1", at_59s, now_utc)?;
    assert_eq!(authed.id, "key-1");
    assert!(!mgr.authority_status_at(at_59s).stale);

    assert!(matches!(
        mgr.authenticate_at("olp_lookup1_wrong", at_59s, now_utc),
        Err(RuntimeError::InvalidKey)
    ));
    assert!(matches!(
        mgr.authenticate_at("olp_lookup1_a_b", at_59s, now_utc),
        Err(RuntimeError::InvalidKey)
    ));
    assert!(matches!(
        mgr.authenticate_at("olp_lookup2_oldsec", at_59s, now_utc),
        Err(RuntimeError::InvalidKey)
    ));
    assert!(matches!(
        mgr.authenticate_at("olp_lookup3_wksec", at_59s, now_utc),
        Err(RuntimeError::InvalidKey)
    ));

    mgr.authorize_agent_resource(&authed, "agents", "pub-1", "rev-1", "proj-1")?;
    mgr.authorize_mcp_tool(
        &authed,
        "toolset-1",
        "tool-rev-1",
        "proj-1",
        "srv-1",
        "srv-rev-1",
    )?;
    assert!(
        mgr.authorize_mcp_tool(
            &authed,
            "toolset-1",
            "tool-rev-1",
            "proj-1",
            "srv-1",
            "wrong-rev",
        )
        .is_err()
    );

    let at_61s = t0 + AUTHORITY_STALE_AFTER + Duration::from_secs(1);
    assert!(mgr.authority_status_at(at_61s).stale);
    assert!(matches!(
        mgr.authenticate_at("olp_lookup1_secret1", at_61s, now_utc),
        Err(RuntimeError::StaleAuthority)
    ));
    assert!(matches!(
        mgr.budget_authority_at(Some("proj-1"), at_61s),
        Err(RuntimeError::StaleAuthority)
    ));
    Ok(())
}

#[test]
fn replica_progress_wal_confirmation_and_lag_fence() -> TestResult {
    assert_eq!(parse_lsn("0/16B3748")?, 0x016B_3748);
    assert_eq!(parse_lsn("1A/FFFFFFFF")?, (0x1A_u64 << 32) | 0xFFFF_FFFF);
    assert!(parse_lsn("").is_err());
    assert!(parse_lsn("1/").is_err());
    assert!(parse_lsn("/1").is_err());
    assert!(parse_lsn("ZZ/1").is_err());
    assert!(parse_lsn("1234").is_err());

    let t0 = Instant::now();
    let mut progress = ReplicaProgress::default();
    assert_eq!(progress.observe(t0, 100, 100)?, t0);

    let t1 = t0 + POLL_INTERVAL;
    assert_eq!(progress.observe(t1, 200, 150)?, t0);

    let t2 = t1 + POLL_INTERVAL;
    assert_eq!(progress.observe(t2, 250, 200)?, t1);

    let t_stale = t1 + AUTHORITY_STALE_AFTER + Duration::from_secs(1);
    assert!(matches!(
        progress.observe(t_stale, 300, 200),
        Err(RuntimeError::StaleAuthority)
    ));

    let mut regressed = ReplicaProgress::default();
    regressed.observe(t0, 500, 500)?;
    assert!(matches!(
        regressed.observe(t0 + Duration::from_secs(1), 500, 499),
        Err(RuntimeError::StaleAuthority)
    ));
    Ok(())
}

#[test]
fn mounted_provider_validation_and_credentials() -> TestResult {
    let prov_id = "00000000-0000-4000-8000-000000000010";
    let cred_id = "00000000-0000-4000-8000-000000000030";
    let snap = sample_snapshot();
    let base_identity = snap
        .providers
        .get(prov_id)
        .ok_or("missing provider")?
        .identity
        .clone();
    let cfg = Configuration {
        identity: base_identity.clone(),
        options: ConfigurationOptions::default(),
    };
    let good = HashMap::from([(
        prov_id.to_owned(),
        MountedProvider {
            configuration: cfg,
            credential: b"sk-mounted".to_vec(),
            network_credential: Vec::new(),
        },
    )]);
    let installed = install_mounted(&snap, &good)?;
    assert_eq!(installed.get(cred_id), Some(&b"sk-mounted".to_vec()));

    assert!(install_mounted(&snap, &HashMap::new()).is_err());

    let mut wrong_identity = base_identity;
    wrong_identity.kind = "anthropic".to_owned();
    let wrong_kind = HashMap::from([(
        prov_id.to_owned(),
        MountedProvider {
            configuration: Configuration {
                identity: wrong_identity,
                options: ConfigurationOptions::default(),
            },
            credential: b"sk-mounted".to_vec(),
            network_credential: Vec::new(),
        },
    )]);
    assert!(install_mounted(&snap, &wrong_kind).is_err());

    let mut grant_snap = snap;
    if let Some(p) = grant_snap.providers.get_mut(prov_id) {
        p.identity.auth_mode = "grant".to_owned();
    }
    assert!(install_mounted(&grant_snap, &good).is_err());
    Ok(())
}

struct MockExternalSecrets {
    calls: AtomicUsize,
    fail: bool,
}

impl ExternalSecrets for MockExternalSecrets {
    fn resolve<'a>(
        &'a self,
        reference: &'a SecretReference,
    ) -> BoxFuture<'a, Result<Vec<u8>, String>> {
        let count = self.calls.fetch_add(1, Ordering::SeqCst) + 1;
        let fail = self.fail;
        let id = reference.secret_id.clone();
        Box::pin(async move {
            if fail {
                Err("kms unavailable".to_owned())
            } else {
                Ok(format!("secret-{id}-{count}").into_bytes())
            }
        })
    }
}

fn secret_ref(id: &str) -> SecretReference {
    SecretReference {
        store: "aws".to_owned(),
        secret_id: id.to_owned(),
        version: "v1".to_owned(),
        region: "us-east-1".to_owned(),
        field: String::new(),
    }
}

#[tokio::test]
async fn external_credentials_cache_eviction_and_errors() -> TestResult {
    let cache = ExternalCredentialsCache::default();
    let resolver = MockExternalSecrets {
        calls: AtomicUsize::new(0),
        fail: false,
    };
    let r1 = secret_ref("s1");
    let first = cache.read(Some(&resolver), "c1", &r1).await?;
    let second = cache.read(Some(&resolver), "c1", &r1).await?;
    assert_eq!(first, second);
    assert_eq!(resolver.calls.load(Ordering::SeqCst), 1);
    assert_eq!(cache.available("c1"), (true, true));

    let failing = MockExternalSecrets {
        calls: AtomicUsize::new(0),
        fail: true,
    };
    let r2 = secret_ref("s2");
    assert!(cache.read(Some(&failing), "c2", &r2).await.is_err());
    assert_eq!(cache.available("c2"), (true, false));

    for i in 0..=MAX_EXTERNAL_CREDENTIALS {
        let id = format!("evict-{i}");
        let r = secret_ref(&id);
        let _ = cache.read(Some(&resolver), &id, &r).await?;
    }
    cache.prune_to(&HashMap::from([("c1".to_owned(), r1)]));
    assert_eq!(cache.available("evict-0"), (false, false));

    let mgr = RuntimeManager::new(ManagerConfig::default());
    let mut state = AuthorityState {
        loaded: true,
        read_at_monotonic: Instant::now(),
        read_at_utc: Some(Utc::now()),
        ..AuthorityState::default()
    };
    state
        .ineligible
        .insert("c-revoked".to_owned(), Eligibility::Revoked);
    mgr.install_authority(state);
    assert_eq!(mgr.eligibility("c-revoked"), Eligibility::Revoked);
    assert_eq!(mgr.eligibility("c-ok"), Eligibility::Eligible);
    assert!(mgr.secret(None, "c-revoked").await.is_err());
    Ok(())
}

#[test]
fn resource_grants_route_groups_templates_and_hard_limits() -> TestResult {
    let now_utc = Utc::now();
    let mut auth = Authority {
        id: "key-1".to_owned(),
        project_id: Some("proj-1".to_owned()),
        ..Authority::default()
    };
    auth.policy.scopes = vec!["agents".to_owned(), "tools".to_owned()];
    assert!(allows_resource(&auth, "agents", "pub-1", "proj-1", now_utc));
    assert!(allows_resource(&auth, "tools", "ts-1", "proj-1", now_utc));
    auth.policy.allowed_agents = vec!["pub-1".to_owned()];
    assert!(allows_resource(&auth, "agents", "pub-1", "proj-1", now_utc));
    assert!(!allows_resource(
        &auth, "agents", "pub-2", "proj-1", now_utc
    ));
    assert!(!allows_resource(
        &auth, "unknown", "pub-1", "proj-1", now_utc
    ));

    auth.policy.allowed_route_groups = vec!["tier-1".to_owned()];
    let mut groups = RouteGroups::default();
    groups.insert(
        "tier-1".to_owned(),
        vec!["r-a".to_owned(), "r-b".to_owned()],
    );
    bind_route_groups(&mut auth, &groups)?;
    let resolved: Vec<&str> = auth
        .allowed_group_routes
        .iter()
        .map(String::as_str)
        .collect();
    assert_eq!(resolved, vec!["r-a", "r-b"]);

    auth.policy.allowed_route_groups = vec!["missing".to_owned()];
    assert!(bind_route_groups(&mut auth, &groups).is_err());

    auth.policy.limit_template = Some("std".to_owned());
    auth.policy.requests_per_minute = Some(99);
    let mut templates = LimitTemplates::default();
    templates.insert(
        "std".to_owned(),
        AdmissionLimits {
            requests_per_minute: Some(10),
            tokens_per_minute: Some(50_000),
            max_concurrency: Some(4),
            daily_cost_limit: Some("0.10".to_owned()),
            weekly_cost_limit: None,
            monthly_cost_limit: None,
            cost_basis: String::new(),
        },
    );
    bind_limit_templates(&mut auth, &templates)?;
    assert_eq!(auth.policy.requests_per_minute, Some(99));
    assert_eq!(auth.policy.tokens_per_minute, Some(50_000));
    assert_eq!(auth.policy.max_concurrency, Some(4));

    let mut state = AuthorityState::default();
    assert!(!state.has_hard_limits());
    state.installation_budget = Some(BudgetPolicy {
        daily_cost_limit: Some("0.50".to_owned()),
        ..BudgetPolicy::default()
    });
    assert!(state.has_hard_limits());

    let mut attr_state = AuthorityState::default();
    let mut attr = AttributionBudgets::default();
    attr.insert(
        "tenant".to_owned(),
        BTreeMap::from([(
            "a".to_owned(),
            BudgetPolicy {
                monthly_cost_limit: Some("1.00".to_owned()),
                ..BudgetPolicy::default()
            },
        )]),
    );
    attr_state
        .project_attribution_budgets
        .insert("proj-1".to_owned(), attr);
    assert!(attr_state.has_hard_limits());

    let mut key_state = AuthorityState::default();
    let k_auth = Authority {
        policy: KeyPolicy {
            max_concurrency: Some(2),
            ..KeyPolicy::default()
        },
        ..Authority::default()
    };
    key_state.keys.insert(
        "k1".to_owned(),
        KeyRecord {
            expires_at: None,
            authority: k_auth,
            digest: Vec::new(),
        },
    );
    assert!(key_state.has_hard_limits());
    Ok(())
}

#[tokio::test]
async fn runtime_manager_lifecycle_starts_and_stops_cleanly() -> TestResult {
    let mgr = RuntimeManager::new(ManagerConfig::default());
    let handles = mgr.start();
    tokio::time::sleep(Duration::from_millis(15)).await;
    mgr.stop();
    for handle in handles {
        tokio::time::timeout(Duration::from_secs(2), handle).await??;
    }
    Ok(())
}
