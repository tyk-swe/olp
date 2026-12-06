use std::collections::BTreeMap;

use chrono::{DateTime, TimeZone, Utc};
use olp_code::adapter::{CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE};
use olp_code::client::{ConfigRequest, Offer, catalog, generate};
use olp_code::cloak::RawSseFrame;
use olp_code::wire::observe::{ChatObserver, MessagesObserver};
use olp_code::wire::observe_responses::{ResponsesObserver, codex_allowance};
use olp_code::wire::portability::{
    portable_initial_request, rewrite_event_frame, rewrite_request_model, rewrite_response_model,
};
use olp_code::wire::{
    Events, Observer, classify_chat, classify_messages, classify_responses, decode,
    forward_headers, forward_trailers,
};
use olp_code::{Adapter, Headers, PaidTarget, Protocol, ResearchTools, Route};
use olp_domain::ids;
use olp_platform::httpwire::{ContentEncoding, encode};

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

#[test]
fn wire_decode_headers_and_sse_events() {
    let raw = b"{\"hello\":\"world\"}";
    let gz = must_ok(encode(raw, ContentEncoding::Gzip, None), "gzip encode");
    assert_eq!(must_ok(decode(&gz, "gzip", 1024), "gzip decode"), raw);
    assert_eq!(decode(raw, "", 4).map_err(|r| r.status), Err(413));

    let mut req_headers = Headers::new();
    req_headers.set("Authorization", "Bearer secret");
    req_headers.set("Connection", "keep-alive, X-Custom-Hop");
    req_headers.set("X-Custom-Hop", "drop-me");
    req_headers.set("Content-Type", "application/json");
    let fwd = forward_headers(&req_headers, true);
    assert!(fwd.get("Authorization").is_none());
    assert!(fwd.get("X-Custom-Hop").is_none());
    assert_eq!(fwd.get("Content-Type"), Some("application/json"));

    let mut trailers = Headers::new();
    trailers.set("X-Trace", "ok");
    trailers.set("Transfer-Encoding", "chunked");
    let fwd_trailers = forward_trailers(&trailers, &req_headers, false);
    assert_eq!(fwd_trailers.get("X-Trace"), Some("ok"));
    assert!(fwd_trailers.get("Transfer-Encoding").is_none());

    let sse = b": keepalive\r\nevent: message_delta\r\ndata: {\"a\":1}\r\ndata: {\"b\":2}\r\n\r\ndata: [DONE]\n\n";
    let mut frames = Vec::new();
    let mut reader = Events::new(1024, |payload: &[u8]| frames.push(payload.to_vec()));
    reader.write(sse);
    assert_eq!(frames.len(), 2);
    assert_eq!(frames[0], b"{\"a\":1}\n{\"b\":2}");
    assert_eq!(frames[1], b"[DONE]");
}

