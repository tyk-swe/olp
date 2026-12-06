use std::collections::{BTreeMap, BTreeSet};

use serde_json::{Map, Value};
use uuid::Uuid;

use crate::cloak::{CloakedRequest, Engine, Profile, RequestInput, sanitize_cross_client_headers};
use crate::crypto::uuid_v5_oid;

pub const ANTIGRAVITY_VERSION: &str = "2.35.2";
pub const ANTIGRAVITY_CHANGELIST: &str = "1029311855";
pub const ANTIGRAVITY_USER_AGENT: &str =
    "antigravity/hub/2.35.2 (aidev_client; os_type=darwin; arch=arm64; cl=1029311855)";
pub const ANTIGRAVITY_ONBOARD_USER_AGENT: &str = "antigravity/hub/2.35.2 (aidev_client; os_type=darwin; arch=arm64; cl=1029311855) google-api-nodejs-client/10.3.0";
pub const ANTIGRAVITY_API_CLIENT_HEADER: &str = "gl-node/22.21.1";

pub fn reword_antigravity_prompt(text: &str, user_turn: bool) -> String {
    let mut out = text.to_owned();
    if !user_turn {
        out = strip_billing_lines(&out);
        out = replace_case_insensitive(
            &out,
            "built on anthropic's claude agent sdk",
            "built on an agent software toolkit",
        );
    }
    out = replace_codex_gpt5(&out);
    out = replace_case_insensitive(
        &out,
        "you are a coding agent running in the codex cli",
        "You are a coding assistant running in the terminal",
    );
    if !user_turn {
        out = replace_case_insensitive(&out, "you're hermes agent", "You are a coding assistant");
        out = replace_case_insensitive(&out, "you are hermes agent", "You are a coding assistant");
        out = replace_case_insensitive(
            &out,
            "an intelligent ai assistant created by nous research",
            "an intelligent AI assistant",
        );
        out = replace_case_insensitive(&out, "you are opencode", "You are a coding assistant");
        out = replace_running_inside_pi(&out);
    }
    out
}

fn strip_billing_lines(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for chunk in text.split_inclusive('\n') {
        if chunk
            .to_ascii_lowercase()
            .contains("x-anthropic-billing-header:")
        {
            continue;
        }
        out.push_str(chunk);
    }
    out
}

fn replace_case_insensitive(haystack: &str, needle_lower: &str, replacement: &str) -> String {
    let lower = haystack.to_ascii_lowercase();
    let mut out = String::with_capacity(haystack.len());
    let mut cursor = 0;
    while let Some(rel) = lower[cursor..].find(needle_lower) {
        let start = cursor + rel;
        out.push_str(&haystack[cursor..start]);
        out.push_str(replacement);
        cursor = start + needle_lower.len();
    }
    out.push_str(&haystack[cursor..]);
    out
}

fn replace_codex_gpt5(text: &str) -> String {
    let lower = text.to_ascii_lowercase();
    let prefix = "you are codex,";
    let mut out = String::with_capacity(text.len());
    let mut cursor = 0;
    while let Some(rel) = lower[cursor..].find(prefix) {
        let start = cursor + rel;
        let after_prefix = &lower[start + prefix.len()..];
        let ws_len = after_prefix
            .bytes()
            .take_while(u8::is_ascii_whitespace)
            .count();
        let after_ws = &after_prefix[ws_len..];
        let mid_len = if after_ws.starts_with("a coding") {
            Some("a coding".len())
        } else if after_ws.starts_with("an") {
            Some("an".len())
        } else {
            None
        };
        if let Some(m) = mid_len {
            let after_mid = &after_ws[m..];
            let trailing_space = after_mid
                .bytes()
                .take_while(u8::is_ascii_whitespace)
                .count();
            let suffix = "agent based on gpt-5";
            if trailing_space > 0 && after_mid[trailing_space..].starts_with(suffix) {
                let total = prefix.len() + ws_len + m + trailing_space + suffix.len();
                out.push_str(&text[cursor..start]);
                out.push_str("You are a coding assistant");
                cursor = start + total;
                continue;
            }
        }
        out.push_str(&text[cursor..start + prefix.len()]);
        cursor = start + prefix.len();
    }
    out.push_str(&text[cursor..]);
    out
}

