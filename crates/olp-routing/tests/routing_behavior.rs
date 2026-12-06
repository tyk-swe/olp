use std::collections::{BTreeMap, HashMap};
use std::error::Error;
use std::str::FromStr;

use chrono::{Duration as ChronoDuration, Utc};
use olp_domain::agent::{
    Draft as AgentDraft, Revision as AgentRevision, Tool as AgentTool, Toolset as AgentToolset,
};
use olp_domain::code::Route as CodeRoute;
use olp_routing::{
    Capability, CodeTransport, Configuration, CostBound, CostLimits, Eligibility, FALLBACK_BUDGET,
    FALLBACK_CONTEXT_WINDOW, FALLBACK_EXHAUSTED, Fallback, Features, Generation, McpServer,
    McpTool, McpTransport, ModelMetadata, Options, PASSTHROUGH_OPERATION, PassthroughConfig,
    Performance, Policy, Predicate, PredicateResult, Preferences, Provider, ProviderIdentity,
    ProviderOptions, Route, RouteFidelity, RouteWalk, RoutingPrice, STRATEGY_BOUNDED_COST,
    STRATEGY_CAPACITY, STRATEGY_LATENCY, STRATEGY_PRICE, STRATEGY_THROUGHPUT, Selector, Shadow,
    SharedTokenQuota, SignalInputs, Slot, SlotModel, Snapshot, Spend, SupplyQuery, SupplyReader,
    SupplyState, Target, effective_capabilities, hop_by_hop_or_credential_header,
    normalize_passthrough_path, parse_preferences, performance_key, select,
    shared_token_quota_group_id,
};
use rust_decimal::Decimal;
use serde_json::json;
use uuid::Uuid;

type TestResult = Result<(), Box<dyn Error>>;

fn planning_fixture() -> (Snapshot, String, Vec<String>) {
    let provider_ids = vec![
        Uuid::now_v7().to_string(),
        Uuid::now_v7().to_string(),
        Uuid::now_v7().to_string(),
    ];
    let route_id = Uuid::now_v7().to_string();
    let mut providers = BTreeMap::new();
    let mut targets = Vec::new();
    for (idx, id) in provider_ids.iter().enumerate() {
        let target_id = Uuid::now_v7().to_string();
        let mut slot = Slot::default();
        slot.id = Uuid::now_v7().to_string();
        "default".clone_into(&mut slot.name);
        slot.enabled = true;
        slot.weight = 1;
        slot.credential_id = Some(Uuid::now_v7().to_string());
        slot.credential_version = Some(1);

        let mut provider = Provider::default();
        provider.identity = ProviderIdentity {
            kind: "openai".to_owned(),
            auth_mode: "api_key".to_owned(),
            profile_id: "openai-chat".to_owned(),
            profile_revision: "1".to_owned(),
            ..ProviderIdentity::default()
        };
        provider.options = ProviderOptions {
            vendor_id: "openai".to_owned(),
            ..ProviderOptions::default()
        };
        provider.id.clone_from(id);
        provider.name = format!("provider-{idx}");
        provider.enabled = true;
        provider.revision_id = Uuid::now_v7().to_string();
        provider.capabilities = vec![Capability {
            model: "wire-model".to_owned(),
            operation: "generation".to_owned(),
            surface: "openai".to_owned(),
            mode: "unary".to_owned(),
            tool_calls: true,
        }];
        provider.slots = vec![slot];
        providers.insert(id.clone(), provider);

        let mut target = Target::default();
        target.id.clone_from(&target_id);
        target.provider_id.clone_from(id);
        "wire-model".clone_into(&mut target.provider_model);
        target.weight = i64::try_from(idx + 1).unwrap_or(1);
        target.timeout = 1000;
        target.routing_id = target_id;
        targets.push(target);
    }
    let mut route = Route::default();
    route.id.clone_from(&route_id);
    "team-model".clone_into(&mut route.slug);
    route.operations = vec!["generation".to_owned()];
    route.overall_timeout = 3000;
    route.max_attempts = 3;
    route.targets = targets;
    route.routing_id = route_id;
    route.fidelity = RouteFidelity::transformed();

    let mut snap = Snapshot::default();
    snap.generation = Generation {
        id: Uuid::now_v7().to_string(),
        ordinal: 1,
        activated_at: Some(Utc::now()),
    };
    snap.providers = providers;
    snap.routes = BTreeMap::from([("team-model".to_owned(), route)]);
    (snap, "team-model".to_owned(), provider_ids)
}