#[test]
fn wire_classify_requests_and_observers() {
    let mut headers = Headers::new();
    headers.set("Session-Id", "sess-codex-1");
    let resp_req = must_ok(
        classify_responses(
            br#"{"type":"response.create","model":"gpt-5.4","generate":false,"input":[]}"#,
            &headers,
            "responses",
            true,
        ),
        "prewarm classify",
    );
    assert_eq!(resp_req.operation.name, "prewarm");
    assert_eq!(resp_req.operation.identity.conversation, "sess-codex-1");

    let chat_req = must_ok(
        classify_chat(
            br#"{"model":"glm-5","n":2,"messages":[{"role":"user","content":"hi"}]}"#,
            &Headers::new(),
        ),
        "chat classify",
    );
    assert_eq!(chat_req.chat_choices, 2);

    let msg_req = must_ok(
        classify_messages(
            br#"{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}"#,
            &Headers::new(),
        ),
        "messages classify",
    );
    assert_eq!(msg_req.operation.model, "claude-opus-4-6");

    let mut chat_obs = ChatObserver::new(1);
    let chat_done = chat_obs.unary(
        br#"{"choices":[{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cost":0.01,"opencode":{"billing_source":"go","allowance":0.01}}}"#,
    );
    assert!(chat_done.terminal && chat_done.successful);
    assert_eq!(chat_done.usage.total, Some(15));
    assert!(chat_done.allowance_charge.is_some());

    let mut msg_obs = MessagesObserver::new();
    let _ = msg_obs.event(br#"{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":20,"cache_creation_input_tokens":10}}}"#);
    let _ = msg_obs.event(br#"{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":50}}"#);
    let msg_done = msg_obs.event(br#"{"type":"message_stop"}"#);
    assert!(msg_done.terminal);
    assert!(!msg_done.successful);
    assert_eq!(msg_done.usage.input, Some(130));
    assert_eq!(msg_done.usage.output, Some(50));
    assert_eq!(msg_done.usage.total, Some(180));

    let mut resp_obs = ResponsesObserver::new(true);
    let rate_ev = resp_obs.event(
        br#"{"type":"codex.rate_limits","limit_name":"codex","rate_limits":{"primary":{"used_percent":40,"window_minutes":300,"reset_at":1800000000}}}"#,
    );
    assert!(rate_ev.allowance.is_some());
    let done_ev = resp_obs.event(
        br#"{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":20,"output_tokens":30,"total_tokens":50}}}"#,
    );
    assert!(done_ev.terminal && done_ev.successful);
    assert_eq!(done_ev.response_id, "resp_1");

    let mut codex_hdrs = Headers::new();
    codex_hdrs.set("x-codex-primary-used-percent", "25");
    codex_hdrs.set("x-codex-primary-window-minutes", "300");
    codex_hdrs.set("x-codex-primary-reset-at", "1800000000");
    let hdr_allowance = must_some(codex_allowance(&codex_hdrs, fixed_now()), "hdr allowance");
    assert_eq!(hdr_allowance.windows.len(), 1);
    assert!((hdr_allowance.windows[0].remaining_percent - 75.0).abs() < 1e-6);
}

#[test]
fn wire_portability_and_model_rewriting() {
    let plain_chat = br#"{"model":"gpt-5","messages":[{"role":"user","content":"hello"}],"tools":[{"type":"function","function":{"name":"f"}}]}"#;
    let chat_req = must_ok(classify_chat(plain_chat, &Headers::new()), "plain chat");
    assert!(portable_initial_request(
        plain_chat,
        &Headers::new(),
        &chat_req
    ));

    let mut resp_hdrs = Headers::new();
    resp_hdrs.set("Session-Id", "sess-prev");
    let prev_resp = br#"{"model":"gpt-5","previous_response_id":"resp_1","input":[]}"#;
    let prev_req = must_ok(
        classify_responses(prev_resp, &resp_hdrs, "responses", false),
        "prev resp",
    );
    assert!(!portable_initial_request(prev_resp, &resp_hdrs, &prev_req));

    let mut claude_hdrs = Headers::new();
    claude_hdrs.set("X-Claude-Code-Session-Id", "sess-claude-1");
    let thinking_msg = br#"{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","signature":"sig","thinking":"..."}]}]}"#;
    let think_req = must_ok(
        classify_messages(thinking_msg, &claude_hdrs),
        "thinking msg",
    );
    assert!(!portable_initial_request(
        thinking_msg,
        &claude_hdrs,
        &think_req
    ));

    let req = br#"{"model":"alias-fast","messages":[]}"#;
    let rewritten_req = must_ok(
        rewrite_request_model(req, "alias-fast", "gpt-5.4"),
        "rewrite req",
    );
    let parsed_req: serde_json::Value = must_ok(serde_json::from_slice(&rewritten_req), "req json");
    assert_eq!(parsed_req["model"].as_str(), Some("gpt-5.4"));

    let resp = br#"{"id":"resp_1","model":"gpt-5.4"}"#;
    let rewritten_resp = must_ok(
        rewrite_response_model(resp, "gpt-5.4", "alias-fast"),
        "rewrite resp",
    );
    let parsed_resp: serde_json::Value =
        must_ok(serde_json::from_slice(&rewritten_resp), "resp json");
    assert_eq!(parsed_resp["model"].as_str(), Some("alias-fast"));

    let frame = RawSseFrame::from_bytes(
        b"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.4\"}}\n\n".to_vec(),
    );
    let rewritten_frame = must_ok(
        rewrite_event_frame(&frame, Protocol::Responses, "gpt-5.4", "alias-fast"),
        "rewrite frame",
    );
    assert!(String::from_utf8_lossy(&rewritten_frame).contains("\"alias-fast\""));
}

#[test]
fn client_catalog_and_config_generation() {
    let route = Route {
        id: "route-1".to_owned(),
        project_id: "proj-1".to_owned(),
        slug: "dev-code".to_owned(),
        revision_id: "rev-1".to_owned(),
        revision: 1,
        enabled: true,
        models: vec!["gpt-5.4".to_owned(), "claude-sonnet-4-5".to_owned()],
        paid_fallback_targets: BTreeMap::from([(
            "claude-sonnet-4-5".to_owned(),
            PaidTarget {
                provider_id: "prov-anthropic".to_owned(),
                slot_id: "slot-1".to_owned(),
            },
        )]),
        tools: Some(ResearchTools {
            services: vec!["search".to_owned()],
            account_id: ids::new_uuid_v7(),
        }),
        ..Route::default()
    };
    let offers = vec![
        Offer {
            adapter: Some(Adapter::Codex),
            models: vec!["gpt-5.4".to_owned()],
            paid_protocol: None,
            paid_streaming: false,
        },
        Offer {
            adapter: Some(Adapter::Claude),
            models: vec!["claude-sonnet-4-5".to_owned()],
            paid_protocol: None,
            paid_streaming: false,
        },
    ];
    let models = catalog(&route, &offers);
    assert_eq!(models.len(), 2);

    let codex_cfg = must_ok(
        generate(
            &route,
            &offers,
            &ConfigRequest {
                client: CLIENT_CODEX.to_owned(),
                platform: "linux".to_owned(),
                gateway_url: "https://gateway.example.com".to_owned(),
                model: "gpt-5.4".to_owned(),
                ..ConfigRequest::default()
            },
        ),
        "codex config",
    );
    assert_eq!(codex_cfg.format, "toml");
    assert!(codex_cfg.configuration.contains("wire_api = \"responses\""));
    assert!(
        codex_cfg
            .configuration
            .contains("[mcp_servers.\"olp_dev-code_search\"]")
    );

    let claude_cfg = must_ok(
        generate(
            &route,
            &offers,
            &ConfigRequest {
                client: CLIENT_CLAUDE_CODE.to_owned(),
                platform: "macos".to_owned(),
                gateway_url: "https://gateway.example.com".to_owned(),
                model: "claude-sonnet-4-5".to_owned(),
                ..ConfigRequest::default()
            },
        ),
        "claude config",
    );
    assert_eq!(claude_cfg.format, "shell");
    assert!(claude_cfg.configuration.contains("ANTHROPIC_BASE_URL="));
    assert_eq!(claude_cfg.additional_files.len(), 1);
    assert_eq!(claude_cfg.additional_files[0].file, ".mcp.json");

    let mut oc_route = route.clone();
    oc_route.chat_to_codex = true;
    let oc_cfg = must_ok(
        generate(
            &oc_route,
            &offers,
            &ConfigRequest {
                client: CLIENT_OPENCODE.to_owned(),
                platform: "windows".to_owned(),
                gateway_url: "https://gateway.example.com".to_owned(),
                model: "gpt-5.4".to_owned(),
                ..ConfigRequest::default()
            },
        ),
        "opencode config",
    );
    assert_eq!(oc_cfg.format, "json");
    let parsed_oc: serde_json::Value =
        must_ok(serde_json::from_str(&oc_cfg.configuration), "oc json");
    assert!(parsed_oc.get("provider").is_some());
    assert!(parsed_oc.get("mcp").is_some());
}
