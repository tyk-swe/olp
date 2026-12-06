use std::collections::BTreeMap;

use chrono::{DateTime, Duration, Utc};
use olp_usage::event::lifecycle::{
    AccountingEvent, DecodeAccountingError, GenerationState, HttpAttemptCompletion, HttpCompletion,
    PendingGeneration, decode_cursor, encode_cursor,
};
use olp_usage::event::validate::{
    ProviderUsage, consistent_usage, observed_attempt_usage, parse_wire_decimal, validate,
};
use olp_usage::event::wire::decode;
use olp_usage::event::{
    Attempt, AttemptUsage, CacheLookupReason, ClientState, EstimateProvenance, Event,
    InputEstimate, Origin, Routing, UsageEvidence, UsageQuantities, WIRE_VERSION, encode,
};

type TestResult = Result<(), Box<dyn std::error::Error>>;

const EVENT_ID: &str = "0198a8c0-0000-7000-8000-000000000001";
const REQUEST_ID: &str = "0198a8c0-0000-7000-8000-000000000002";
const GEN_ID: &str = "0198a8c0-0000-7000-8000-000000000003";
const KEY_ID: &str = "0198a8c0-0000-7000-8000-000000000004";
const PROVIDER_ID: &str = "0198a8c0-0000-7000-8000-000000000005";
const ATTEMPT_ID: &str = "0198a8c0-0000-7000-8000-000000000006";
const PROVIDER_REV_ID: &str = "0198a8c0-0000-7000-8000-000000000007";
const AGENT_ID: &str = "0198a8c0-0000-7000-8000-000000000008";

fn ts(secs: i64) -> DateTime<Utc> {
    DateTime::from_timestamp(1_760_000_000 + secs, 0).unwrap_or_else(Utc::now)
}

fn sample_usage() -> AttemptUsage {
    AttemptUsage {
        quantities: UsageQuantities {
            input_tokens: Some(1_000),
            output_tokens: Some(400),
            cached_input_tokens: Some(250),
            cache_write_input_tokens: Some(100),
            cache_write_5m_input_tokens: Some(60),
            cache_write_1h_input_tokens: Some(40),
            audio_input_tokens: Some(120),
            cached_audio_input_tokens: Some(50),
            audio_output_tokens: Some(80),
            image_input_tokens: Some(90),
            cached_image_input_tokens: Some(30),
            image_output_tokens: Some(20),
            tool_calls: BTreeMap::from([("web_search".to_owned(), 2)]),
            ..UsageQuantities::default()
        },
        evidence: UsageEvidence::ObservedComplete,
        deferred: false,
    }
}

fn sample_attempt(
    usage: AttemptUsage,
    started: DateTime<Utc>,
    completed: DateTime<Utc>,
) -> Attempt {
    Attempt {
        execution: None,
        guardrail_decisions: Vec::new(),
        routing: Some(Routing {
            prompt: None,
            cache: None,
            budget_exempt: false,
            credential_source: "operator".to_owned(),
            interaction: None,
            policy: None,
            mode: Some("unary".to_owned()),
            first_output_ms: None,
            streamed_output_tokens: None,
            credential_slot_id: None,
            credential_version_id: None,
            provider_revision_id: PROVIDER_REV_ID.to_owned(),
            pricing_revision_id: None,
            leg: None,
            selector: None,
            retry: None,
            budgets: Vec::new(),
            baseline: None,
        }),
        id: ATTEMPT_ID.to_owned(),
        ordinal: 1,
        provider_id: PROVIDER_ID.to_owned(),
        provider_request_id: "req_abc123".to_owned(),
        upstream_model: "gpt-4o".to_owned(),
        started_at: started,
        completed_at: completed,
        status_code: Some(200),
        error_class: None,
        committed: true,
        latency_ms: 1_900,
        first_byte_ms: Some(120),
        usage: Some(usage),
        input_estimate: Some(InputEstimate {
            tokens: 980,
            provenance: EstimateProvenance::Tokenizer,
        }),
        model_family: "gpt_4o".to_owned(),
    }
}

