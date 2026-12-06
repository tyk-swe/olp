use olp_cache::{
    CacheBypassReason, CacheEligibility, CacheEligibilityInput, CacheError, CacheResult,
    ResponseStorability, encode_document, encode_vector_le, evaluate_eligibility,
    frame_fits_max_entry, is_storable_response, prompt_cache_key, resolve_scope, response_headers,
    semantic_input, validate_vector,
};
use olp_domain::cache::{Controls, Policy};
use olp_domain::oif::{Document, Limits, parse_json_str};

fn parse_doc(raw: &str) -> Document {
    match parse_json_str(raw, Limits::default()) {
        Ok(doc) => doc,
        Err(err) => panic!("parse_json_str failed for {raw}: {err}"),
    }
}

fn encoded_str(raw: &str) -> String {
    match String::from_utf8(encode_document(&parse_doc(raw))) {
        Ok(s) => s,
        Err(err) => panic!("invalid utf8 from encode_document: {err}"),
    }
}

fn base_policy() -> Policy {
    Policy {
        mode: "exact".to_owned(),
        ttl_seconds: 60,
        ..Policy::default()
    }
}

fn base_input<'a>(policy: &'a Policy, doc: &'a Document) -> CacheEligibilityInput<'a> {
    CacheEligibilityInput {
        workflow_active: false,
        prompt_template_active: false,
        is_completions_family: false,
        is_responses_family: false,
        operation_cache_eligible: true,
        operation: "generation",
        streaming: false,
        route_policy: Some(policy),
        cache_directives: "",
        internal_origin: false,
        forbid_response_cache: false,
        has_task_capability: false,
        has_caller_credential: false,
        provider_state_enabled: false,
        allow_provider_state: false,
        has_retained_resources: false,
        has_continuation: false,
        attempts_count: 1,
        cache_backend_available: true,
        has_input_mask_guardrail: false,
        guardrail_blocked: false,
        document: Some(doc),
    }
}

