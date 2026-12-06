use chrono::{Duration, Utc};
use olp_domain::oif::{Limits, parse_json};
use olp_platform::secrets::AuthKey;
use olp_protocols::wire::LineOperation;
use olp_resources::batches::{
    BatchAdapter, BatchBinding, BatchCursor, BatchError, BatchIntent, BatchResult, BatchSettlement,
    BatchState, BatchSubmission, BatchSurface, BatchWindow, CursorPhase, MAX_BATCH_BYTES,
    MAX_LINE_BYTES, ResultCounts, ResultKind, UpstreamSnapshot, adopted_expected,
    build_batch_request_body, build_result_event, close_decision, compute_gap, custom_id_digest,
    error_backoff, file_metadata, hash_jsonl_lines, parse_result_line, poll_backoff,
    read_result_pages, translate_batch_lines, validate_create_batch_request,
};
use olp_usage::{AttemptUsage, Event, UsageEvidence, UsageQuantities, WIRE_VERSION};
use serde_json::{Value, json};
use uuid::Uuid;

fn sample_event_template(policy_json: Option<Value>) -> Event {
    let now = Utc::now().to_rfc3339();
    let provider_id = Uuid::now_v7().to_string();
    let mut routing = json!({
        "provider_revision_id": Uuid::now_v7().to_string(),
        "credential_slot_id": Uuid::now_v7().to_string(),
        "credential_version_id": Uuid::now_v7().to_string()
    });
    if let Some(p) = policy_json {
        routing["policy"] = p;
    }
    let attempt = json!({
        "id": Uuid::now_v7().to_string(),
        "ordinal": 1,
        "provider_id": provider_id,
        "upstream_model": "gpt-4.1-mini",
        "started_at": now,
        "completed_at": now,
        "status_code": 200,
        "error_class": null,
        "committed": true,
        "latency_ms": 0,
        "first_byte_ms": null,
        "routing": routing
    });
    let mut map = serde_json::Map::new();
    for (k, v) in [
        ("version", Value::from(WIRE_VERSION)),
        ("event_id", Value::String(Uuid::now_v7().to_string())),
        ("request_id", Value::String(Uuid::now_v7().to_string())),
        (
            "runtime_generation_id",
            Value::String(Uuid::now_v7().to_string()),
        ),
        ("trace_id", Value::String(String::new())),
        ("end_user_digest", Value::String(String::new())),
        ("api_key_id", Value::String(Uuid::now_v7().to_string())),
        ("origin", Value::String("batch_settlement".to_owned())),
        (
            "parent_request_id",
            Value::String(Uuid::now_v7().to_string()),
        ),
        ("budget_group_id", Value::Null),
        ("provider_id", Value::String(provider_id)),
        ("route_slug", Value::String("batch-route".to_owned())),
        ("upstream_model", Value::String("gpt-4.1-mini".to_owned())),
        ("operation", Value::String("generation".to_owned())),
        ("surface", Value::String("openai".to_owned())),
        ("request_started_at", Value::String(now.clone())),
        ("request_completed_at", Value::String(now.clone())),
        ("observed_at", Value::String(now)),
        ("status_code", Value::from(200)),
        ("error_class", Value::Null),
        ("committed", Value::Bool(true)),
        ("latency_ms", Value::from(0)),
        ("first_byte_ms", Value::Null),
        ("batch", Value::Bool(true)),
        ("usage_complete", Value::Bool(true)),
        ("unpriced", Value::Bool(false)),
        ("payload_captured", Value::Bool(false)),
        ("attempts", Value::Array(vec![attempt])),
    ] {
        map.insert(k.to_owned(), v);
    }
    for null_field in [
        "input_tokens",
        "output_tokens",
        "cached_input_tokens",
        "cache_write_input_tokens",
        "cache_write_5m_input_tokens",
        "cache_write_1h_input_tokens",
        "audio_input_tokens",
        "cached_audio_input_tokens",
        "audio_output_tokens",
        "image_input_tokens",
        "cached_image_input_tokens",
        "image_output_tokens",
        "media_units",
    ] {
        map.insert(null_field.to_owned(), Value::Null);
    }
    match serde_json::from_value(Value::Object(map)) {
        Ok(ev) => ev,
        Err(err) => panic!("sample_event_template failed: {err}"),
    }
}

