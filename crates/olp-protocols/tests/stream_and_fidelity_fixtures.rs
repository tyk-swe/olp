use std::path::PathBuf;

use olp_protocols::awsframe::{EventStreamMessage, Header, encode_message};
use olp_protocols::codec::{parse_request, translate_request, translate_response};
use olp_protocols::stream::{CaptureStream, stream_for_caller, stream_translate};
use olp_protocols::wire::{WireError, WireFormat};
use serde_json::Value;

fn fixture_bytes(rel: &str) -> Vec<u8> {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../tests/fixtures")
        .join(rel);
    std::fs::read(&path).unwrap_or_else(|e| panic!("failed reading {}: {e}", path.display()))
}

fn bedrock_event_bytes(event: &str, payload: &[u8]) -> Vec<u8> {
    encode_message(&EventStreamMessage {
        headers: vec![
            Header::string(":message-type", "event"),
            Header::string(":event-type", event),
            Header::string(":content-type", "application/json"),
        ],
        payload: payload.to_vec(),
    })
    .unwrap_or_else(|e| panic!("encode bedrock frame failed: {e}"))
}

fn bedrock_reasoning_fixture() -> Vec<u8> {
    let raw = fixture_bytes("streams/bedrock-converse-reasoning.json");
    let events: Vec<Value> = serde_json::from_slice(&raw)
        .unwrap_or_else(|e| panic!("parse bedrock reasoning json failed: {e}"));
    let mut out = Vec::new();
    for ev in events {
        let name = ev["event"]
            .as_str()
            .unwrap_or_else(|| panic!("missing event name"));
        let payload = serde_json::to_vec(&ev["payload"])
            .unwrap_or_else(|e| panic!("serialize payload failed: {e}"));
        out.extend_from_slice(&bedrock_event_bytes(name, &payload));
    }
    out
}

fn chat_reasoning_channels(frames: &[u8]) -> Vec<String> {
    let mut channels = Vec::new();
    let text = std::str::from_utf8(frames).unwrap_or_else(|e| panic!("invalid utf8 sse: {e}"));
    for line in text.lines() {
        let Some(rest) = line.strip_prefix("data: ") else {
            continue;
        };
        if !rest.starts_with('{') {
            continue;
        }
        let val: Value =
            serde_json::from_str(rest).unwrap_or_else(|e| panic!("invalid json chunk: {e}"));
        let Some(choice) = val["choices"].as_array().and_then(|a| a.first()) else {
            continue;
        };
        if let Some(r) = choice["delta"]["reasoning_content"].as_str()
            && !r.is_empty()
        {
            channels.push(format!("reasoning:{r}"));
        }
        if let Some(c) = choice["delta"]["content"].as_str()
            && !c.is_empty()
        {
            channels.push(format!("content:{c}"));
        }
    }
    channels
}

fn answer_channel_text(target: WireFormat, frames: &[u8]) -> Vec<String> {
    let mut answers = Vec::new();
    let text = std::str::from_utf8(frames).unwrap_or_else(|e| panic!("invalid utf8 sse: {e}"));
    for line in text.lines() {
        let Some(rest) = line.strip_prefix("data: ") else {
            continue;
        };
        if !rest.starts_with('{') {
            continue;
        }
        let val: Value =
            serde_json::from_str(rest).unwrap_or_else(|e| panic!("invalid json chunk: {e}"));
        match target {
            WireFormat::Anthropic => {
                if val["type"] == "content_block_delta"
                    && val["delta"]["type"] == "text_delta"
                    && let Some(t) = val["delta"]["text"].as_str()
                {
                    answers.push(t.to_owned());
                }
            }
            WireFormat::Responses => {
                if val["type"] == "response.output_text.delta"
                    && let Some(t) = val["delta"].as_str()
                {
                    answers.push(t.to_owned());
                }
            }
            WireFormat::Gemini | WireFormat::GeminiStream => {
                if let Some(cands) = val["candidates"].as_array() {
                    for cand in cands {
                        if let Some(parts) = cand["content"]["parts"].as_array() {
                            for p in parts {
                                if p["thought"] != Value::Bool(true)
                                    && let Some(t) = p["text"].as_str()
                                    && !t.is_empty()
                                {
                                    answers.push(t.to_owned());
                                }
                            }
                        }
                    }
                }
            }
            _ => {}
        }
    }
    answers
}