#[test]
fn encode_document_matches_only_semantically_identical_requests() {
    let request = r#"{"model":"m","messages":[{"role":"user","content":"a/b é"}],"temperature":1}"#;
    let want = encoded_str(request);
    for same in [
        r#"{ "temperature" : 1, "messages" : [ { "content" : "a/b é", "role" : "user" } ], "model" : "m" }"#,
        r#"{"model":"m","messages":[{"role":"user","content":"a\/b é"}],"temperature":1}"#,
    ] {
        assert_eq!(encoded_str(same), want, "expected same encoding for {same}");
    }
    for different in [
        r#"{"model":"m","messages":[{"role":"user","content":"a/b é"}],"temperature":1.0}"#,
        r#"{"model":"m","messages":[{"role":"user","content":"a/b é"}],"temperature":"1"}"#,
        r#"{"model":"m","messages":[{"role":"user","content":"A/b é"}],"temperature":1}"#,
        r#"{"model":"m","messages":[{"role":"user","content":"a/b é"},{"role":"user","content":"a/b é"}],"temperature":1}"#,
        r#"{"model":"m","messages":[{"role":"user","content":"a/b é"}],"temperature":1,"stream":null}"#,
        r#"{"model":"m","messages":[{"content":"user","role":"a/b é"}],"temperature":1}"#,
    ] {
        assert_ne!(
            encoded_str(different),
            want,
            "{different} must not collide with {request}"
        );
    }
    assert_ne!(encoded_str(r#"{"a":[1,2]}"#), encoded_str(r#"{"a":[12]}"#));
}

#[test]
fn validate_vector_rejects_empty_zero_non_finite_and_oversized() {
    assert!(validate_vector(&[0.0, -0.5, 3.0]).is_ok());
    assert_eq!(encode_vector_le(&[1.0_f32]), 1.0_f32.to_le_bytes().to_vec());

    let oversized = vec![1.0_f32; 65_537];
    for (name, vec) in [
        ("empty", Vec::new()),
        ("zero", vec![0.0, 0.0, 0.0]),
        ("nan", vec![1.0, f32::NAN]),
        ("neg_inf", vec![1.0, f32::NEG_INFINITY]),
        ("oversized", oversized),
    ] {
        assert!(
            validate_vector(&vec).is_err(),
            "{name} vector should be rejected"
        );
    }
}

#[test]
fn eligibility_enforces_caller_and_policy_bypass_guards() {
    let policy = base_policy();
    let clean_doc = parse_doc(r#"{"model":"m","messages":[{"role":"user","content":"hi"}]}"#);

    let eligible = evaluate_eligibility(&base_input(&policy, &clean_doc));
    assert!(matches!(eligible, Ok(CacheEligibility::Eligible { .. })));

    let mut invalid_ctrl = base_input(&policy, &clean_doc);
    invalid_ctrl.cache_directives = "bogus=1";
    assert!(matches!(
        evaluate_eligibility(&invalid_ctrl),
        Err(CacheError::InvalidControl(_))
    ));

    let mut workflow = base_input(&policy, &clean_doc);
    workflow.workflow_active = true;
    assert_eq!(
        evaluate_eligibility(&workflow).ok(),
        Some(CacheEligibility::NotApplicable)
    );

    let mut no_store = base_input(&policy, &clean_doc);
    no_store.cache_directives = "no-store";
    assert!(matches!(
        evaluate_eligibility(&no_store),
        Ok(CacheEligibility::Bypass {
            reason: CacheBypassReason::NoStore,
            ..
        })
    ));

    let mut masked = base_input(&policy, &clean_doc);
    masked.has_input_mask_guardrail = true;
    assert!(matches!(
        evaluate_eligibility(&masked),
        Ok(CacheEligibility::Bypass {
            reason: CacheBypassReason::InputMaskGuardrail,
            ..
        })
    ));

    let mut blocked = base_input(&policy, &clean_doc);
    blocked.guardrail_blocked = true;
    assert!(matches!(
        evaluate_eligibility(&blocked),
        Ok(CacheEligibility::Bypass {
            reason: CacheBypassReason::GuardrailBlocked,
            ..
        })
    ));

    let mut caller_cred = base_input(&policy, &clean_doc);
    caller_cred.has_caller_credential = true;
    assert!(matches!(
        evaluate_eligibility(&caller_cred),
        Ok(CacheEligibility::Bypass {
            reason: CacheBypassReason::CallerCredential,
            ..
        })
    ));

    let mut bypass_stream_policy = base_policy();
    bypass_stream_policy.streaming = "bypass".to_owned();
    let mut streaming_req = base_input(&bypass_stream_policy, &clean_doc);
    streaming_req.streaming = true;
    assert!(matches!(
        evaluate_eligibility(&streaming_req),
        Ok(CacheEligibility::Bypass {
            reason: CacheBypassReason::StreamingBypass,
            ..
        })
    ));
}

#[test]
fn eligibility_enforces_document_stateful_media_and_responses_store_guards() {
    let policy = base_policy();
    let clean_doc = parse_doc(r#"{"model":"m","messages":[{"role":"user","content":"hi"}]}"#);

    for (raw, want_reason) in [
        (
            r#"{"previous_response_id":"resp_1","input":"hi"}"#,
            CacheBypassReason::StatefulReference,
        ),
        (
            r#"{"store":true,"messages":[{"role":"user","content":"hi"}]}"#,
            CacheBypassReason::RetentionRequested,
        ),
        (
            r#"{"background":true,"input":"hi"}"#,
            CacheBypassReason::RetentionRequested,
        ),
        (
            r#"{"n":2,"messages":[{"role":"user","content":"hi"}]}"#,
            CacheBypassReason::MultipleCandidates,
        ),
        (
            r#"{"generationConfig":{"candidateCount":3},"contents":[]}"#,
            CacheBypassReason::MultipleCandidates,
        ),
        (
            r#"{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}"#,
            CacheBypassReason::MediaOrFileReference,
        ),
        (
            r#"{"messages":[{"role":"user","content":[{"type":"input_file","file_id":"f_1"}]}]}"#,
            CacheBypassReason::MediaOrFileReference,
        ),
    ] {
        let doc = parse_doc(raw);
        let res = evaluate_eligibility(&base_input(&policy, &doc));
        assert!(
            matches!(res, Ok(CacheEligibility::Bypass { reason, .. }) if reason == want_reason),
            "expected {want_reason:?} for {raw}, got {res:?}"
        );
    }

    let mut resp_implicit = base_input(&policy, &clean_doc);
    resp_implicit.is_responses_family = true;
    resp_implicit.allow_provider_state = true;
    assert!(matches!(
        evaluate_eligibility(&resp_implicit),
        Ok(CacheEligibility::Bypass {
            reason: CacheBypassReason::ResponsesStoreNotExplicitFalse,
            ..
        })
    ));

    let resp_explicit_doc = parse_doc(r#"{"store":false,"input":"hello"}"#);
    let mut resp_explicit = base_input(&policy, &resp_explicit_doc);
    resp_explicit.is_responses_family = true;
    resp_explicit.allow_provider_state = true;
    assert!(matches!(
        evaluate_eligibility(&resp_explicit),
        Ok(CacheEligibility::Eligible { .. })
    ));
}

#[test]
fn semantic_input_extracts_final_user_text_and_respects_tools_and_multiturn() {
    let single = parse_doc(
        r#"{"model":"m","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"what is rust?"}]}"#,
    );
    let Some(extracted) = semantic_input(&single, false) else {
        panic!("expected semantic input for single-turn chat");
    };
    assert_eq!(extracted.query, "what is rust?");
    assert!(!String::from_utf8_lossy(&extracted.settings).contains("what is rust?"));

    let with_tools = parse_doc(
        r#"{"model":"m","tools":[{"type":"function"}],"messages":[{"role":"user","content":"hi"}]}"#,
    );
    assert!(semantic_input(&with_tools, false).is_none());
    assert!(semantic_input(&with_tools, true).is_some());

    let multiturn = parse_doc(
        r#"{"messages":[{"role":"user","content":"q1"},{"role":"assistant","content":"a1"},{"role":"user","content":"q2"}]}"#,
    );
    assert!(semantic_input(&multiturn, false).is_none());
    let Some(multi) = semantic_input(&multiturn, true) else {
        panic!("expected semantic input when allow_multiturn=true");
    };
    assert_eq!(multi.query, "q2");

    let responses_scalar = parse_doc(r#"{"model":"m","input":"explain caching","store":false}"#);
    let Some(scalar) = semantic_input(&responses_scalar, false) else {
        panic!("expected semantic input for scalar input");
    };
    assert_eq!(scalar.query, "explain caching");
}

#[test]
fn scope_isolation_prompt_key_storability_and_headers() {
    assert_eq!(resolve_scope("key", "p1", "r1", "k1"), "k1");
    assert_eq!(resolve_scope("project", "p1", "r1", "k1"), "p1");
    assert_eq!(resolve_scope("route", "p1", "r1", "k1"), "r1");
    assert_eq!(resolve_scope("", "p1", "r1", "k1"), "k1");

    let k1 = prompt_cache_key("proj", "key-1", "sess-a");
    let k2 = prompt_cache_key("proj", "key-2", "sess-a");
    assert_eq!(k1.len(), 64);
    assert_ne!(k1, k2);

    let check = ResponseStorability {
        status: 200,
        is_success: true,
        target_matches: true,
        usage_complete: true,
        has_usage: true,
        is_moderation: false,
        has_payload: true,
    };
    assert!(is_storable_response(&check, &Controls::default()));
    assert!(!is_storable_response(
        &check,
        &Controls {
            no_store: true,
            ..Controls::default()
        }
    ));
    assert!(frame_fits_max_entry(100, 2, 164));
    assert!(!frame_fits_max_entry(100, 2, 163));

    assert_eq!(
        response_headers(CacheResult::SemanticHit, true, 12),
        vec![
            ("X-OLP-Cache", "semantic-hit".to_owned()),
            ("Age", "12".to_owned()),
        ]
    );
    assert_eq!(
        response_headers(CacheResult::Miss, false, 0),
        vec![("X-OLP-Cache", "miss".to_owned())]
    );
}