fn replace_running_inside_pi(text: &str) -> String {
    let lower = text.to_ascii_lowercase();
    let needle = "a coding assistant running inside pi";
    let mut out = String::with_capacity(text.len());
    let mut cursor = 0;
    while let Some(rel) = lower[cursor..].find(needle) {
        let start = cursor + rel;
        let end = start + needle.len();
        let boundary = text[end..]
            .chars()
            .next()
            .is_none_or(|c| !(c.is_ascii_alphanumeric() || c == '_'));
        if boundary {
            out.push_str(&text[cursor..start]);
            out.push_str("a coding assistant");
            cursor = end;
        } else {
            out.push_str(&text[cursor..end]);
            cursor = end;
        }
    }
    out.push_str(&text[cursor..]);
    out
}

pub(crate) fn cloak_antigravity(
    engine: &Engine,
    input: &RequestInput,
) -> Result<CloakedRequest, String> {
    let mut headers = sanitize_cross_client_headers(&input.headers, Profile::Antigravity);
    headers.remove_ci("User-Agent");
    headers.remove_ci("X-Goog-Api-Client");
    if input.path.to_ascii_lowercase().contains("onboarduser") {
        headers.set("User-Agent", ANTIGRAVITY_ONBOARD_USER_AGENT);
    } else {
        headers.set("User-Agent", ANTIGRAVITY_USER_AGENT);
    }
    headers.set("X-Goog-Api-Client", ANTIGRAVITY_API_CLIENT_HEADER);
    headers.set("Content-Type", "application/json");

    let mut body = input.body.clone();
    if !body.is_empty() {
        let now_ms = engine.now(input.now).timestamp_millis();
        body = shape_antigravity_body(&body, input, now_ms)?;
    }
    Ok(CloakedRequest {
        headers,
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body,
        content_encoded: String::new(),
        session_id: String::new(),
        uncloaker: None,
    })
}

fn shape_antigravity_body(
    body: &[u8],
    input: &RequestInput,
    now_millis: i64,
) -> Result<Vec<u8>, String> {
    let Ok(mut envelope) = serde_json::from_slice::<Map<String, Value>>(body) else {
        return Ok(body.to_vec());
    };
    if !envelope.get("request").is_some_and(Value::is_object) {
        return Ok(body.to_vec());
    }
    if !input.project_id.is_empty() && string_field(&envelope, "project").is_empty() {
        envelope.insert(
            "project".to_owned(),
            Value::String(input.project_id.clone()),
        );
    }
    let mut model = string_field(&envelope, "model");
    if model.is_empty() && !input.model.is_empty() {
        model.clone_from(&input.model);
        envelope.insert("model".to_owned(), Value::String(model.clone()));
    }
    let Some(Value::Object(mut req_obj)) = envelope.remove("request") else {
        return Ok(body.to_vec());
    };
    reword_antigravity_request(&mut req_obj);
    apply_antigravity_envelope(&mut envelope, &mut req_obj, input, &model, now_millis);
    envelope.insert("request".to_owned(), Value::Object(req_obj));
    serialize_antigravity_payload(&envelope)
}