fn sample_event() -> Event {
    let usage = sample_usage();
    let started = ts(0);
    let completed = ts(2);
    Event {
        training_tokens: None,
        storage_byte_seconds: None,
        cache_token_seconds: None,
        container_sessions: BTreeMap::new(),
        trace_id: "0123456789abcdef0123456789abcdef".to_owned(),
        cache_lookup_reason: Some(CacheLookupReason::Refresh),
        cache_result: "miss".to_owned(),
        evaluator_guardrail_id: None,
        budget_boundary: String::new(),
        version: WIRE_VERSION,
        event_id: EVENT_ID.to_owned(),
        request_id: REQUEST_ID.to_owned(),
        runtime_generation_id: GEN_ID.to_owned(),
        end_user_digest: String::new(),
        api_key_id: KEY_ID.to_owned(),
        agent_principal_id: String::new(),
        member_principal_id: String::new(),
        delegation_pair_digest: String::new(),
        attribution: BTreeMap::from([("team".to_owned(), "core".to_owned())]),
        origin: Origin::Caller,
        parent_request_id: None,
        guardrail_decisions: Vec::new(),
        budget_group_id: None,
        provider_id: Some(PROVIDER_ID.to_owned()),
        route_slug: "chat-default".to_owned(),
        upstream_model: Some("gpt-4o".to_owned()),
        operation: "generation".to_owned(),
        surface: "openai".to_owned(),
        request_started_at: started,
        request_completed_at: completed,
        http_outcome_pending: false,
        observed_at: completed,
        status_code: Some(200),
        error_class: None,
        committed: true,
        latency_ms: 2_000,
        first_byte_ms: Some(150),
        input_tokens: usage.quantities.input_tokens,
        output_tokens: usage.quantities.output_tokens,
        cached_input_tokens: usage.quantities.cached_input_tokens,
        cache_write_input_tokens: usage.quantities.cache_write_input_tokens,
        cache_write_5m_input_tokens: usage.quantities.cache_write_5m_input_tokens,
        cache_write_1h_input_tokens: usage.quantities.cache_write_1h_input_tokens,
        audio_input_tokens: usage.quantities.audio_input_tokens,
        cached_audio_input_tokens: usage.quantities.cached_audio_input_tokens,
        audio_output_tokens: usage.quantities.audio_output_tokens,
        image_input_tokens: usage.quantities.image_input_tokens,
        cached_image_input_tokens: usage.quantities.cached_image_input_tokens,
        image_output_tokens: usage.quantities.image_output_tokens,
        media_units: None,
        tool_calls: usage.quantities.tool_calls.clone(),
        batch: false,
        usage_complete: true,
        unpriced: false,
        payload_captured: false,
        attempts: vec![sample_attempt(usage, started, completed)],
    }
}

#[test]
fn wire_encode_decode_and_accounting_event_round_trip() -> TestResult {
    let event = sample_event();
    let encoded = encode(&event)?;
    let decoded = decode(&encoded)?;
    assert_eq!(decoded.version, WIRE_VERSION);
    assert_eq!(decoded.event_id, EVENT_ID);
    assert_eq!(decoded.request_id, REQUEST_ID);
    assert_eq!(decoded.input_tokens, Some(1_000));
    assert_eq!(decoded.tool_calls.get("web_search"), Some(&2));
    assert_eq!(decoded.attempts.len(), 1);
    assert_eq!(
        decoded.attempts[0]
            .usage
            .as_ref()
            .map(|u| u.quantities.cache_write_5m_input_tokens),
        Some(Some(60))
    );

    let accepted = AccountingEvent::new(&event)?;
    let redecoded = AccountingEvent::decode(accepted.payload())?;
    assert_eq!(accepted.digest(), redecoded.digest());
    assert_eq!(redecoded.event().event_id, EVENT_ID);
    Ok(())
}