#[test]
fn create_batch_validation_and_jsonl_translation() {
    let ok_req = json!({
        "input_file_id": "file_123",
        "endpoint": "/v1/chat/completions",
        "completion_window": "24h"
    });
    assert!(validate_create_batch_request(ok_req.to_string().as_bytes()).is_ok());

    let bad_window = json!({
        "input_file_id": "file_123",
        "endpoint": "/v1/chat/completions",
        "completion_window": "1h"
    });
    assert!(validate_create_batch_request(bad_window.to_string().as_bytes()).is_err());

    let auth = AuthKey::new(b"01234567890123456789012345678901", "inst-1");
    let lines = concat!(
        r#"{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"batch-route","messages":[{"role":"user","content":"hi"}]}}"#,
        "\n",
        r#"{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"batch-route","messages":[{"role":"user","content":"bye"}]}}"#,
        "\n"
    );
    let (translated, manifest) = match translate_batch_lines(
        lines.as_bytes(),
        BatchAdapter::OpenAi,
        "batch-route",
        "gpt-4.1-mini",
        "gpt-4.1-mini-2025",
        |id| custom_id_digest(&auth, id),
    ) {
        Ok(pair) => pair,
        Err(err) => panic!("translate_batch_lines failed: {err}"),
    };
    assert_eq!(manifest.line_count, 2);
    assert_eq!(manifest.endpoint, "/v1/chat/completions");
    assert_eq!(manifest.line_operation, "generation");
    assert!(manifest.usable(BatchAdapter::OpenAi));
    assert!(String::from_utf8_lossy(&translated).contains("gpt-4.1-mini-2025"));

    let dup_lines = concat!(
        r#"{"custom_id":"same","method":"POST","url":"/v1/chat/completions","body":{"model":"batch-route"}}"#,
        "\n",
        r#"{"custom_id":"same","method":"POST","url":"/v1/chat/completions","body":{"model":"batch-route"}}"#,
        "\n"
    );
    assert!(
        translate_batch_lines(
            dup_lines.as_bytes(),
            BatchAdapter::OpenAi,
            "batch-route",
            "gpt-4.1-mini",
            "gpt-4.1-mini",
            |id| custom_id_digest(&auth, id),
        )
        .is_err()
    );

    let long_id = "a".repeat(65);
    let together_line = format!(
        r#"{{"custom_id":"{long_id}","method":"POST","url":"/v1/chat/completions","body":{{"model":"batch-route"}}}}"#
    );
    assert!(
        translate_batch_lines(
            together_line.as_bytes(),
            BatchAdapter::Together,
            "batch-route",
            "m",
            "m",
            |id| custom_id_digest(&auth, id),
        )
        .is_err()
    );
}