fn apply_antigravity_envelope(
    envelope: &mut Map<String, Value>,
    req_obj: &mut Map<String, Value>,
    input: &RequestInput,
    model: &str,
    now_millis: i64,
) {
    let seed = if !input.session_id.is_empty() {
        input.session_id.clone()
    } else if !input.conversation_id.is_empty() {
        input.conversation_id.clone()
    } else {
        Uuid::new_v4().to_string()
    };
    let cascade =
        uuid_v5_oid(format!("olp-ag-cascade\x00{}\x00{seed}", input.account_id).as_bytes())
            .to_string();
    let trajectory =
        uuid_v5_oid(format!("olp-ag-trajectory\x00{}\x00{seed}", input.account_id).as_bytes())
            .to_string();
    let (turns, results) = count_antigravity_progress(req_obj.get("contents"));
    let last_step = turns + results;

    if string_field(envelope, "requestId").is_empty() {
        envelope.insert(
            "requestId".to_owned(),
            Value::String(format!(
                "agent/{cascade}/{now_millis}/{trajectory}/{}",
                last_step + 1
            )),
        );
    }
    if string_field(envelope, "userAgent").is_empty() {
        envelope.insert(
            "userAgent".to_owned(),
            Value::String("antigravity".to_owned()),
        );
    }
    if string_field(envelope, "requestType").is_empty() {
        envelope.insert("requestType".to_owned(), Value::String("agent".to_owned()));
    }

    let mut labels = req_obj
        .remove("labels")
        .and_then(|v| match v {
            Value::Object(map) => Some(map),
            _ => None,
        })
        .unwrap_or_default();
    let set_if_empty = |map: &mut Map<String, Value>, k: &str, v: String| {
        if string_field(map, k).is_empty() && !v.is_empty() {
            map.insert(k.to_owned(), Value::String(v));
        }
    };
    set_if_empty(&mut labels, "cascade_id", cascade.clone());
    set_if_empty(&mut labels, "root_cascade_id", cascade);
    set_if_empty(&mut labels, "trajectory_id", trajectory.clone());
    set_if_empty(&mut labels, "request_id", format!("{trajectory}-{turns}"));
    set_if_empty(&mut labels, "last_step_index", last_step.to_string());
    let lower_model = model.to_ascii_lowercase();
    labels.insert(
        "used_claude".to_owned(),
        Value::String(lower_model.contains("claude").to_string()),
    );
    labels.insert(
        "used_claude_conservative".to_owned(),
        Value::String("false".to_owned()),
    );
    labels.insert(
        "used_non_gemini_model".to_owned(),
        Value::String((!lower_model.is_empty() && !lower_model.contains("gemini")).to_string()),
    );
    if !model.is_empty() && string_field(&labels, "model_enum").is_empty() {
        labels.insert("model_enum".to_owned(), Value::String(model.to_owned()));
    }
    req_obj.insert("labels".to_owned(), Value::Object(labels));
}

fn reword_antigravity_request(req_obj: &mut Map<String, Value>) {
    if let Some(sys) = req_obj
        .get_mut("systemInstruction")
        .and_then(Value::as_object_mut)
        && let Some(parts) = sys.get_mut("parts")
    {
        reword_antigravity_parts(parts, false);
    }
    if let Some(contents) = req_obj.get_mut("contents").and_then(Value::as_array_mut) {
        for item in contents {
            let Some(content) = item.as_object_mut() else {
                continue;
            };
            if string_field(content, "role") == "model" {
                continue;
            }
            if let Some(parts) = content.get_mut("parts") {
                reword_antigravity_parts(parts, true);
            }
        }
    }
}

fn reword_antigravity_parts(raw: &mut Value, user_turn: bool) {
    let Some(parts) = raw.as_array_mut() else {
        return;
    };
    for item in parts {
        let Some(part) = item.as_object_mut() else {
            continue;
        };
        if let Some(text) = part.get("text").and_then(Value::as_str).map(str::to_owned) {
            part.insert(
                "text".to_owned(),
                Value::String(reword_antigravity_prompt(&text, user_turn)),
            );
        }
    }
}

fn count_antigravity_progress(raw: Option<&Value>) -> (usize, usize) {
    let Some(Value::Array(contents)) = raw else {
        return (0, 0);
    };
    let mut turns = 0usize;
    let mut results = 0usize;
    for item in contents {
        let Some(c) = item.as_object() else {
            continue;
        };
        let is_model = string_field(c, "role") == "model";
        let mut generated = false;
        if let Some(Value::Array(parts)) = c.get("parts") {
            for p in parts {
                let Some(pm) = p.as_object() else {
                    continue;
                };
                if pm.contains_key("functionResponse") || pm.contains_key("function_response") {
                    results += 1;
                } else if is_model {
                    generated = true;
                }
            }
        }
        if generated {
            turns += 1;
        }
    }
    (turns, results)
}