#[test]
fn wire_decode_rejects_unsupported_version_and_contract_violations() -> TestResult {
    let bad_ver = br#"{"version":99}"#;
    assert!(matches!(
        AccountingEvent::decode(bad_ver),
        Err(DecodeAccountingError::UnsupportedVersion(99))
    ));

    let mut bad_cache = sample_event();
    bad_cache.cache_result = "hit".to_owned();
    bad_cache.cache_lookup_reason = Some(CacheLookupReason::Refresh);
    assert!(validate(&bad_cache).is_err());

    let mut bad_boundary = sample_event();
    bad_boundary.budget_boundary = "api_key".to_owned();
    assert!(decode(&encode(&bad_boundary)?).is_err());

    let mut bad_keyless = sample_event();
    bad_keyless.origin = Origin::Probe;
    assert!(decode(&encode(&bad_keyless)?).is_err());

    let mut bad_delegation = sample_event();
    bad_delegation.agent_principal_id = AGENT_ID.to_owned();
    bad_delegation.delegation_pair_digest = "not-64-hex".to_owned();
    assert!(decode(&encode(&bad_delegation)?).is_err());
    Ok(())
}

#[test]
fn usage_evidence_five_state_flags_and_dimensions() {
    for (obs, comp, unc, expected) in [
        (false, true, false, UsageEvidence::UnobservedComplete),
        (false, false, true, UsageEvidence::UnobservedUncertain),
        (true, true, false, UsageEvidence::ObservedComplete),
        (true, false, false, UsageEvidence::ObservedIncomplete),
        (
            true,
            false,
            true,
            UsageEvidence::ObservedIncompleteUncertain,
        ),
    ] {
        let ev = UsageEvidence::from_flags(obs, comp, unc);
        assert_eq!(ev, expected);
        assert_eq!(ev.observed(), obs);
        assert_eq!(ev.complete(), comp);
        assert_eq!(ev.uncertain(), unc);
    }

    let mut bad = sample_usage();
    bad.quantities.cache_write_5m_input_tokens = Some(70);
    bad.quantities.cache_write_1h_input_tokens = Some(50);
    assert!(!consistent_usage(&bad));

    let mut bad_out = sample_usage();
    bad_out.quantities.audio_output_tokens = Some(350);
    bad_out.quantities.image_output_tokens = Some(100);
    assert!(!consistent_usage(&bad_out));

    assert_eq!(parse_wire_decimal("12.345678"), Ok(false));
    assert_eq!(parse_wire_decimal("-0.000001"), Ok(true));
    assert_eq!(parse_wire_decimal("-0.0"), Ok(false));
    assert!(parse_wire_decimal("1.1234567").is_err());
    assert!(parse_wire_decimal("1234567890123456789").is_err());
}

#[test]
fn observed_attempt_usage_handles_embeddings_retained_and_inconsistent_shares() {
    let missing = observed_attempt_usage(None, true, "generation");
    assert_eq!(missing.evidence, UsageEvidence::UnobservedUncertain);

    let emb = observed_attempt_usage(
        Some(&ProviderUsage {
            input_tokens: 42,
            output_tokens: 99,
            ..ProviderUsage::default()
        }),
        true,
        "embeddings",
    );
    assert_eq!(emb.quantities.input_tokens, Some(42));
    assert_eq!(emb.quantities.output_tokens, None);
    assert_eq!(emb.evidence, UsageEvidence::ObservedComplete);

    let retained_empty =
        observed_attempt_usage(Some(&ProviderUsage::default()), true, "vector_store");
    assert_eq!(retained_empty.quantities.input_tokens, None);
    assert_eq!(retained_empty.quantities.output_tokens, None);

    let inconsistent = observed_attempt_usage(
        Some(&ProviderUsage {
            input_tokens: 10,
            output_tokens: 5,
            audio_input_tokens: Some(50),
            ..ProviderUsage::default()
        }),
        true,
        "generation",
    );
    assert_eq!(inconsistent.quantities.audio_input_tokens, None);
    assert_eq!(inconsistent.evidence, UsageEvidence::ObservedIncomplete);
}

