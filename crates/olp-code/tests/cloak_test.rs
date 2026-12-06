use chrono::{DateTime, TimeZone, Utc};
use olp_code::Headers;
use olp_code::cloak::claude_cch::{
    compute_claude_build_hash, find_cch_digits_offset, sign_claude_body_cch, strip_billing_header,
};
use olp_code::cloak::claude_mcp_alias::alias_claude_tools;
use olp_code::cloak::plans::{
    is_valid_opencode_session_id, opencode_project_hash, unwrap_zhipu_envelope,
};
use olp_code::cloak::{Engine, Profile, RawSseFrame, RequestInput, ResponseUncloaker};
use olp_platform::egress::TlsProfile;
use olp_platform::httpwire::decode;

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
fn profile_tls_fingerprints_and_header_order() {
    assert_eq!(
        Profile::ClaudeCodeCli.tls_profile(),
        TlsProfile::ClaudeCodeNodeTls
    );
    assert_eq!(Profile::CodexCli.tls_profile(), TlsProfile::ChromeAuto);
    assert_eq!(Profile::Antigravity.tls_profile(), TlsProfile::ChromeAuto);
    assert_eq!(Profile::None.tls_profile(), TlsProfile::Default);
    assert_eq!(Profile::OpenCodeCli.tls_profile(), TlsProfile::Default);
    assert_eq!(Profile::KimiCode.tls_profile(), TlsProfile::Default);
    assert_eq!(Profile::ZhipuGlm.tls_profile(), TlsProfile::Default);
    assert_eq!(Profile::QwenPlan.tls_profile(), TlsProfile::Default);
    assert_eq!(Profile::MiniMaxPlan.tls_profile(), TlsProfile::Default);
    assert!(
        Profile::ClaudeCodeCli
            .fingerprint_config()
            .header_order
            .is_some()
    );
    assert!(
        Profile::CodexCli
            .fingerprint_config()
            .header_order
            .is_none()
    );
}

#[test]
fn claude_cch_zero_reserialization_and_utf16_build_hash() {
    let payload = br#"{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.332.abc; cc_entrypoint=cli; cch=00000;"}],"messages":[{"role":"user","content":"hello"}]}"#;
    let offset = must_some(find_cch_digits_offset(payload), "cch offset");
    let signed = must_ok(sign_claude_body_cch(payload), "sign cch");
    assert_eq!(signed.len(), payload.len());
    assert_ne!(&signed[offset..offset + 5], b"00000");
    assert_eq!(&signed[..offset], &payload[..offset]);
    assert_eq!(&signed[offset + 5..], &payload[offset + 5..]);

    let stripped = strip_billing_header(&signed);
    assert!(!String::from_utf8_lossy(&stripped).contains("x-anthropic-billing-header:"));

    let hash_ascii = compute_claude_build_hash("012345678901234567890123456789", "2.1.332");
    assert_eq!(hash_ascii.len(), 3);
    let hash_emoji = compute_claude_build_hash("😀😀😀😀😀😀😀😀😀😀😀😀", "2.1.332");
    assert_eq!(hash_emoji.len(), 3);
    assert_ne!(hash_ascii, hash_emoji);
}