#[test]
fn managed_batch_request_body_and_file_metadata() {
    let ok_req = json!({
        "input_file_id": "file_123",
        "endpoint": "/v1/chat/completions",
        "completion_window": "24h"
    });
    let manifest = olp_resources::batches::BatchManifest {
        adapter: Some(BatchAdapter::GeminiManaged),
        endpoint: "/v1/chat/completions".to_owned(),
        line_operation: "generation".to_owned(),
        line_count: 2,
        manifest_digest: "abc".to_owned(),
    };
    let doc = match parse_json(ok_req.to_string().as_bytes(), Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    let window = BatchWindow {
        label: "24h".to_owned(),
        length: Duration::hours(24),
    };
    let gemini_body = match build_batch_request_body(
        &doc,
        BatchAdapter::GeminiManaged,
        "/v1/chat/completions",
        &window,
        "files/abc",
        "gemini-2.5-pro",
        &manifest,
        Uuid::now_v7(),
    ) {
        Ok(b) => b,
        Err(err) => panic!("build_batch_request_body failed: {err}"),
    };
    let gemini_val: Value = serde_json::from_slice(&gemini_body).unwrap_or(Value::Null);
    assert_eq!(
        gemini_val["batch"]["input_config"]["file_name"],
        "files/abc"
    );

    let together_meta = match file_metadata(
        &json!({}),
        br#"{"bytes":128,"created_at":1700000000,"filename":"in.jsonl","purpose":"batch-api"}"#,
        BatchAdapter::Together,
        Some(&manifest),
        "input",
    ) {
        Ok(v) => v,
        Err(err) => panic!("file_metadata failed: {err}"),
    };
    assert_eq!(together_meta["provider_file"]["purpose"], "batch");
}

#[test]
fn result_line_parsing_and_resumable_paging_with_prefix_verification() {
    let chat_line = json!({
        "custom_id": "req-1",
        "response": {
            "status_code": 200,
            "body": {
                "id": "chatcmpl-1",
                "object": "chat.completion",
                "model": "gpt-4.1-mini",
                "choices": [{ "index": 0, "message": { "role": "assistant", "content": "ok" }, "finish_reason": "stop" }],
                "usage": { "prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15 }
            }
        }
    });
    let parsed = match parse_result_line(
        chat_line.to_string().as_bytes(),
        "/v1/chat/completions",
        false,
    ) {
        Ok(r) => r,
        Err(err) => panic!("parse_result_line chat failed: {err}"),
    };
    assert_eq!(parsed.kind, ResultKind::Succeeded);
    assert_eq!(parsed.usage.quantities.input_tokens, Some(10));
    assert_eq!(parsed.usage.quantities.output_tokens, Some(5));

    let expired_line = json!({
        "custom_id": "req-2",
        "error": { "code": "batch_expired", "message": "expired" }
    });
    let expired = match parse_result_line(
        expired_line.to_string().as_bytes(),
        "/v1/chat/completions",
        true,
    ) {
        Ok(r) => r,
        Err(err) => panic!("parse_result_line expired failed: {err}"),
    };
    assert_eq!(expired.kind, ResultKind::Expired);
    assert_eq!(expired.error_class, "batch_expired");

    let stream = format!("{chat_line}\n{expired_line}\n");
    let mut committed = Vec::new();
    let (cursor, bytes, full_hash) = match read_result_pages(
        stream.as_bytes(),
        &BatchCursor::default(),
        "file-out-1",
        CursorPhase::Output,
        |line, _| parse_result_line(line, "/v1/chat/completions", false),
        |page, _cur| {
            committed.extend_from_slice(page);
            Ok(())
        },
        MAX_BATCH_BYTES,
    ) {
        Ok(r) => r,
        Err(err) => panic!("read_result_pages failed: {err}"),
    };
    assert_eq!(committed.len(), 2);
    assert_eq!(cursor.line, 2);
    assert_eq!(bytes, stream.len());

    let (rehashed, hashed_len) = match hash_jsonl_lines(stream.as_bytes(), MAX_BATCH_BYTES) {
        Ok(h) => h,
        Err(err) => panic!("hash_jsonl_lines failed: {err}"),
    };
    assert_eq!(rehashed, full_hash);
    assert_eq!(hashed_len, stream.len());

    let tampered_stream = format!("{expired_line}\n{chat_line}\n");
    let conflict = read_result_pages(
        tampered_stream.as_bytes(),
        &cursor,
        "file-out-1",
        CursorPhase::Output,
        |line, _| parse_result_line(line, "/v1/chat/completions", false),
        |_, _| Ok(()),
        MAX_BATCH_BYTES,
    );
    assert!(matches!(conflict, Err(BatchError::CursorConflict)));

    let huge_line = "x".repeat(MAX_LINE_BYTES + 16);
    assert!(matches!(
        hash_jsonl_lines(huge_line.as_bytes(), MAX_BATCH_BYTES),
        Err(BatchError::LineTooLarge)
    ));
}

#[test]
fn close_decision_backoff_and_deterministic_result_events() {
    let now = Utc::now();
    let future = now + Duration::hours(1);
    let past = now - Duration::seconds(1);

    let mut counts = ResultCounts::default();
    counts.0.insert(ResultKind::Succeeded, 3);
    assert_eq!(compute_gap(Some(5), &counts), 2);
    assert_eq!(compute_gap(None, &counts), 1);

    let settled = close_decision(Some(3), &counts, false, false, now, future);
    assert_eq!(settled.state, BatchState::Settled);
    assert_eq!(settled.gap, 0);

    let active = close_decision(Some(5), &counts, false, false, now, future);
    assert_eq!(active.state, BatchState::Active);

    let shortfall = close_decision(Some(5), &counts, false, true, now, future);
    assert_eq!(shortfall.state, BatchState::Uncertain);
    assert_eq!(shortfall.gap, 2);

    let conflict_hold = close_decision(Some(5), &counts, true, false, now, future);
    assert_eq!(conflict_hold.state, BatchState::Conflict);

    let conflict_expired = close_decision(Some(5), &counts, true, false, now, past);
    assert_eq!(conflict_expired.state, BatchState::Uncertain);
    assert_eq!(conflict_expired.gap, 2);

    assert_eq!(poll_backoff(1), Duration::seconds(30));
    assert_eq!(poll_backoff(20), Duration::seconds(600));
    assert_eq!(error_backoff(1), Duration::seconds(5));
    assert_eq!(error_backoff(20), Duration::seconds(300));
}

#[test]
fn deterministic_result_events_and_adopted_expected() {
    let now = Utc::now();
    let future = now + Duration::hours(1);
    let template = sample_event_template(Some(json!({"batch_aggregate_pricing_uncertain": false})));
    let resource_id = Uuid::now_v7();
    let digest = [0xAB_u8; 32];
    let result = BatchResult {
        custom_id: "req-1".to_owned(),
        kind: ResultKind::Aggregate,
        status_code: Some(200),
        usage: AttemptUsage {
            quantities: UsageQuantities {
                input_tokens: Some(100),
                output_tokens: Some(50),
                batch: true,
                ..UsageQuantities::default()
            },
            evidence: UsageEvidence::ObservedComplete,
            deferred: false,
        },
        error_class: String::new(),
        evidence: b"{}".to_vec(),
    };
    let ev1 = match build_result_event(&template, resource_id, &digest, &result, now) {
        Ok(e) => e,
        Err(err) => panic!("build_result_event failed: {err}"),
    };
    let ev2 = match build_result_event(&template, resource_id, &digest, &result, now) {
        Ok(e) => e,
        Err(err) => panic!("build_result_event 2 failed: {err}"),
    };
    assert_eq!(ev1.event_id, ev2.event_id);
    assert!(ev1.usage_complete);

    let uncertain_template = sample_event_template(None);
    let ev_uncertain =
        match build_result_event(&uncertain_template, resource_id, &digest, &result, now) {
            Ok(e) => e,
            Err(err) => panic!("build_result_event uncertain failed: {err}"),
        };
    assert!(!ev_uncertain.usage_complete);

    let settlement = BatchSettlement {
        intent: BatchIntent {
            resource_id,
            adapter: BatchAdapter::OpenAi,
            binding: BatchBinding {
                kind: "batch".to_owned(),
                api_key_id: template.api_key_id.clone(),
                route_slug: "batch-route".to_owned(),
                route_revision_id: Uuid::now_v7().to_string(),
                provider_id: Uuid::now_v7().to_string(),
                provider_revision_id: Uuid::now_v7().to_string(),
                target_id: Uuid::now_v7().to_string(),
                slot_id: Uuid::now_v7().to_string(),
                credential_id: None,
            },
            surface: BatchSurface::OpenAi,
            submission_digest: vec![1; 32],
            line_operation: LineOperation::Generation,
            template,
            expected_results: None,
            submission: BatchSubmission::Anthropic {},
            creator_deadline: future,
            close_after: future,
        },
        claim_id: Uuid::now_v7(),
        upstream_id: "batch_up_1".to_owned(),
        state: BatchState::Active,
        cursor: BatchCursor::default(),
        attempts: 1,
        created_at: now,
    };
    let non_terminal_zero = UpstreamSnapshot {
        id: "batch_up_1".to_owned(),
        status: "in_progress".to_owned(),
        endpoint: "/v1/chat/completions".to_owned(),
        input_file_id: "file_1".to_owned(),
        output_file_id: String::new(),
        error_file_id: String::new(),
        expected: Some(0),
        created_at: now,
        body: Vec::new(),
        terminal: false,
    };
    assert_eq!(adopted_expected(&settlement, &non_terminal_zero), None);
}