#[test]
fn pending_generation_enforces_snapshot_domination_and_http_completion() -> TestResult {
    let mut ev = sample_event();
    ev.http_outcome_pending = true;
    ev.request_completed_at = ev.request_started_at;
    ev.status_code = None;
    ev.committed = false;
    ev.latency_ms = 0;
    ev.first_byte_ms = None;
    ev.attempts[0].completed_at = ev.attempts[0].started_at;
    ev.attempts[0].status_code = None;
    ev.attempts[0].committed = false;
    ev.attempts[0].latency_ms = 0;
    ev.attempts[0].first_byte_ms = None;
    if let Some(ref mut u) = ev.attempts[0].usage {
        u.deferred = true;
    }

    let pending = PendingGeneration::decode(&encode(&ev)?)?;
    let stronger = AttemptUsage {
        quantities: UsageQuantities {
            input_tokens: Some(1_100),
            output_tokens: Some(450),
            cached_input_tokens: Some(250),
            cache_write_input_tokens: Some(100),
            cache_write_5m_input_tokens: Some(60),
            cache_write_1h_input_tokens: Some(40),
            audio_input_tokens: Some(120),
            cached_audio_input_tokens: Some(50),
            audio_output_tokens: Some(80),
            image_input_tokens: Some(90),
            cached_image_input_tokens: Some(30),
            image_output_tokens: Some(20),
            tool_calls: BTreeMap::from([("web_search".to_owned(), 2)]),
            ..UsageQuantities::default()
        },
        evidence: UsageEvidence::ObservedComplete,
        deferred: false,
    };
    // Regressive update keeps the stronger previous snapshot and marks evidence unsettled
    let mut regressive = stronger.clone();
    regressive.quantities.output_tokens = Some(100);
    let kept = pending.observe(regressive, GenerationState::Pending)?;
    let kept_ev = kept.accounting_event(ts(4), GenerationState::Pending)?;
    assert_eq!(kept_ev.event().output_tokens, Some(400));
    assert!(!kept_ev.event().usage_complete);

    let updated = pending.observe(stronger, GenerationState::Terminal)?;
    let finalized = updated.accounting_event(ts(5), GenerationState::Terminal)?;
    assert_eq!(finalized.event().output_tokens, Some(450));

    let completion = HttpCompletion {
        event_id: EVENT_ID.to_owned(),
        request_id: REQUEST_ID.to_owned(),
        request_started_at: ts(0),
        api_key_id: KEY_ID.to_owned(),
        completed_at: ts(6),
        status_code: Some(200),
        error_class: None,
        latency_ms: 6_000,
        first_byte_ms: Some(120),
        budget_boundary: String::new(),
        payload_captured: false,
        attempt: HttpAttemptCompletion {
            id: ATTEMPT_ID.to_owned(),
            ordinal: 1,
            provider_id: PROVIDER_ID.to_owned(),
            upstream_model: "gpt-4o".to_owned(),
            started_at: ts(0),
            completed_at: ts(6),
            status_code: Some(200),
            error_class: None,
            committed: true,
            latency_ms: 5_900,
            first_byte_ms: Some(120),
            client_state: Some(ClientState::Terminal),
        },
    };
    completion.validate()?;
    let completed = updated.complete_http(&completion)?;
    // Idempotent replay of exact same completion succeeds
    let _ = completed.complete_http(&completion)?;
    // Conflicting completion is rejected
    let mut conflict = completion.clone();
    conflict.status_code = Some(500);
    assert!(completed.complete_http(&conflict).is_err());

    let mut invalid_completion = completion;
    invalid_completion.completed_at = ts(0) - Duration::seconds(1);
    assert!(invalid_completion.validate().is_err());
    Ok(())
}

#[test]
fn cursor_round_trip_and_tamper_rejection() -> TestResult {
    let at = ts(123);
    let encoded = encode_cursor(at, EVENT_ID);
    let decoded = decode_cursor(&encoded)?;
    assert_eq!(decoded.at, at);
    assert_eq!(decoded.id, EVENT_ID);
    assert!(decode_cursor("not-valid-base64!!!").is_err());
    assert!(decode_cursor("dG9rZW4td2l0aG91dC1waXBl").is_err());
    Ok(())
}