#[test]
fn policies_intersect_facts_and_strict_preferences_parse() -> TestResult {
    let (mut snap, slug, ids) = planning_fixture();
    let now = Utc::now();
    let meta = ModelMetadata {
        region: Some("eu".to_owned()),
        zero_data_retention: Some(true),
        data_collection: Some(false),
        source: Some("contract".to_owned()),
        observed_at: Some(now),
        supported_parameters: Some(vec!["temperature".to_owned()]),
        context_length: Some(4096),
        max_output_tokens: Some(1024),
        ..ModelMetadata::default()
    };
    snap.providers
        .get_mut(&ids[0])
        .ok_or("missing provider 0")?
        .options
        .models
        .insert("wire-model".to_owned(), serde_json::to_value(meta)?);
    snap.installation_policy = Some(Policy {
        constraints: Preferences {
            regions: Some(vec!["eu".to_owned()]),
            require_zero_data_retention: Some(true),
            require_parameters: Some(true),
            ..Preferences::default()
        },
        ..Policy::default()
    });
    let view = snap.compiled_view()?;
    let params = || vec!["temperature".to_owned()];
    let plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            parameters: Some(&params),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert_eq!(plan.attempts.len(), 1);
    assert_eq!(plan.attempts[0].provider_id, ids[0]);

    let req_only = Preferences {
        only: Some(vec![format!("provider:{}", ids[1])]),
        ..Preferences::default()
    };
    let narrowed = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            preferences: Some(&req_only),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert!(narrowed.attempts.is_empty());

    let bad_budget = Preferences {
        max_attempts: Some(4),
        ..Preferences::default()
    };
    assert!(
        select(
            &view,
            &slug,
            "generation",
            "openai",
            "unary",
            b"seed",
            &Options {
                preferences: Some(&bad_budget),
                ..Options::default()
            }
        )
        .is_err()
    );

    for bad_json in [
        r#"{"deadline":9000}"#,
        r#"{"only":["anything"]}"#,
        r#"{"max_price":{"input_per_million":"1e9"}}"#,
        r#"{"max_price":{"Input_Per_Million":"1.00"}}"#,
        r#"{"max_price":{"input_per_million":"1.00","input_per_million":"2.00"}}"#,
        r#"{"allowed_strategies":["price"]}"#,
        r#"{"strategy":"price"} {}"#,
        "null",
    ] {
        assert!(
            parse_preferences(bad_json.as_bytes()).is_err(),
            "must reject invalid preferences: {bad_json}"
        );
    }
    Ok(())
}

