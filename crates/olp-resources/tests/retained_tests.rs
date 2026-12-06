use std::collections::BTreeMap;

use chrono::{DateTime, Duration, Utc};
use olp_domain::oif::{Limits, parse_json};
use olp_domain::retained::Endpoint;
use olp_platform::secrets::KeyRing;
use olp_protocols::wire::WireFormat;
use olp_resources::retained::{
    CONTINUATION_LIFETIME_SECS, DURABLE_CONTRACT_VERSION, DURABLE_LIFETIME_SECS,
    INTERACTION_CONTRACT, KIND_CONTINUATION, KIND_FILE, KIND_INTERACTION, KIND_RESPONSE,
    KIND_STRICT_BATCH, KIND_STRICT_FILE, MAX_CONTINUATION_BYTES, METADATA_LIMIT, Resource,
    ResourceError, RetainedEvidenceLine, RetainedObservation, SealedHandleClaims, TenantBoundary,
    batch_update_regresses, correlate_adoption, enrich_retained, local_id,
    normalize_retained_evidence, observe_retained, observe_retained_expiry,
    open_continuation_handle, parse_local_id, poll_path, prepare_resource_for_put,
    references_in_request, retained_observation_digest, seal_continuation_handle, submission_id,
    validate_contract_at, validate_durable_at, validate_interaction_contract, validate_submission,
};
use olp_usage::{AttemptUsage, UsageEvidence, UsageQuantities};
use serde_json::json;
use uuid::Uuid;

fn test_keyring(active: i32, versions: &[(i32, u8)]) -> KeyRing {
    let entries: Vec<(i32, [u8; 32])> = versions.iter().map(|&(v, byte)| (v, [byte; 32])).collect();
    match KeyRing::from_raw_keys(active, &entries) {
        Ok(ring) => ring,
        Err(err) => panic!("keyring setup failed: {err}"),
    }
}

fn sample_resource(kind: &str, now: DateTime<Utc>) -> Resource {
    let id = Uuid::now_v7();
    Resource {
        id: local_id(kind, id),
        uuid: id,
        kind: kind.to_owned(),
        api_key_id: Uuid::now_v7().to_string(),
        route_slug: "prod-route".to_owned(),
        provider_id: Uuid::now_v7().to_string(),
        provider_revision_id: Uuid::now_v7().to_string(),
        route_revision_id: Uuid::now_v7().to_string(),
        target_id: Uuid::now_v7().to_string(),
        slot_id: Uuid::now_v7().to_string(),
        credential_id: Some(Uuid::now_v7().to_string()),
        upstream_id: "upstream-1".to_owned(),
        state: "running".to_owned(),
        metadata: json!({
            "upstream_model": "gpt-4.1",
            "serving_model": "gpt-4.1"
        }),
        expires_at: Some(now + Duration::hours(1)),
        created_at: now - Duration::minutes(10),
        updated_at: now - Duration::minutes(1),
        mutation_version: 0,
        contract_version: None,
        parent_id: None,
        submission_id: None,
        retained_accounting: None,
    }
}

fn stub_endpoint(kind: &'static str, action: &'static str, identity: &'static str) -> Endpoint {
    Endpoint {
        operation: "fine_tuning",
        surface: "openai",
        kind,
        identity,
        collection: "jobs",
        providers: &["openai"],
        metered: true,
        action,
        method: "GET",
        pattern: String::new(),
        ancestors: Vec::new(),
    }
}