#[test]
fn reasoning_stream_fixtures_project_ordered_public_text_to_chat() {
    let sources = [
        (
            WireFormat::Chat,
            fixture_bytes("streams/openai-chat-reasoning.sse"),
        ),
        (
            WireFormat::Responses,
            fixture_bytes("streams/openai-responses-reasoning.sse"),
        ),
        (
            WireFormat::Anthropic,
            fixture_bytes("streams/anthropic-messages-reasoning.sse"),
        ),
        (
            WireFormat::Gemini,
            fixture_bytes("streams/gemini-generate-content-reasoning.sse"),
        ),
        (WireFormat::Bedrock, bedrock_reasoning_fixture()),
    ];
    let want = vec!["reasoning:pl", "reasoning:an", "content:answer"];
    for (source, body) in sources {
        let mut frames = Vec::new();
        let completion = stream_translate(
            source,
            WireFormat::Chat,
            body.as_slice(),
            8192,
            "route",
            &mut |chunk| {
                frames.extend_from_slice(chunk);
                Ok(())
            },
        )
        .unwrap_or_else(|e| panic!("stream {source} -> chat failed: {e}"));
        let got = chat_reasoning_channels(&frames);
        assert_eq!(got, want, "source={source}");
        assert!(
            !String::from_utf8_lossy(&frames).contains("opaque-signature"),
            "opaque reasoning signature leaked for {source}"
        );
        let usage = completion.usage.expect("usage present");
        assert_eq!(usage.input_tokens, 3);
        assert_eq!(usage.output_tokens, 4);
    }
}

#[test]
fn chat_reasoning_fixture_reaches_opted_in_gemini_stream_and_capture() {
    let caller = parse_request(
        WireFormat::GeminiStream,
        br#"{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":1,"thinkingConfig":{"includeThoughts":true}}}"#,
        "route",
    )
    .expect("parse gemini caller");
    let body = fixture_bytes("streams/openai-chat-reasoning.sse");
    let mut frames = Vec::new();
    stream_for_caller(
        WireFormat::Chat,
        &caller,
        body.as_slice(),
        8192,
        "route",
        &mut |chunk| {
            frames.extend_from_slice(chunk);
            Ok(())
        },
        None,
    )
    .expect("stream chat -> opted-in gemini");

    let mut thoughts = Vec::new();
    let mut answers = Vec::new();
    let text = std::str::from_utf8(&frames).expect("utf8");
    for line in text.lines() {
        let Some(rest) = line.strip_prefix("data: ") else {
            continue;
        };
        if !rest.starts_with('{') {
            continue;
        }
        let val: Value = serde_json::from_str(rest).expect("json");
        if let Some(parts) = val["candidates"][0]["content"]["parts"].as_array() {
            for p in parts {
                if let Some(t) = p["text"].as_str() {
                    if p["thought"] == Value::Bool(true) {
                        thoughts.push(t.to_owned());
                    } else if !t.is_empty() {
                        answers.push(t.to_owned());
                    }
                }
            }
        }
    }
    assert_eq!(thoughts, vec!["pl", "an"]);
    assert_eq!(answers, vec!["answer"]);

    let mut capture = CaptureStream::new(WireFormat::GeminiStream, 8192, true, true);
    capture.push(&frames).expect("capture push");
    let (captured, calls) = capture.finish().expect("capture finish");
    assert_eq!(captured, "answer");
    assert_eq!(calls.len(), 0);
}

