use std::collections::BTreeMap;
use std::io::Read;

use chrono::{Duration, Utc};
use olp_connectors::{ConnectorConfig, ConnectorKind};
use olp_domain::media::MediaOperation;
use olp_domain::oif::{Limits, parse_json};
use olp_platform::staging::{MIN_CAPACITY_BYTES, Spool};
use olp_resources::media::{
    CallBody, CallEndpoint, FormField, FormFieldValue, JobCall, JobLifecycle, JobRecord, JobState,
    MediaSpool, Order, ReplyKind, StagedForm, StagedPart, VideoJobResult, can_transition_lifecycle,
    can_transition_state, decode_bedrock_images, decode_image_edit, decode_image_generation,
    decode_image_response, decode_speech, decode_transcription, decode_transcription_json,
    decode_translation, decode_vertex_images, decode_video_create, decode_video_delete_response,
    decode_video_object, encode_image_response, encode_job, encode_request,
    encode_strict_video_object, encode_transcription_json, encode_video_delete_response,
    encode_video_object, is_media_terminal, job_retired, next_terminal, observe_media_usage,
    observe_video_result, refreshable, schedule_next, valid_strict_video_job_source,
    validate_upload_content_type, validate_upload_size, validate_video_content_query,
    validate_video_list_query, video_job_path, write_multipart,
};
use serde_json::{Map, Value, json};
use uuid::Uuid;

fn test_spool() -> (std::path::PathBuf, MediaSpool) {
    let dir = std::env::temp_dir().join(format!("olp-resources-media-{}", Uuid::now_v7()));
    let spool = match Spool::new(&dir, MIN_CAPACITY_BYTES) {
        Ok(s) => s,
        Err(err) => panic!("spool creation failed: {err}"),
    };
    (dir, MediaSpool::new(spool))
}

fn dummy_part(
    spool: &MediaSpool,
    op: MediaOperation,
    filename: &str,
    ct: &str,
) -> (olp_platform::staging::StagedEntry, StagedPart) {
    match spool.stage_upload(
        op,
        filename,
        ct,
        Some(4096),
        b"sample-media-bytes".as_slice(),
    ) {
        Ok(pair) => pair,
        Err(err) => panic!("stage_upload failed: {err}"),
    }
}

#[test]
fn spool_staging_content_type_and_size_caps() {
    let (dir, spool) = test_spool();

    assert!(validate_upload_content_type(MediaOperation::ImageEdit, "image/png").is_ok());
    assert!(validate_upload_content_type(MediaOperation::ImageEdit, "audio/mpeg").is_err());
    assert!(validate_upload_content_type(MediaOperation::Transcription, "audio/wav").is_ok());
    assert!(validate_upload_content_type(MediaOperation::Transcription, "text/plain").is_err());
    assert!(validate_upload_size(100, 100).is_ok());
    assert!(validate_upload_size(101, 100).is_err());

    let (entry, part) = match spool.stage_upload(
        MediaOperation::ImageEdit,
        "photo.png",
        "image/png",
        Some(64),
        b"png-bytes-123".as_slice(),
    ) {
        Ok(p) => p,
        Err(err) => panic!("stage_upload failed: {err}"),
    };
    assert_eq!(part.content_length, 13);

    let mut opened = match spool.open_part(&part.handle) {
        Ok(f) => f,
        Err(err) => panic!("open_part failed: {err}"),
    };
    let mut read_back = Vec::new();
    assert!(opened.file.read_to_end(&mut read_back).is_ok());
    assert_eq!(read_back, b"png-bytes-123");

    let oversized = spool.stage_upload(
        MediaOperation::ImageEdit,
        "big.png",
        "image/png",
        Some(8),
        b"0123456789".as_slice(),
    );
    assert!(matches!(oversized, Err(err) if err.status == 413 && err.code == "media_too_large"));

    let b64_entry = match spool.stage_base64_image("ZmFrZS1wbmc=", 0, Some(64)) {
        Ok(e) => e,
        Err(err) => panic!("stage_base64_image failed: {err}"),
    };
    assert_eq!(b64_entry.artifact().content_length, 8);
    assert!(
        spool
            .stage_base64_image("!!!not-base64!!!", 0, Some(64))
            .is_err()
    );

    drop(entry);
    drop(b64_entry);
    let _ = std::fs::remove_dir_all(dir);
}