#[test]
fn continuation_handle_sealing_rotation_tamper_and_tenant_isolation() {
    let now = Utc::now();
    let ring_v1 = test_keyring(1, &[(1, 0x11)]);
    let ring_v2 = test_keyring(2, &[(1, 0x11), (2, 0x22)]);
    let boundary = TenantBoundary::new(
        Some("org-alpha".to_owned()),
        Some("proj-1".to_owned()),
        "key-1",
    );
    let claims = SealedHandleClaims {
        resource_id: Uuid::now_v7(),
        kind: KIND_CONTINUATION.to_owned(),
        boundary: boundary.clone(),
        contract_version: "responses-v1".to_owned(),
        expires_at: now + Duration::hours(2),
        payload: br#"{"cursor":"abc"}"#.to_vec(),
    };

    let sealed = match seal_continuation_handle(&ring_v1, "inst-a", &claims, now) {
        Ok(s) => s,
        Err(err) => panic!("seal failed: {err}"),
    };
    assert_eq!(sealed.key_version, 1);
    assert!(sealed.token.starts_with("olpc1."));

    let opened = match open_continuation_handle(
        &ring_v2,
        "inst-a",
        &sealed.token,
        &boundary,
        Some(KIND_CONTINUATION),
        now + Duration::minutes(5),
    ) {
        Ok(c) => c,
        Err(err) => panic!("open after key rotation failed: {err}"),
    };
    assert_eq!(opened, claims);

    let wrong_org = TenantBoundary::new(
        Some("org-beta".to_owned()),
        Some("proj-1".to_owned()),
        "key-1",
    );
    assert!(matches!(
        open_continuation_handle(&ring_v2, "inst-a", &sealed.token, &wrong_org, None, now),
        Err(ResourceError::TenantBoundaryViolation)
    ));

    let wrong_project = TenantBoundary::new(
        Some("org-alpha".to_owned()),
        Some("proj-2".to_owned()),
        "key-1",
    );
    assert!(matches!(
        open_continuation_handle(&ring_v2, "inst-a", &sealed.token, &wrong_project, None, now),
        Err(ResourceError::TenantBoundaryViolation)
    ));

    let wrong_key = TenantBoundary::new(
        Some("org-alpha".to_owned()),
        Some("proj-1".to_owned()),
        "key-2",
    );
    assert!(matches!(
        open_continuation_handle(&ring_v2, "inst-a", &sealed.token, &wrong_key, None, now),
        Err(ResourceError::TenantBoundaryViolation)
    ));

    assert!(matches!(
        open_continuation_handle(&ring_v2, "inst-other", &sealed.token, &boundary, None, now),
        Err(ResourceError::Secret(_))
    ));

    let mut tampered = sealed.token.clone().into_bytes();
    let last = tampered.len() - 1;
    tampered[last] = if tampered[last] == b'A' { b'B' } else { b'A' };
    let tampered_str = String::from_utf8_lossy(&tampered);
    assert!(
        open_continuation_handle(&ring_v2, "inst-a", &tampered_str, &boundary, None, now).is_err()
    );

    assert!(matches!(
        open_continuation_handle(
            &ring_v2,
            "inst-a",
            &sealed.token,
            &boundary,
            Some(KIND_FILE),
            now,
        ),
        Err(ResourceError::ContractUnavailable)
    ));

    assert!(matches!(
        open_continuation_handle(
            &ring_v2,
            "inst-a",
            &sealed.token,
            &boundary,
            None,
            now + Duration::hours(3),
        ),
        Err(ResourceError::Expired)
    ));

    let mut oversized = claims;
    oversized.payload = vec![0_u8; MAX_CONTINUATION_BYTES + 1];
    assert!(matches!(
        seal_continuation_handle(&ring_v1, "inst-a", &oversized, now),
        Err(ResourceError::PayloadTooLarge)
    ));
}