fn build_adaptive_inputs(ids: &[String], now: chrono::DateTime<Utc>) -> SignalInputs {
    let mut inputs = SignalInputs {
        refreshed_at: Some(now),
        ..SignalInputs::default()
    };
    inputs.prices.push(
        RoutingPrice {
            provider_id: Some(ids[0].clone()),
            provider_kind: "openai".to_owned(),
            model: "wire-model".to_owned(),
            operation: "generation".to_owned(),
            input_per_million: Some("0.000000000002".to_owned()),
            output_per_million: Some("0.000000000002".to_owned()),
            currency: "USD".to_owned(),
            effective_at: Some(now - ChronoDuration::hours(1)),
            ..RoutingPrice::default()
        }
        .with_scope_priority(),
    );
    inputs.prices.push(
        RoutingPrice {
            provider_id: Some(ids[1].clone()),
            provider_kind: "openai".to_owned(),
            model: "wire-model".to_owned(),
            operation: "generation".to_owned(),
            input_per_million: Some("0.000000000001".to_owned()),
            output_per_million: Some("0.000000000001".to_owned()),
            currency: "USD".to_owned(),
            effective_at: Some(now - ChronoDuration::hours(1)),
            ..RoutingPrice::default()
        }
        .with_scope_priority(),
    );
    inputs.performance.insert(
        performance_key(&ids[0], "wire-model", "generation", "unary"),
        Performance {
            sample_count: 25,
            latency_ms: 80.0,
            throughput: Some(15.0),
            observed_at: now,
        },
    );
    inputs.performance.insert(
        performance_key(&ids[1], "wire-model", "generation", "unary"),
        Performance {
            sample_count: 25,
            latency_ms: 12.0,
            throughput: Some(45.0),
            observed_at: now,
        },
    );
    inputs
}

#[test]
fn adaptive_strategies_price_latency_throughput_and_unhealthy() -> TestResult {
    let (snap, slug, ids) = planning_fixture();
    let view = snap.compiled_view()?;
    let now = Utc::now();
    let inputs = build_adaptive_inputs(&ids, now);

    let price_prefs = Preferences {
        strategy: Some(STRATEGY_PRICE.to_owned()),
        ..Preferences::default()
    };
    let price_plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            inputs: Some(&inputs),
            preferences: Some(&price_prefs),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert_eq!(price_plan.attempts[0].provider_id, ids[1]);
    assert_eq!(price_plan.attempts[2].provider_id, ids[2]);

    let latency_prefs = Preferences {
        strategy: Some(STRATEGY_LATENCY.to_owned()),
        ..Preferences::default()
    };
    let latency_plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            inputs: Some(&inputs),
            preferences: Some(&latency_prefs),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert_eq!(latency_plan.attempts[0].provider_id, ids[1]);

    let stale_plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            inputs: Some(&inputs),
            preferences: Some(&latency_prefs),
            now: Some(now + ChronoDuration::seconds(61)),
            ..Options::default()
        },
    )?;
    assert!(stale_plan.decisions.iter().all(|d| d.performance.is_none()));

    let tput_prefs = Preferences {
        strategy: Some(STRATEGY_THROUGHPUT.to_owned()),
        ..Preferences::default()
    };
    let tput_plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            inputs: Some(&inputs),
            preferences: Some(&tput_prefs),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert_eq!(tput_plan.attempts[0].provider_id, ids[1]);

    let unhealthy_fn = |pid: &str| pid == ids[1];
    let degraded = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            inputs: Some(&inputs),
            preferences: Some(&latency_prefs),
            unhealthy: Some(&unhealthy_fn),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert_eq!(degraded.attempts[2].provider_id, ids[1]);
    Ok(())
}

#[test]
fn bounded_cost_strategy_orders_by_cost_bound() -> TestResult {
    let (snap, slug, ids) = planning_fixture();
    let view = snap.compiled_view()?;
    let now = Utc::now();
    let bounded_prefs = Preferences {
        strategy: Some(STRATEGY_BOUNDED_COST.to_owned()),
        ..Preferences::default()
    };
    let c0 = Decimal::from_str("0.05")?;
    let c1 = Decimal::from_str("0.01")?;
    let worst = |provider: &Provider,
                 _target: &Target,
                 _price: Option<&RoutingPrice>,
                 _disc: Option<&olp_routing::RoutingDiscount>| {
        if provider.id == ids[0] {
            Some(CostBound {
                cost: c0,
                input_tokens: Some(100),
                output_tokens: Some(50),
            })
        } else if provider.id == ids[1] {
            Some(CostBound {
                cost: c1,
                input_tokens: Some(100),
                output_tokens: Some(50),
            })
        } else {
            None
        }
    };
    let bounded_plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            preferences: Some(&bounded_prefs),
            worst_cost: Some(&worst),
            now: Some(now),
            ..Options::default()
        },
    )?;
    assert_eq!(bounded_plan.attempts[0].provider_id, ids[1]);
    assert_eq!(bounded_plan.attempts[1].provider_id, ids[0]);
    assert_eq!(bounded_plan.attempts[2].provider_id, ids[2]);
    Ok(())
}