#[test]
fn decode_and_encode_media_requests_across_providers() {
    let gen_body = json!({
        "model": "image-route",
        "prompt": "a red kite",
        "n": 2,
        "size": "1024x1024",
        "response_format": "b64_json"
    });
    let req = match decode_image_generation(gen_body.to_string().as_bytes()) {
        Ok(r) => r,
        Err(err) => panic!("decode_image_generation failed: {err}"),
    };
    assert_eq!(req.mode(), "unary");

    let openai_cfg = ConnectorConfig {
        kind: ConnectorKind::OpenAi,
        ..ConnectorConfig::default()
    };
    let call = match encode_request(&req, &openai_cfg, "gpt-image-1") {
        Ok(c) => c,
        Err(err) => panic!("openai encode failed: {err}"),
    };
    assert_eq!(call.method, "POST");
    assert_eq!(call.reply, ReplyKind::Image);

    let vertex_cfg = ConnectorConfig {
        kind: ConnectorKind::VertexAi,
        ..ConnectorConfig::default()
    };
    let v_call = match encode_request(&req, &vertex_cfg, "imagen-3.0-generate-002") {
        Ok(c) => c,
        Err(err) => panic!("vertex encode failed: {err}"),
    };
    assert_eq!(v_call.reply, ReplyKind::VertexImage { expected: 2 });
    assert!(
        matches!(v_call.endpoint, CallEndpoint::Path { ref path, .. } if path.ends_with(":predict"))
    );

    let bedrock_cfg = ConnectorConfig {
        kind: ConnectorKind::Bedrock,
        ..ConnectorConfig::default()
    };
    let titan_call = match encode_request(&req, &bedrock_cfg, "amazon.titan-image-generator-v2:0") {
        Ok(c) => c,
        Err(err) => panic!("titan encode failed: {err}"),
    };
    assert_eq!(titan_call.reply, ReplyKind::BedrockImage { expected: 2 });
    assert!(encode_request(&req, &bedrock_cfg, "stability.sd3-5-large-v1:0").is_err());

    let speech_body =
        json!({ "model": "tts-route", "input": "hello", "voice": "alloy", "speed": 1.25 });
    let speech_req = match decode_speech(speech_body.to_string().as_bytes()) {
        Ok(r) => r,
        Err(err) => panic!("decode_speech failed: {err}"),
    };
    let speech_call = match encode_request(&speech_req, &openai_cfg, "gpt-4o-mini-tts") {
        Ok(c) => c,
        Err(err) => panic!("speech encode failed: {err}"),
    };
    assert_eq!(speech_call.reply, ReplyKind::Audio);
}

#[test]
fn decode_and_encode_multipart_media_requests() {
    let (dir, spool) = test_spool();
    let openai_cfg = ConnectorConfig {
        kind: ConnectorKind::OpenAi,
        ..ConnectorConfig::default()
    };
    let (_img_e, img_part) = dummy_part(&spool, MediaOperation::ImageEdit, "in.png", "image/png");
    let mut edit_form = StagedForm::new(
        vec![
            FormField {
                name: "model".to_owned(),
                value: FormFieldValue::Text("edit-route".to_owned()),
            },
            FormField {
                name: "prompt".to_owned(),
                value: FormFieldValue::Text("add clouds".to_owned()),
            },
            FormField {
                name: "image".to_owned(),
                value: FormFieldValue::File(img_part.clone()),
            },
        ],
        false,
    );
    let edit_req = match decode_image_edit(&mut edit_form) {
        Ok(r) => r,
        Err(err) => panic!("decode_image_edit failed: {err}"),
    };
    let edit_call = match encode_request(&edit_req, &openai_cfg, "gpt-image-1") {
        Ok(c) => c,
        Err(err) => panic!("encode edit failed: {err}"),
    };
    assert!(matches!(edit_call.body, CallBody::Form(_)));

    let (_aud_e, aud_part) = dummy_part(
        &spool,
        MediaOperation::Transcription,
        "clip.wav",
        "audio/wav",
    );
    let mut tr_form = StagedForm::new(
        vec![
            FormField {
                name: "model".to_owned(),
                value: FormFieldValue::Text("stt-route".to_owned()),
            },
            FormField {
                name: "file".to_owned(),
                value: FormFieldValue::File(aud_part.clone()),
            },
            FormField {
                name: "response_format".to_owned(),
                value: FormFieldValue::Text("verbose_json".to_owned()),
            },
            FormField {
                name: "timestamp_granularities[]".to_owned(),
                value: FormFieldValue::Text("word".to_owned()),
            },
        ],
        false,
    );
    assert!(decode_transcription(&mut tr_form).is_ok());

    let mut bad_tl = StagedForm::new(
        vec![
            FormField {
                name: "model".to_owned(),
                value: FormFieldValue::Text("tl-route".to_owned()),
            },
            FormField {
                name: "file".to_owned(),
                value: FormFieldValue::File(aud_part),
            },
            FormField {
                name: "language".to_owned(),
                value: FormFieldValue::Text("en".to_owned()),
            },
        ],
        false,
    );
    assert!(
        matches!(decode_translation(&mut bad_tl), Err(err) if err.code == "unsupported_parameter")
    );
    let _ = std::fs::remove_dir_all(dir);
}