#[test]
fn local_id_and_submission_window_validation() {
    let id = Uuid::now_v7();
    for kind in [
        KIND_FILE,
        KIND_CONTINUATION,
        KIND_STRICT_BATCH,
        "fine_tuning_job",
        "context_cache",
        "vector_store",
    ] {
        let local = local_id(kind, id);
        let (parsed_kind, parsed_id) = match parse_local_id(&local) {
            Ok(pair) => pair,
            Err(err) => panic!("parse_local_id failed for {kind}: {err}"),
        };
        assert_eq!(parsed_kind, kind);
        assert_eq!(parsed_id, id);
    }
    assert!(matches!(
        parse_local_id("unknown_00000000000000000000000000000001"),
        Err(ResourceError::NotFound)
    ));
    assert!(matches!(
        parse_local_id(&local_id(KIND_FILE, Uuid::nil())),
        Err(ResourceError::NotFound)
    ));
    assert!(matches!(
        parse_local_id("file_short"),
        Err(ResourceError::NotFound)
    ));

    let now = Utc::now();
    let valid_sub = submission_id(now - Duration::minutes(5), id);
    assert!(validate_submission(&valid_sub, now).is_ok());

    let too_old = submission_id(now - Duration::minutes(16), id);
    assert!(matches!(
        validate_submission(&too_old, now),
        Err(ResourceError::InvalidSubmission)
    ));

    let too_future = submission_id(now + Duration::minutes(6), id);
    assert!(matches!(
        validate_submission(&too_future, now),
        Err(ResourceError::InvalidSubmission)
    ));

    let nil_sub = submission_id(now, Uuid::nil());
    assert!(matches!(
        validate_submission(&nil_sub, now),
        Err(ResourceError::InvalidSubmission)
    ));
}

#[test]
fn contract_validators_and_batch_stage_monotonicity() {
    let now = Utc::now();
    let mut cont = sample_resource(KIND_CONTINUATION, now);
    cont.contract_version = Some("v1".to_owned());
    cont.expires_at = Some(now + Duration::seconds(CONTINUATION_LIFETIME_SECS));
    assert!(validate_contract_at(true, &cont, b"ok", now).is_ok());
    assert!(matches!(
        validate_contract_at(false, &cont, b"ok", now),
        Err(ResourceError::ContractUnavailable)
    ));
    assert!(matches!(
        validate_contract_at(true, &cont, b"", now),
        Err(ResourceError::PayloadTooLarge)
    ));

    let mut durable = sample_resource(KIND_STRICT_FILE, now);
    durable.contract_version = Some(DURABLE_CONTRACT_VERSION.to_owned());
    durable.expires_at = Some(now + Duration::seconds(DURABLE_LIFETIME_SECS));
    assert!(validate_durable_at(true, &durable, b"payload", now).is_ok());
    durable.expires_at = Some(now + Duration::seconds(DURABLE_LIFETIME_SECS + 10));
    assert!(matches!(
        validate_durable_at(true, &durable, b"payload", now),
        Err(ResourceError::ContractUnavailable)
    ));

    let mut interaction = sample_resource(KIND_INTERACTION, now);
    interaction.contract_version = Some(INTERACTION_CONTRACT.to_owned());
    interaction.state = "in_progress".to_owned();
    assert!(validate_interaction_contract(true, &interaction, "inter_123", now).is_ok());
    interaction.state = "bogus".to_owned();
    assert!(matches!(
        validate_interaction_contract(true, &interaction, "inter_123", now),
        Err(ResourceError::ContractUnavailable)
    ));

    assert!(!batch_update_regresses(
        KIND_STRICT_BATCH,
        "validating",
        "in_progress"
    ));
    assert!(!batch_update_regresses(
        KIND_STRICT_BATCH,
        "in_progress",
        "completed"
    ));
    assert!(batch_update_regresses(
        KIND_STRICT_BATCH,
        "in_progress",
        "validating"
    ));
    assert!(batch_update_regresses(
        KIND_STRICT_BATCH,
        "completed",
        "completed"
    ));
    assert!(!batch_update_regresses(
        KIND_FILE,
        "completed",
        "validating"
    ));
}