#[test]
fn reasoning_stream_fixtures_stay_out_of_non_visible_destinations() {
    let cases = [
        (
            WireFormat::Gemini,
            WireFormat::Anthropic,
            fixture_bytes("streams/gemini-generate-content-reasoning.sse"),
        ),
        (
            WireFormat::Anthropic,
            WireFormat::Responses,
            fixture_bytes("streams/anthropic-messages-reasoning.sse"),
        ),
        (
            WireFormat::Anthropic,
            WireFormat::Gemini,
            fixture_bytes("streams/anthropic-messages-reasoning.sse"),
        ),
    ];
    for (source, target, body) in cases {
        let mut frames = Vec::new();
        stream_translate(
            source,
            target,
            body.as_slice(),
            8192,
            "route",
            &mut |chunk| {
                frames.extend_from_slice(chunk);
                Ok(())
            },
        )
        .unwrap_or_else(|e| panic!("stream {source} -> {target} failed: {e}"));
        let text = String::from_utf8_lossy(&frames);
        for leaked in [r#""pl""#, r#""an""#, "opaque-signature"] {
            assert!(
                !text.contains(leaked),
                "reasoning leaked {leaked} for {source} -> {target}: {text}"
            );
        }
        let answers = answer_channel_text(target, &frames);
        assert_eq!(answers, vec!["answer"], "answers for {source} -> {target}");
    }
}

#[test]
fn plain_unicode_stream_fixtures_preserve_text_and_usage() {
    let cases = [
        (WireFormat::Chat, fixture_bytes("streams/openai-chat.sse")),
        (
            WireFormat::Anthropic,
            fixture_bytes("streams/anthropic-messages.sse"),
        ),
        (
            WireFormat::Gemini,
            fixture_bytes("streams/gemini-generate-content.sse"),
        ),
    ];
    for (source, body) in cases {
        for target in [
            WireFormat::Chat,
            WireFormat::Anthropic,
            WireFormat::Responses,
            WireFormat::Gemini,
        ] {
            let mut frames = Vec::new();
            let comp = stream_translate(
                source,
                target,
                body.as_slice(),
                8192,
                "route",
                &mut |chunk| {
                    frames.extend_from_slice(chunk);
                    Ok(())
                },
            )
            .unwrap_or_else(|e| panic!("{source} -> {target} failed: {e}"));
            assert_eq!(comp.output_text, "héllo 🌍", "{source} -> {target}");
            let usage = comp.usage.expect("usage");
            assert_eq!(usage.input_tokens, 3);
            assert_eq!(usage.output_tokens, 2);
            assert_eq!(usage.total_tokens, 5);

            let mut cap = CaptureStream::new(target, 8192, true, true);
            cap.push(&frames).expect("capture push");
            let (out, _) = cap.finish().expect("capture finish");
            assert_eq!(out, "héllo 🌍", "capture {source} -> {target}");
        }
    }
}

#[test]
fn fidelity_anthropic_tool_workflow_fixture_translates_and_preserves_native() {
    let body = fixture_bytes("fidelity/v1/anthropic-tool-workflow.sse");

    let mut native_out = Vec::new();
    let native_comp = stream_translate(
        WireFormat::Anthropic,
        WireFormat::Anthropic,
        body.as_slice(),
        16384,
        "route-tool",
        &mut |chunk| {
            native_out.extend_from_slice(chunk);
            Ok(())
        },
    )
    .expect("native anthropic stream");
    assert_eq!(native_comp.output_text, "beforeafter");
    assert_eq!(native_comp.reasoning_text, "fixture reasoning");
    assert_eq!(native_comp.finish_reason, "tool_calls");
    assert!(String::from_utf8_lossy(&native_out).contains("opaque-fixture-signature-do-not-log"));

    let mut native_cap = CaptureStream::new(WireFormat::Anthropic, 16384, true, true);
    native_cap.push(&native_out).expect("capture native");
    let (cap_text, cap_calls) = native_cap.finish().expect("finish native");
    assert_eq!(cap_text, "before\nafter");
    assert_eq!(cap_calls.len(), 2);
    assert_eq!(cap_calls[0]["name"], "weather");
    assert_eq!(cap_calls[0]["arguments"]["city"], "Paris");
    assert_eq!(cap_calls[1]["name"], "clock");
    assert_eq!(cap_calls[1]["arguments"]["zone"], "Europe/Paris");

    for target in [WireFormat::Chat, WireFormat::Responses, WireFormat::Gemini] {
        let mut out = Vec::new();
        let comp = stream_translate(
            WireFormat::Anthropic,
            target,
            body.as_slice(),
            16384,
            "route-tool",
            &mut |chunk| {
                out.extend_from_slice(chunk);
                Ok(())
            },
        )
        .unwrap_or_else(|e| panic!("fidelity anthropic -> {target}: {e}"));
        assert_eq!(comp.finish_reason, "tool_calls");
        assert_eq!(comp.tool_calls.len(), 2);
        assert_eq!(comp.tool_calls[0].id, "call-weather");
        assert_eq!(comp.tool_calls[1].id, "call-clock");
        assert!(
            !String::from_utf8_lossy(&out).contains("opaque-fixture-signature-do-not-log"),
            "opaque signature leaked to {target}"
        );
    }
}