#[test]
fn decode_video_create_and_multipart_serialization() {
    let (dir, spool) = test_spool();
    let (_img_e, img_part) = dummy_part(&spool, MediaOperation::ImageEdit, "in.png", "image/png");
    let mut vid_form = StagedForm::new(
        vec![
            FormField {
                name: "model".to_owned(),
                value: FormFieldValue::Text("video-route".to_owned()),
            },
            FormField {
                name: "prompt".to_owned(),
                value: FormFieldValue::Text("waves crashing".to_owned()),
            },
            FormField {
                name: "seconds".to_owned(),
                value: FormFieldValue::Text("8".to_owned()),
            },
            FormField {
                name: "size".to_owned(),
                value: FormFieldValue::Text("1280x720".to_owned()),
            },
            FormField {
                name: "input_reference".to_owned(),
                value: FormFieldValue::File(img_part),
            },
        ],
        false,
    );
    let vid_req = match decode_video_create(&mut vid_form) {
        Ok(r) => r,
        Err(err) => panic!("decode_video_create failed: {err}"),
    };
    assert_eq!(vid_req.mode(), "async");
    assert_eq!(vid_req.video_seconds(), Some("8"));

    let multipart = write_multipart(
        "olp-boundary",
        &[FormField {
            name: "prompt".to_owned(),
            value: FormFieldValue::Text("hi".to_owned()),
        }],
        |_| Ok(Vec::new()),
    );
    assert!(multipart.is_ok());
    let _ = std::fs::remove_dir_all(dir);
}

#[test]
fn wire_decoders_strict_video_projection_and_usage_observation() {
    let (dir, spool) = test_spool();
    let img_b64 = "aW1nLWRhdGE=";

    let openai_img = json!({
        "created": 1_700_000_000,
        "data": [{ "b64_json": img_b64, "revised_prompt": "revised" }],
        "usage": { "input_tokens": 10, "output_tokens": 20, "total_tokens": 30 }
    });
    let mut entries = Vec::new();
    let decoded = match decode_image_response(openai_img.to_string().as_bytes(), |b64, idx| {
        let entry = spool.stage_base64_image(b64, idx, Some(4096))?;
        let handle = entry.artifact().handle.clone();
        entries.push(entry);
        Ok(handle)
    }) {
        Ok(r) => r,
        Err(err) => panic!("decode_image_response failed: {err}"),
    };
    let (encoded_img, markers) = match encode_image_response(&decoded) {
        Ok(p) => p,
        Err(err) => panic!("encode_image_response failed: {err}"),
    };
    assert_eq!(markers.len(), 1);
    assert!(String::from_utf8_lossy(&encoded_img).contains(&markers[0]));

    let vertex_resp =
        json!({ "predictions": [{ "bytesBase64Encoded": img_b64, "mimeType": "image/png" }] });
    assert!(
        decode_vertex_images(vertex_resp.to_string().as_bytes(), 1, |b64, idx| {
            let entry = spool.stage_base64_image(b64, idx, Some(4096))?;
            let handle = entry.artifact().handle.clone();
            entries.push(entry);
            Ok(handle)
        })
        .is_ok()
    );

    let bedrock_filtered = json!({ "finish_reasons": ["Filter reason: safety"] });
    assert!(matches!(
        decode_bedrock_images(bedrock_filtered.to_string().as_bytes(), 1, |_, _| unreachable!()),
        Err(err) if err.status == 400 && err.code == "content_filter"
    ));

    let transcript_raw = json!({
        "text": "hello world",
        "language": "en",
        "duration": 2.5,
        "segments": [{ "id": 0, "start": 0.0, "end": 2.5, "text": "hello world", "speaker": "A" }],
        "usage": { "type": "tokens", "input_tokens": 15, "output_tokens": 5, "total_tokens": 20 }
    });
    let tr = match decode_transcription_json(transcript_raw.to_string().as_bytes()) {
        Ok(r) => r,
        Err(err) => panic!("decode_transcription_json failed: {err}"),
    };
    assert_eq!(tr.text, "hello world");
    assert!(encode_transcription_json(&tr).is_ok());
    drop(entries);
    let _ = std::fs::remove_dir_all(dir);
}