#[test]
fn prepare_resource_for_put_enforces_bounds_and_pending_usage_expiry() {
    let now = Utc::now();
    let mut res = sample_resource(KIND_RESPONSE, now);
    res.expires_at = None;
    res.metadata = json!({ "pending_usage": { "id": "p1" } });
    let prepared = match prepare_resource_for_put(&res, now) {
        Ok(p) => p,
        Err(err) => panic!("prepare failed: {err}"),
    };
    assert_eq!(
        prepared.expires_at,
        Some(now + Duration::seconds(CONTINUATION_LIFETIME_SECS))
    );

    let mut strict = sample_resource(KIND_STRICT_BATCH, now);
    assert!(matches!(
        prepare_resource_for_put(&strict, now),
        Err(ResourceError::ContractUnavailable)
    ));
    strict.kind = KIND_FILE.to_owned();
    strict.target_id.clear();
    assert!(matches!(
        prepare_resource_for_put(&strict, now),
        Err(ResourceError::ContractUnavailable)
    ));

    let mut huge = sample_resource(KIND_FILE, now);
    huge.metadata = json!({ "blob": "x".repeat(METADATA_LIMIT + 100) });
    assert!(matches!(
        prepare_resource_for_put(&huge, now),
        Err(ResourceError::MetadataTooLarge)
    ));
}