#[test]
fn cross_protocol_request_and_response_translation_round_trips() {
    let chat_req = parse_request(
        WireFormat::Chat,
        br#"{"model":"route-a","reasoning_effort":"medium","max_completion_tokens":512,"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"weather in Oslo"}],"tools":[{"type":"function","function":{"name":"lookup","description":"get weather","parameters":{"type":"object"}}}]}"#,
        "route-a",
    )
    .expect("parse chat");

    let anth =
        translate_request(&chat_req, WireFormat::Anthropic, "claude-4").expect("-> anthropic");
    assert_eq!(
        anth.lookup("/model").and_then(|v| v.text()).as_deref(),
        Some("claude-4")
    );
    assert_eq!(
        anth.lookup("/system").and_then(|v| v.text()).as_deref(),
        Some("be brief")
    );
    assert_eq!(
        anth.lookup("/output_config/effort")
            .and_then(|v| v.text())
            .as_deref(),
        Some("medium")
    );

    let gem = translate_request(&chat_req, WireFormat::Gemini, "gemini-2.5").expect("-> gemini");
    assert_eq!(
        gem.lookup("/generationConfig/thinkingConfig/thinkingLevel")
            .and_then(|v| v.text())
            .as_deref(),
        Some("MEDIUM")
    );

    let resp = translate_request(&chat_req, WireFormat::Responses, "gpt-5").expect("-> responses");
    assert_eq!(
        resp.lookup("/reasoning/effort")
            .and_then(|v| v.text())
            .as_deref(),
        Some("medium")
    );

    let bedrock_err = translate_request(&chat_req, WireFormat::Bedrock, "nova");
    assert!(matches!(bedrock_err, Err(WireError::Request(_))));

    let anth_resp_body = br#"{"id":"msg_1","type":"message","role":"assistant","model":"claude-4","content":[{"type":"thinking","thinking":"step"},{"type":"text","text":"sunny"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":2}}"#;
    let as_chat = translate_response(
        WireFormat::Anthropic,
        WireFormat::Chat,
        anth_resp_body,
        "route-a",
        None,
    )
    .expect("anth -> chat");
    let chat_json: Value = serde_json::from_slice(&as_chat.body).expect("chat json");
    assert_eq!(chat_json["model"], "route-a");
    assert_eq!(chat_json["choices"][0]["message"]["content"], "sunny");
    assert_eq!(
        chat_json["choices"][0]["message"]["reasoning_content"],
        "step"
    );
    assert_eq!(chat_json["usage"]["prompt_tokens"], 12);
    assert_eq!(
        chat_json["usage"]["prompt_tokens_details"]["cached_tokens"],
        2
    );
}