struct MockSupply(SupplyState);
impl SupplyReader for MockSupply {
    fn read_supply(&self, _query: &SupplyQuery) -> Option<SupplyState> {
        Some(self.0.clone())
    }
}

#[test]
fn capacity_supply_headroom_and_slot_eligibility() -> TestResult {
    let (mut snap, slug, ids) = planning_fixture();
    snap.routes
        .get_mut(&slug)
        .ok_or("missing route")?
        .behavior
        .budget = Some(CostLimits {
        daily_cost_limit: Some("10.00".to_owned()),
        monthly_cost_limit: None,
    });
    let view = snap.compiled_view()?;
    let slot0 = view.find_provider(&ids[0]).ok_or("p0")?.slots[0].id.clone();
    let slot1 = view.find_provider(&ids[1]).ok_or("p1")?.slots[0].id.clone();
    let cred2 = view.find_provider(&ids[2]).ok_or("p2")?.slots[0]
        .credential_id
        .clone()
        .ok_or("cred2")?;

    let mut headroom = HashMap::new();
    headroom.insert(
        SlotModel {
            slot: slot0,
            model: "wire-model".to_owned(),
        },
        0.2,
    );
    headroom.insert(
        SlotModel {
            slot: slot1,
            model: "wire-model".to_owned(),
        },
        0.9,
    );
    let route_id = view.find_route(&slug).ok_or("route")?.id.clone();
    let reader = MockSupply(SupplyState {
        headroom,
        spend: HashMap::from([(route_id.clone(), Spend::Available)]),
    });
    let elig = |cid: &str| {
        if cid == cred2 {
            Eligibility::Lapsed
        } else {
            Eligibility::Eligible
        }
    };
    let cap_prefs = Preferences {
        strategy: Some(STRATEGY_CAPACITY.to_owned()),
        ..Preferences::default()
    };
    let plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            preferences: Some(&cap_prefs),
            check_slots: true,
            credential_eligibility: Some(&elig),
            supply: Some(&reader),
            ..Options::default()
        },
    )?;
    assert_eq!(plan.attempts.len(), 2);
    assert_eq!(plan.attempts[0].provider_id, ids[1]);
    let lapsed = plan
        .decisions
        .iter()
        .find(|d| d.provider_id == ids[2])
        .ok_or("lapsed decision")?;
    assert_eq!(lapsed.reason.as_deref(), Some("credential_lapsed"));

    let exhausted_reader = MockSupply(SupplyState {
        headroom: HashMap::new(),
        spend: HashMap::from([(route_id, Spend::Exhausted)]),
    });
    let exhausted = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            supply: Some(&exhausted_reader),
            ..Options::default()
        },
    )?;
    assert!(exhausted.attempts.is_empty());
    assert_eq!(exhausted.conditions(), vec![FALLBACK_BUDGET.to_owned()]);
    Ok(())
}