#[test]
fn retained_enrichment_and_fine_tuning_observation() {
    let now = Utc::now();
    let start_ts = (now - Duration::seconds(120)).timestamp();
    let finish_ts = (now - Duration::seconds(20)).timestamp();
    let ft = sample_resource("fine_tuning_job", now);
    let ep = stub_endpoint("fine_tuning_job", "get", "id");
    let raw = json!({
        "id": "ftjob-1",
        "status": "succeeded",
        "created_at": start_ts,
        "finished_at": finish_ts,
        "trained_tokens": 42000
    });
    let doc = match parse_json(raw.to_string().as_bytes(), Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    let enriched = match enrich_retained(&ft, &ep, &doc, now) {
        Ok(r) => r,
        Err(err) => panic!("enrich_retained failed: {err}"),
    };
    assert_eq!(enriched.state, "succeeded");
    let obs = match observe_retained(&enriched, &ep, &doc, now) {
        Ok(o) => o,
        Err(err) => panic!("observe_retained failed: {err}"),
    };
    assert!(obs.remote_terminated);
    assert!(obs.coverage_complete);
    assert_eq!(obs.lines.len(), 1);
    assert_eq!(obs.lines[0].component, "training");
    assert_eq!(obs.lines[0].usage.quantities.training_tokens, Some(42_000));
}

#[test]
fn context_cache_expiry_metering_and_canonical_digest() {
    let now = Utc::now();
    let mut cache = sample_resource("context_cache", now);
    cache.metadata =
        json!({ "upstream_model": "gemini-2.5-pro", "serving_model": "gemini-2.5-pro" });
    let create_time = now - Duration::seconds(100);
    let expire_time = now - Duration::seconds(10);
    let cache_raw = json!({
        "name": "cachedContents/cc1",
        "model": "models/gemini-2.5-pro",
        "createTime": create_time.to_rfc3339(),
        "expireTime": expire_time.to_rfc3339(),
        "usageMetadata": { "totalTokenCount": 500 }
    });
    let cache_doc = match parse_json(cache_raw.to_string().as_bytes(), Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    let cache_ep = stub_endpoint("context_cache", "get", "name");
    let cache_enriched = match enrich_retained(&cache, &cache_ep, &cache_doc, now) {
        Ok(r) => r,
        Err(err) => panic!("enrich cache failed: {err}"),
    };
    let expiry_obs = match observe_retained_expiry(&cache_enriched, now, true) {
        Ok(o) => o,
        Err(err) => panic!("observe_retained_expiry failed: {err}"),
    };
    assert!(expiry_obs.remote_terminated);
    assert!(expiry_obs.coverage_complete);
    assert_eq!(expiry_obs.lines.len(), 1);
    assert_eq!(
        expiry_obs.lines[0]
            .usage
            .quantities
            .cache_token_seconds
            .as_deref(),
        Some("45000")
    );

    let line = RetainedEvidenceLine {
        component: "storage".to_owned(),
        model: "gpt-4.1".to_owned(),
        memory_tier: String::new(),
        start: create_time,
        end: expire_time,
        usage: AttemptUsage {
            quantities: UsageQuantities {
                storage_byte_seconds: Some("1024.5000".to_owned()),
                ..UsageQuantities::default()
            },
            evidence: UsageEvidence::ObservedComplete,
            deferred: true,
        },
    };
    let normalized = match normalize_retained_evidence(&line) {
        Ok(l) => l,
        Err(err) => panic!("normalize_retained_evidence failed: {err}"),
    };
    assert_eq!(
        normalized.usage.quantities.storage_byte_seconds.as_deref(),
        Some("1024.5")
    );

    let obs_a = RetainedObservation {
        lines: vec![normalized.clone()],
        remote_terminated: true,
        coverage_complete: true,
        observed_at: now,
    };
    let obs_b = RetainedObservation {
        lines: vec![normalized],
        remote_terminated: true,
        coverage_complete: true,
        observed_at: now + Duration::seconds(30),
    };
    assert_eq!(
        retained_observation_digest(&obs_a).ok(),
        retained_observation_digest(&obs_b).ok()
    );
}

#[test]
fn request_reference_extraction_and_poll_adoption() {
    let gemini_ok = json!({
        "cachedContent": "context_cache_0193",
        "contents": [{ "parts": [{ "text": "hello" }] }]
    });
    let doc = match parse_json(gemini_ok.to_string().as_bytes(), Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    let refs = match references_in_request(&doc, WireFormat::Gemini) {
        Ok(r) => r,
        Err(err) => panic!("gemini refs failed: {err}"),
    };
    assert_eq!(refs.len(), 1);
    assert_eq!(refs[0].kind, "context_cache");
    assert_eq!(refs[0].pointer, "/cachedContent");

    let gemini_managed_file = json!({
        "contents": [{ "parts": [{ "fileData": { "fileUri": "gs://bucket/doc.pdf" } }] }]
    });
    let bad_doc = match parse_json(
        gemini_managed_file.to_string().as_bytes(),
        Limits::default(),
    ) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    assert!(matches!(
        references_in_request(&bad_doc, WireFormat::Gemini),
        Err(ResourceError::InvalidRetainedMetadata(_))
    ));

    let responses_ok = json!({
        "conversation": { "id": "conv_1" },
        "input": [{ "type": "message", "content": [{ "type": "input_file", "file_id": "file_1" }] }],
        "tools": [{ "type": "file_search", "vector_store_ids": ["vs_1", "vs_2"] }]
    });
    let resp_doc = match parse_json(responses_ok.to_string().as_bytes(), Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    let resp_refs = match references_in_request(&resp_doc, WireFormat::Responses) {
        Ok(r) => r,
        Err(err) => panic!("responses refs failed: {err}"),
    };
    assert_eq!(resp_refs.len(), 4);

    let code_interp = json!({ "tools": [{ "type": "code_interpreter" }] });
    let ci_doc = match parse_json(code_interp.to_string().as_bytes(), Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    assert!(matches!(
        references_in_request(&ci_doc, WireFormat::Responses),
        Err(ResourceError::ContractUnavailable)
    ));

    let (path, ep) = match poll_path("vector_store_file", "file-abc", Some("vs-123")) {
        Ok(p) => p,
        Err(err) => panic!("poll_path failed: {err}"),
    };
    assert_eq!(path, "vector_stores/vs-123/files/file-abc");
    assert_eq!(ep.action, "get");

    let now = Utc::now();
    let candidate = sample_resource("fine_tuning_job", now);
    let mut meta = BTreeMap::new();
    meta.insert("olp_submission_id".to_owned(), candidate.uuid.to_string());
    let payload =
        serde_json::to_vec(&json!({ "id": "ftjob-999", "metadata": meta })).unwrap_or_default();
    let ft_ep = stub_endpoint("fine_tuning_job", "get", "id");
    let adopted = correlate_adoption(&candidate, &ft_ep, "ftjob-999", &payload);
    assert!(adopted.is_some());
    assert!(correlate_adoption(&candidate, &ft_ep, "ftjob-other", &payload).is_none());
}