#[test]
fn claude_mcp_tool_aliasing_and_uncloaking_round_trip() {
    let body = serde_json::json!({
        "model": "claude-sonnet-4-5",
        "tools": [
            {"name": "Bash", "description": "shell"},
            {"name": "search_docs", "description": "search"},
            {"name": "mcp__already__named", "description": "keep"}
        ],
        "tool_choice": {"type": "tool", "name": "search_docs"},
        "messages": [
            {"role": "assistant", "content": [{"type": "tool_use", "id": "tu_1", "name": "search_docs", "input": {}}]}
        ]
    });
    let raw = must_ok(serde_json::to_vec(&body), "body json");
    let (aliased, table_opt) = must_ok(alias_claude_tools(&raw, "secret-seed-1"), "alias");
    let table = must_some(table_opt, "alias table");
    assert_eq!(table.len(), 1);
    let aliased_json: serde_json::Value =
        must_ok(serde_json::from_slice(&aliased), "parse aliased");
    let alias_name = must_some(
        aliased_json["tools"][1]["name"].as_str(),
        "aliased tool name",
    );
    assert!(alias_name.starts_with("mcp__"));
    assert_eq!(aliased_json["tools"][0]["name"].as_str(), Some("Bash"));
    assert_eq!(
        aliased_json["tools"][2]["name"].as_str(),
        Some("mcp__already__named")
    );
    assert_eq!(
        aliased_json["tool_choice"]["name"].as_str(),
        Some(alias_name)
    );

    let resp_body = serde_json::json!({
        "type": "message",
        "content": [{"type": "tool_use", "id": "tu_1", "name": alias_name, "input": {}}]
    });
    let (status, uncloaked) = must_ok(
        table.uncloak_unary(200, &must_ok(serde_json::to_vec(&resp_body), "resp")),
        "uncloak unary",
    );
    assert_eq!(status, 200);
    let restored: serde_json::Value = must_ok(serde_json::from_slice(&uncloaked), "restored");
    assert_eq!(restored["content"][0]["name"].as_str(), Some("search_docs"));

    let raw_sse = format!(
        "event: content_block_start\ndata: {{\"type\":\"content_block_start\",\"content_block\":{{\"type\":\"tool_use\",\"name\":\"{alias_name}\"}}}}\n\n"
    );
    let frame = RawSseFrame::from_bytes(raw_sse.into_bytes());
    let uncloaked_sse = must_ok(table.uncloak_sse_frame(&frame), "uncloak sse");
    let sse_text = String::from_utf8_lossy(&uncloaked_sse);
    assert!(sse_text.contains("\"name\":\"search_docs\""));
    assert!(!sse_text.contains(alias_name));
}

#[test]
fn claude_full_cloak_headers_prompt_cache_cap_and_beta_guard() {
    let engine = Engine::new(None);
    let now = fixed_now();
    let mut headers = Headers::new();
    headers.set("Openai-Beta", "responses=v1");
    headers.set("X-Codex-Turn-State", "leaked");
    headers.set("Anthropic-Beta", "interleaved-thinking-2025-05-14");

    let body = serde_json::json!({
        "model": "claude-opus-4-6",
        "system": [
            {"type": "text", "text": "You are a helpful coding assistant.", "cache_control": {"type": "ephemeral"}},
            {"type": "text", "text": "Extra rule 1", "cache_control": {"type": "ephemeral"}},
            {"type": "text", "text": "Extra rule 2", "cache_control": {"type": "ephemeral"}}
        ],
        "messages": [
            {"role": "user", "content": [
                {"type": "text", "text": "block 1", "cache_control": {"type": "ephemeral"}},
                {"type": "text", "text": "block 2", "cache_control": {"type": "ephemeral"}}
            ]}
        ],
        "tools": [
            {"name": "my_custom_tool", "description": "custom", "cache_control": {"type": "ephemeral"}}
        ]
    });
    let input = RequestInput {
        profile: Profile::ClaudeCodeCli,
        method: "POST".to_owned(),
        path: "/v1/messages".to_owned(),
        query: String::new(),
        headers,
        body: must_ok(serde_json::to_vec(&body), "claude body"),
        account_id: "acct-1".to_owned(),
        account_uuid: "uuid-acct-1".to_owned(),
        session_id: "sess-1".to_owned(),
        upstream_key: "claude:acct-1".to_owned(),
        is_oauth: true,
        stream: true,
        now: Some(now),
        ..RequestInput::default()
    };

    let cloaked = must_ok(engine.cloak(&input), "claude cloak");
    assert!(cloaked.query.contains("beta=true"));
    assert!(cloaked.headers.get("Openai-Beta").is_none());
    assert!(cloaked.headers.get("X-Codex-Turn-State").is_none());
    assert!(cloaked.header_order.is_some());
    assert!(cloaked.uncloaker.is_some());

    let parsed: serde_json::Value = must_ok(serde_json::from_slice(&cloaked.body), "cloaked body");
    let sys_arr = must_some(parsed["system"].as_array(), "system array");
    let first_sys = must_some(sys_arr[0]["text"].as_str(), "billing header");
    assert!(first_sys.starts_with("x-anthropic-billing-header:"));
    assert!(!first_sys.contains("cch=00000;"));
    let cache_count = String::from_utf8_lossy(&cloaked.body)
        .matches("\"cache_control\"")
        .count();
    assert!(cache_count <= 4);

    let suppressed = engine.record_beta_refusal(
        "claude:acct-1",
        400,
        br#"{"error":{"type":"invalid_request_error","message":"Unexpected value(s) `interleaved-thinking-2025-05-14` for the `anthropic-beta` header"}}"#,
    );
    assert!(
        suppressed
            .iter()
            .any(|b| b == "interleaved-thinking-2025-05-14")
    );

    let cloaked_after = must_ok(engine.cloak(&input), "claude cloak after beta refusal");
    let beta_hdr = cloaked_after.headers.get("Anthropic-Beta").unwrap_or("");
    assert!(!beta_hdr.contains("interleaved-thinking-2025-05-14"));
}