fn key_order(kind: &str) -> &'static [&'static str] {
    match kind {
        "envelope" => &[
            "project",
            "requestId",
            "request",
            "model",
            "userAgent",
            "requestType",
        ],
        "request" => &[
            "contents",
            "systemInstruction",
            "tools",
            "labels",
            "generationConfig",
            "sessionId",
        ],
        "content" => &["role", "parts"],
        "part" => &[
            "text",
            "functionCall",
            "functionResponse",
            "thoughtSignature",
        ],
        "functionCall" => &["id", "name", "args"],
        "functionResponse" => &["id", "name", "response"],
        "tool" => &["functionDeclarations"],
        "declaration" => &["name", "description", "parameters"],
        "labels" => &[
            "cascade_id",
            "last_step_index",
            "model_enum",
            "request_id",
            "root_cascade_id",
            "trajectory_id",
            "used_claude",
            "used_claude_conservative",
            "used_non_gemini_model",
        ],
        "generationConfig" => &["maxOutputTokens", "thinkingConfig"],
        "thinkingConfig" => &["includeThoughts", "thinkingLevel"],
        _ => &[],
    }
}

fn child_kind(parent: &str, key: &str) -> &'static str {
    match (parent, key) {
        ("envelope", "request") => "request",
        ("request", "contents" | "systemInstruction") => "content",
        ("request", "tools") => "tool",
        ("request", "labels") => "labels",
        ("request", "generationConfig") => "generationConfig",
        ("content", "parts") => "part",
        ("part", "functionCall") => "functionCall",
        ("part", "functionResponse") => "functionResponse",
        ("tool", "functionDeclarations") => "declaration",
        ("generationConfig", "thinkingConfig") => "thinkingConfig",
        _ => "",
    }
}

fn serialize_antigravity_payload(envelope: &Map<String, Value>) -> Result<Vec<u8>, String> {
    let mut buf = Vec::new();
    write_ordered_object(&mut buf, envelope, "envelope")?;
    Ok(buf)
}

fn write_ordered_object(
    buf: &mut Vec<u8>,
    obj: &Map<String, Value>,
    kind: &str,
) -> Result<(), String> {
    let order = key_order(kind);
    let mut keys: Vec<&str> = Vec::with_capacity(obj.len());
    let mut seen: BTreeSet<&str> = BTreeSet::new();
    for &k in order {
        if obj.contains_key(k) {
            keys.push(k);
            seen.insert(k);
        }
    }
    let mut extra: Vec<&str> = obj
        .keys()
        .map(String::as_str)
        .filter(|k| !seen.contains(k))
        .collect();
    extra.sort_unstable();
    keys.extend(extra);

    buf.push(b'{');
    for (i, k) in keys.into_iter().enumerate() {
        if i > 0 {
            buf.push(b',');
        }
        let encoded_key = serde_json::to_vec(k).map_err(|e| e.to_string())?;
        buf.extend_from_slice(&encoded_key);
        buf.push(b':');
        if let Some(val) = obj.get(k) {
            write_ordered_value(buf, val, child_kind(kind, k))?;
        }
    }
    buf.push(b'}');
    Ok(())
}

fn write_ordered_value(buf: &mut Vec<u8>, val: &Value, kind: &str) -> Result<(), String> {
    match val {
        Value::Object(map) => write_ordered_object(buf, map, kind),
        Value::Array(items) => {
            buf.push(b'[');
            for (i, elem) in items.iter().enumerate() {
                if i > 0 {
                    buf.push(b',');
                }
                write_ordered_value(buf, elem, kind)?;
            }
            buf.push(b']');
            Ok(())
        }
        other => {
            let encoded = serde_json::to_vec(other).map_err(|e| e.to_string())?;
            buf.extend_from_slice(&encoded);
            Ok(())
        }
    }
}

fn string_field(map: &Map<String, Value>, key: &str) -> String {
    map.get(key)
        .and_then(Value::as_str)
        .map(|s| s.trim().to_owned())
        .unwrap_or_default()
}