#[test]
fn strict_video_projection_queries_and_usage_observation() {
    let raw_video = json!({
        "id": "vid_up_1",
        "object": "video",
        "model": "sora-2",
        "status": "in_progress",
        "progress": 50
    });
    let video_bytes = raw_video.to_string().into_bytes();
    let v = match decode_video_object(&video_bytes) {
        Ok(r) => r,
        Err(err) => panic!("decode_video_object failed: {err}"),
    };
    let reencoded = match encode_video_object(&v, "local-id", "video-route") {
        Ok(b) => b,
        Err(err) => panic!("encode_video_object failed: {err}"),
    };
    let parsed: Value = serde_json::from_slice(&reencoded).unwrap_or(Value::Null);
    assert_eq!(parsed["id"], "local-id");
    assert_eq!(parsed["model"], "video-route");

    let doc = match parse_json(&video_bytes, Limits::default()) {
        Ok(d) => d,
        Err(err) => panic!("parse_json failed: {err}"),
    };
    assert!(valid_strict_video_job_source(&doc, "vid_up_1", "sora-2"));
    assert!(!valid_strict_video_job_source(&doc, "vid_other", "sora-2"));
    let strict_bytes = match encode_strict_video_object(&doc, "vid_up_1", "local-id", "video-route")
    {
        Ok(b) => b,
        Err(err) => panic!("encode_strict_video_object failed: {err}"),
    };
    let strict_val: Value = serde_json::from_slice(&strict_bytes).unwrap_or(Value::Null);
    assert_eq!(strict_val["id"], "local-id");
    assert_eq!(strict_val["model"], "video-route");

    let del_raw = json!({ "id": "vid_up_1", "deleted": true });
    let del = match decode_video_delete_response(del_raw.to_string().as_bytes()) {
        Ok(d) => d,
        Err(err) => panic!("decode_video_delete_response failed: {err}"),
    };
    assert!(encode_video_delete_response(&del, "local-id").is_ok());

    assert_eq!(
        video_job_path("vid_123", "content").ok().as_deref(),
        Some("videos/vid_123/content")
    );
    assert!(video_job_path("../escape", "").is_err());
    assert!(
        encode_job(&JobCall::VideoGet {
            id: "vid_123".to_owned()
        })
        .is_ok()
    );

    let usage = observe_media_usage(
        r#"{"usage":{"input_tokens":12,"output_tokens":34,"input_tokens_details":{"cached_tokens":4,"audio_tokens":8}}}"#,
        MediaOperation::Transcription,
    );
    assert_eq!(usage.as_ref().and_then(|u| u.audio_input), Some(8));
    assert!(is_media_terminal("image_generation.completed"));
    assert!(is_media_terminal("transcript.text.done"));
    assert!(!is_media_terminal("image_generation.partial_image"));

    let mut q = BTreeMap::new();
    q.insert("limit".to_owned(), vec!["50".to_owned()]);
    q.insert("order".to_owned(), vec!["asc".to_owned()]);
    let list_q = match validate_video_list_query(&q) {
        Ok(v) => v,
        Err(err) => panic!("validate_video_list_query failed: {err}"),
    };
    assert_eq!(list_q.limit, 50);
    assert_eq!(list_q.order, Order::Ascending);

    let mut cq = BTreeMap::new();
    cq.insert("variant".to_owned(), vec!["thumbnail".to_owned()]);
    assert_eq!(
        validate_video_content_query(&cq).ok().as_deref(),
        Some("thumbnail")
    );
    cq.insert("variant".to_owned(), vec!["invalid".to_owned()]);
    assert!(validate_video_content_query(&cq).is_err());
}