#[test]
fn codex_cloak_shapes_body_isolates_turn_state_and_compresses_zstd() {
    let engine = Engine::new(None);
    let mut resp_headers = Headers::new();
    resp_headers.set("X-Codex-Turn-State", "ts-account-A-token");
    engine.capture_turn_state("acct-A", "sess-1", &resp_headers);

    let long_call_id = "call_".to_owned() + &"a".repeat(90);
    let body = serde_json::json!({
        "model": "gpt-6.2-codex",
        "max_output_tokens": 2048,
        "temperature": 0.7,
        "service_tier": "fast",
        "instructions": "Be thorough and concise.",
        "input": [
            {"type": "function_call", "call_id": long_call_id, "name": "run", "arguments": "{}"},
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Please repeat this long text ".repeat(30)}]}
        ]
    });
    let mut req_headers = Headers::new();
    req_headers.set("Anthropic-Beta", "leaked-claude-beta");
    req_headers.set("X-Codex-Turn-State", "ts-account-A-token");

    let input_a = RequestInput {
        profile: Profile::CodexCli,
        method: "POST".to_owned(),
        path: "/backend-api/codex/responses".to_owned(),
        headers: req_headers,
        body: must_ok(serde_json::to_vec(&body), "codex body"),
        account_id: "acct-A".to_owned(),
        session_id: "sess-1".to_owned(),
        is_translated: true,
        compress_zstd: true,
        stream: true,
        ..RequestInput::default()
    };
    let cloaked_a = must_ok(engine.cloak(&input_a), "codex cloak A");
    assert!(cloaked_a.headers.get("Anthropic-Beta").is_none());
    assert_eq!(
        cloaked_a.headers.get("X-Codex-Turn-State"),
        Some("ts-account-A-token")
    );
    assert_eq!(cloaked_a.content_encoded, "zstd");
    let raw_json = must_ok(
        decode(
            std::io::Cursor::new(cloaked_a.body.clone()),
            "zstd",
            1 << 20,
        ),
        "zstd decode",
    );
    let shaped: serde_json::Value = must_ok(serde_json::from_slice(&raw_json), "shaped codex");
    assert!(shaped.get("max_output_tokens").is_none());
    assert!(shaped.get("temperature").is_none());
    assert_eq!(shaped["service_tier"].as_str(), Some("priority"));
    assert!(shaped.get("instructions").is_none());
    assert_eq!(shaped["input"][0]["role"].as_str(), Some("developer"));
    let bounded_id = must_some(shaped["input"][1]["call_id"].as_str(), "bounded call_id");
    assert!(bounded_id.len() <= 64);

    let input_b = RequestInput {
        account_id: "acct-B".to_owned(),
        compress_zstd: false,
        ..input_a
    };
    let cloaked_b = must_ok(engine.cloak(&input_b), "codex cloak B");
    assert!(cloaked_b.headers.get("X-Codex-Turn-State").is_none());
}