#[test]
fn handles_bedrock_exception_truncation_and_native_passthrough_invariants() {
    let truncated = bedrock_event_bytes("messageStart", br#"{"role":"assistant"}"#);
    let err = stream_translate(
        WireFormat::Bedrock,
        WireFormat::Chat,
        truncated.as_slice(),
        8192,
        "route",
        &mut |_| Ok(()),
    )
    .expect_err("truncated bedrock must error");
    assert!(matches!(err, WireError::Protocol(p) if p.truncated));

    let exception = encode_message(&EventStreamMessage {
        headers: vec![
            Header::string(":message-type", "exception"),
            Header::string(":exception-type", "throttlingException"),
        ],
        payload: br#"{"message":"slow down"}"#.to_vec(),
    })
    .expect("encode exception");
    let mut stream_bytes = truncated;
    stream_bytes.extend_from_slice(&exception);
    let exc_err = stream_translate(
        WireFormat::Bedrock,
        WireFormat::Chat,
        stream_bytes.as_slice(),
        8192,
        "route",
        &mut |_| Ok(()),
    )
    .expect_err("bedrock exception must surface as upstream error");
    assert!(matches!(exc_err, WireError::Upstream(u) if u.code == "throttlingException"));

    let cohere_stream = concat!(
        "event: message-start\ndata: {\"type\":\"message-start\",\"id\":\"co-1\"}\n\n",
        "event: content-delta\ndata: {\"type\":\"content-delta\",\"index\":0,\"delta\":{\"message\":{\"content\":{\"text\":\"ok\"}}}}\n\n",
        "event: content-end\ndata: {\"type\":\"content-end\",\"index\":0}\n\n",
        "event: message-end\ndata: {\"type\":\"message-end\",\"delta\":{\"finish_reason\":\"COMPLETE\",\"usage\":{\"billed_units\":{\"input_tokens\":11,\"output_tokens\":7}}}}\n\n"
    );
    let err_translate = stream_translate(
        WireFormat::CohereChat,
        WireFormat::Chat,
        cohere_stream.as_bytes(),
        8192,
        "route",
        &mut |_| Ok(()),
    );
    assert!(matches!(err_translate, Err(WireError::Protocol(_))));

    let mut native_out = Vec::new();
    let cohere_comp = stream_translate(
        WireFormat::CohereChat,
        WireFormat::CohereChat,
        cohere_stream.as_bytes(),
        8192,
        "route",
        &mut |chunk| {
            native_out.extend_from_slice(chunk);
            Ok(())
        },
    )
    .expect("native cohere stream");
    assert_eq!(cohere_comp.output_text, "ok");
    let usage = cohere_comp.usage.expect("cohere usage");
    assert_eq!(usage.input_tokens, 11);
    assert_eq!(usage.output_tokens, 7);

    let mut cap = CaptureStream::new(WireFormat::CohereChat, 8192, true, true);
    cap.push(&native_out).expect("capture push");
    let (captured, _) = cap.finish().expect("capture finish");
    assert_eq!(captured, "ok");
}

#[test]
fn decodes_anthropic_cache_tiers_and_server_tools_and_legacy_completions() {
    let anth = br#"{"id":"msg_cache","type":"message","role":"assistant","model":"claude-4","content":[{"type":"text","text":"done"}],"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":5,"cache_creation_input_tokens":8,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":5},"server_tool_use":{"web_search_requests":2}}}"#;
    let comp = translate_response(
        WireFormat::Anthropic,
        WireFormat::Responses,
        anth,
        "route-c",
        None,
    )
    .expect("anth -> responses");
    assert_eq!(comp.finish_reason, "length");
    let usage = comp.usage.expect("usage");
    assert_eq!(usage.input_tokens, 23);
    assert_eq!(usage.cached_input_tokens, Some(5));
    assert_eq!(usage.cache_write_input_tokens, Some(8));
    assert_eq!(usage.cache_write_5m_input_tokens, Some(3));
    assert_eq!(usage.cache_write_1h_input_tokens, Some(5));
    assert_eq!(usage.tool_calls.get("web_search"), Some(&2));
    let rendered: Value = serde_json::from_slice(&comp.body).expect("responses json");
    assert_eq!(rendered["status"], "incomplete");
    assert_eq!(
        rendered["incomplete_details"]["reason"],
        "max_output_tokens"
    );

    let legacy_req = parse_request(
        WireFormat::Completions,
        br#"{"model":"route-l","prompt":"Hello","max_tokens":16}"#,
        "route-l",
    )
    .expect("parse legacy completions");
    let as_chat = translate_request(&legacy_req, WireFormat::Chat, "gpt-5").expect("-> chat");
    assert_eq!(
        as_chat
            .lookup("/messages/0/content")
            .and_then(|v| v.text())
            .as_deref(),
        Some("Hello")
    );
    assert_eq!(
        as_chat
            .lookup("/max_completion_tokens")
            .and_then(|v| v.as_i64()),
        Some(16)
    );
}