#[test]
fn selectors_route_walk_shadow_and_graph_validation() -> TestResult {
    let (mut snap, slug, ids) = planning_fixture();
    let route = snap.routes.get_mut(&slug).ok_or("missing route")?;
    route.targets[0].tags = vec!["fast".to_owned()];
    route.targets[2].shadow = Some(Shadow { sample_rate: 1.0 });
    route.behavior.selectors = vec![Selector {
        id: "prefer-fast".to_owned(),
        when: Predicate {
            max_input_tokens: Some(500),
            ..Predicate::default()
        },
        tags: vec!["fast".to_owned()],
        route: String::new(),
    }];
    route.behavior.fallbacks = vec![Fallback {
        route: "backup".to_owned(),
        on: vec![
            FALLBACK_EXHAUSTED.to_owned(),
            FALLBACK_CONTEXT_WINDOW.to_owned(),
        ],
    }];

    let view = snap.compiled_view()?;
    let features = Features {
        operation: "generation".to_owned(),
        input_tokens: 100,
        ..Features::default()
    };
    let eval_fn = |_s: &Selector| PredicateResult::default();
    let plan = select(
        &view,
        &slug,
        "generation",
        "openai",
        "unary",
        b"seed",
        &Options {
            features: Some(&features),
            evaluate: Some(&eval_fn),
            mirror: Some(b"mirror-seed"),
            ..Options::default()
        },
    )?;
    assert_eq!(plan.selected(), Some("prefer-fast"));
    assert_eq!(plan.attempts.len(), 1);
    assert_eq!(plan.attempts[0].provider_id, ids[0]);
    assert_eq!(plan.shadows.len(), 1);
    assert_eq!(plan.shadows[0].provider_id, ids[2]);

    let walk = RouteWalk::new(view.find_route(&slug).ok_or("route")?.clone())
        .failed(&[FALLBACK_EXHAUSTED.to_owned()]);
    assert!(walk.may_leave());
    let (_walk2, step) = walk.next_step();
    let step = step.ok_or("next fallback step")?;
    assert_eq!(step.from, slug);
    assert_eq!(step.route, "backup");

    let mut cyclic = snap.clone();
    let mut second = cyclic.routes[&slug].clone();
    second.id = Uuid::now_v7().to_string();
    second.routing_id.clone_from(&second.id);
    "backup".clone_into(&mut second.slug);
    second.behavior.selectors.clear();
    second.behavior.fallbacks = vec![Fallback {
        route: slug.clone(),
        on: vec![FALLBACK_EXHAUSTED.to_owned()],
    }];
    cyclic.routes.insert("backup".to_owned(), second);
    assert!(cyclic.compile().is_err(), "cycle in route graph must fail");
    Ok(())
}

#[test]
fn shared_quota_and_passthrough_rules() -> TestResult {
    assert_eq!(
        shared_token_quota_group_id("proj-1", "tier-a"),
        "12a2868f-bc80-5623-9cbf-9d6feb66a7c8"
    );
    let q = SharedTokenQuota {
        model: "gpt-4o".to_owned(),
        group: "tier-a".to_owned(),
        tokens_per_minute: 1000,
    };
    q.validate("q")?;

    let pt = PassthroughConfig {
        dialect: "custom-api".to_owned(),
        methods: vec!["POST".to_owned()],
        paths: vec!["/v1/widgets/*".to_owned()],
        query: vec!["limit".to_owned()],
        headers: vec!["X-Custom-Trace".to_owned()],
        acknowledge_opaque_unmetered: true,
    };
    pt.validate()?;
    assert!(pt.matches("POST", "/v1/widgets/abc")?);
    assert!(!pt.matches("GET", "/v1/widgets/abc")?);
    assert!(normalize_passthrough_path("/v1/widgets/%2e%2e").is_err());
    assert!(normalize_passthrough_path("/v1/widgets/%252e%252e").is_err());
    assert!(hop_by_hop_or_credential_header("Authorization"));
    assert!(hop_by_hop_or_credential_header("x-olp-attribution"));
    assert!(!hop_by_hop_or_credential_header("X-Custom-Trace"));
    assert_eq!(PASSTHROUGH_OPERATION, "passthrough");
    Ok(())
}