#[test]
fn antigravity_opencode_kimi_and_zhipu_cloak_profiles() {
    let engine = Engine::new(None);
    let now = fixed_now();

    let ag_body = serde_json::json!({
        "model": "gemini-2.5-pro",
        "request": {
            "systemInstruction": {
                "parts": [{"text": "You are Codex, a coding agent based on GPT-5. Help the user."}]
            },
            "contents": [{"role": "user", "parts": [{"text": "hi"}]}]
        }
    });
    let ag_out = must_ok(
        engine.cloak(&RequestInput {
            profile: Profile::Antigravity,
            method: "POST".to_owned(),
            path: "/v1internal:streamGenerateContent".to_owned(),
            body: must_ok(serde_json::to_vec(&ag_body), "ag body"),
            project_id: "cloud-proj-1".to_owned(),
            session_id: "sess-ag-1".to_owned(),
            now: Some(now),
            ..RequestInput::default()
        }),
        "antigravity cloak",
    );
    let ag_json: serde_json::Value = must_ok(serde_json::from_slice(&ag_out.body), "ag parsed");
    assert_eq!(ag_json["project"].as_str(), Some("cloud-proj-1"));
    let sys_text = must_some(
        ag_json["request"]["systemInstruction"]["parts"][0]["text"].as_str(),
        "ag sys",
    );
    assert!(sys_text.contains("You are a coding assistant"));
    assert!(!sys_text.contains("You are Codex"));

    let oc_out = must_ok(
        engine.cloak(&RequestInput {
            profile: Profile::OpenCodeCli,
            method: "POST".to_owned(),
            path: "/v1/chat/completions".to_owned(),
            working_dir: "/tmp/demo-repo".to_owned(),
            now: Some(now),
            ..RequestInput::default()
        }),
        "opencode cloak",
    );
    assert!(is_valid_opencode_session_id(&oc_out.session_id));
    assert_eq!(
        oc_out.headers.get("X-Opencode-Project"),
        Some(opencode_project_hash("/tmp/demo-repo").as_str())
    );
    assert!(oc_out.headers.get("Traceparent").is_some());
    assert!(oc_out.headers.get("B3").is_some());

    let kimi_chat = must_ok(
        engine.cloak(&RequestInput {
            profile: Profile::KimiCode,
            method: "POST".to_owned(),
            path: "/v1/chat/completions".to_owned(),
            account_id: "acct-kimi".to_owned(),
            ..RequestInput::default()
        }),
        "kimi chat cloak",
    );
    assert_eq!(kimi_chat.headers.get("X-Msh-Platform"), Some("kimi_cli"));

    let zhipu = must_ok(
        engine.cloak(&RequestInput {
            profile: Profile::ZhipuGlm,
            method: "POST".to_owned(),
            path: "/v1/chat/completions".to_owned(),
            ..RequestInput::default()
        }),
        "zhipu cloak",
    );
    let uncloaker = must_some(zhipu.uncloaker.as_ref(), "zhipu uncloaker");
    let (mapped_status, mapped_body) = must_ok(
        uncloaker.uncloak_unary(
            200,
            br#"{"success":false,"code":1308,"msg":"quota exhausted"}"#,
        ),
        "zhipu unwrap",
    );
    assert_eq!(mapped_status, 429);
    assert!(String::from_utf8_lossy(&mapped_body).contains("\"1308\""));

    let (keep_status, _, changed) = unwrap_zhipu_envelope(200, br#"{"id":"cmpl-1","choices":[]}"#);
    assert_eq!(keep_status, 200);
    assert!(!changed);
}