#[test]
fn video_job_state_machine_transitions_and_scheduling() {
    assert!(can_transition_lifecycle(
        JobLifecycle::Creating,
        JobLifecycle::Active
    ));
    assert!(can_transition_lifecycle(
        JobLifecycle::Creating,
        JobLifecycle::CreateAmbiguous
    ));
    assert!(can_transition_lifecycle(
        JobLifecycle::Active,
        JobLifecycle::DeletePending
    ));
    assert!(can_transition_lifecycle(
        JobLifecycle::DeletePending,
        JobLifecycle::Deleted
    ));
    assert!(!can_transition_lifecycle(
        JobLifecycle::Deleted,
        JobLifecycle::Active
    ));
    assert!(!can_transition_lifecycle(
        JobLifecycle::Active,
        JobLifecycle::Creating
    ));

    assert!(can_transition_state(JobState::Queued, JobState::Running));
    assert!(can_transition_state(JobState::Running, JobState::Succeeded));
    assert!(!can_transition_state(JobState::Running, JobState::Queued));
    assert!(!can_transition_state(JobState::Succeeded, JobState::Failed));
    assert!(can_transition_state(
        JobState::Succeeded,
        JobState::Succeeded
    ));

    let now = Utc::now();
    let res = VideoJobResult {
        id: "vid_1".to_owned(),
        route: "video-route".to_owned(),
        status: "in_progress".to_owned(),
        progress: Some(42.5),
        created_at: Some(now.timestamp()),
        completed_at: None,
        expires_at: Some((now + Duration::hours(2)).timestamp()),
        prompt: None,
        seconds: Some("4".to_owned()),
        size: Some("1280x720".to_owned()),
        error_code: None,
        error_message: None,
        extra: Map::new(),
    };
    let update = observe_video_result(&res, now);
    assert!(matches!(update, Some(u) if u.state == JobState::Running && u.progress == Some(42.5)));

    let mut invalid_prog = res;
    invalid_prog.progress = Some(150.0);
    assert!(observe_video_result(&invalid_prog, now).is_none());

    let record = JobRecord {
        id: Uuid::now_v7().to_string(),
        strict_contract: true,
        caller_credential: false,
        upstream_job_id: Some("vid_1".to_owned()),
        api_key_id: Uuid::now_v7().to_string(),
        project_id: None,
        provider_id: Uuid::now_v7().to_string(),
        provider_name: "openai".to_owned(),
        upstream_model: "sora-2".to_owned(),
        route_slug: "video-route".to_owned(),
        operation: MediaOperation::VideoCreate,
        surface: "openai".to_owned(),
        state: JobState::Running,
        lifecycle: JobLifecycle::Active,
        progress_percent: Some(50.0),
        expires_at: Some(now + Duration::hours(1)),
        error_class: None,
        completed_at: None,
        last_polled_at: None,
        reconciliation_error: None,
        deleted_at: None,
        runtime_generation_id: Uuid::now_v7().to_string(),
        provider_revision_id: Uuid::now_v7().to_string(),
        credential_version_id: None,
        slot_id: Uuid::now_v7().to_string(),
        reconciliation_claim_id: None,
        reconciliation_attempts: 0,
        next_reconciliation_at: now,
        last_reconciliation_at: None,
        etag: Uuid::now_v7().to_string(),
        created_at: now - Duration::minutes(10),
        updated_at: now,
    };

    assert!(refreshable(&record, now));
    assert!(!job_retired(&record, now));
    assert!(job_retired(&record, now + Duration::hours(2)));

    let (next_poll, err) = schedule_next(&record, 0, None, now);
    assert!(err.is_none());
    assert_eq!(next_poll, now + Duration::seconds(5));

    let (retry_at, err_msg) = schedule_next(&record, 3, Some("upstream_503"), now);
    assert_eq!(err_msg.as_deref(), Some("upstream_503"));
    assert_eq!(retry_at, now + Duration::seconds(40));

    let mut done_record = record;
    done_record.state = JobState::Succeeded;
    assert_eq!(next_terminal(&done_record, now), now + Duration::hours(1));
}