#[test]
fn mcp_code_mode_and_route_capabilities() -> TestResult {
    let (mut snap, slug, _ids) = planning_fixture();
    let project_id = Uuid::now_v7().to_string();
    let server_id = Uuid::now_v7().to_string();
    let server_rev = Uuid::now_v7().to_string();
    let digest = "a".repeat(64);
    snap.mcp_servers.push(McpServer {
        delegation: None,
        stdio: None,
        oauth: None,
        id: server_id.clone(),
        project_id: project_id.clone(),
        revision_id: server_rev.clone(),
        endpoint: "https://mcp.example.com".to_owned(),
        transport: McpTransport::default(),
        protocol_version: "2025-03-26".to_owned(),
        digest: digest.clone(),
        credential_id: None,
        unit_price: Some("0.01".to_owned()),
        tool_prices: BTreeMap::new(),
        calls_per_minute: 60,
        max_concurrency: 8,
        per_key_calls_per_minute: 30,
        per_key_max_concurrency: 4,
        tools: vec![McpTool {
            name: "search".to_owned(),
            description: "Search docs".to_owned(),
            input_schema: json!({
                "type": "object",
                "properties": { "q": { "type": "string" } },
                "required": ["q"]
            }),
        }],
    });
    let pub_rev_id = Uuid::now_v7().to_string();
    let mut rev = AgentRevision {
        id: pub_rev_id.clone(),
        publication_id: Uuid::now_v7().to_string(),
        project_id: project_id.clone(),
        kind: "toolset".to_owned(),
        digest: String::new(),
        current: true,
        labels: Vec::new(),
        definition: AgentDraft {
            name: "docs-toolset".to_owned(),
            project_id: project_id.clone(),
            prompt: None,
            toolset: Some(AgentToolset {
                tools: vec![AgentTool {
                    server_id: server_id.clone(),
                    revision_id: server_rev,
                    name: "search".to_owned(),
                    alias: olp_domain::ids::tool_alias(&server_id, "search"),
                    catalog_digest: digest,
                    classification: "read_only".to_owned(),
                }],
            }),
            agent: None,
        },
    };
    rev.digest = rev.definition.digest();
    snap.agent_publications.push(rev);

    let view = snap.compiled_view()?;
    let resolution = view.mcp_toolset(&pub_rev_id).ok_or("compiled toolset")?;
    assert_eq!(resolution.tools.len(), 1);
    resolution.tools[0].validate_arguments(br#"{"q":"hello"}"#)?;
    assert!(resolution.tools[0].validate_arguments(b"{}").is_err());

    let caps = effective_capabilities(&view, view.find_route(&slug).ok_or("route")?);
    assert_eq!(
        caps.operation_support.get("generation").map(String::as_str),
        Some("guaranteed")
    );
    Ok(())
}

#[test]
fn code_mode_translation_and_model_providers() -> TestResult {
    let (mut snap, _slug, _ids) = planning_fixture();
    let project_id = Uuid::now_v7().to_string();
    let code_rev_id = Uuid::now_v7().to_string();
    let code_route = CodeRoute {
        id: Uuid::now_v7().to_string(),
        project_id,
        slug: "coding".to_owned(),
        pool_id: Uuid::now_v7().to_string(),
        models: vec!["gpt-5".to_owned()],
        enabled: true,
        revision_id: code_rev_id.clone(),
        revision: 1,
        published_at: Some(Utc::now()),
        messages_to_codex: true,
        ..CodeRoute::default()
    };
    snap.code_routes
        .insert("coding".to_owned(), code_route.clone());
    snap.code_connections.insert(
        format!("{code_rev_id}:codex-1"),
        Configuration {
            identity: ProviderIdentity {
                kind: "plugin".to_owned(),
                auth_mode: "grant".to_owned(),
                profile_id: "codex-subscription".to_owned(),
                ..ProviderIdentity::default()
            },
            ..Configuration::default()
        },
    );

    let view = snap.compiled_view()?;
    assert!(view.has_code_adapters(&code_route));
    assert_eq!(
        view.code_providers(&code_route, "v1/messages", CodeTransport::Http),
        vec!["codex-1".to_owned()]
    );
    assert_eq!(
        view.code_model_providers(&code_route, "responses", "gpt-5", CodeTransport::WebSocket),
        vec!["codex-1".to_owned()]
    );
    Ok(())
}
