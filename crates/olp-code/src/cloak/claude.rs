use std::collections::BTreeMap;
use std::sync::Arc;

use olp_platform::httpwire::RequestHeaderOrder;
use serde::Deserialize;
use serde_json::{Map, Value};
use sha2::{Digest as _, Sha256};
use uuid::Uuid;

pub use crate::cloak::claude_betas::build_claude_betas;
use crate::cloak::claude_cch::{
    ensure_claude_billing_cch_placeholder, generate_billing_header, sign_claude_body_cch,
};
use crate::cloak::claude_mcp_alias::alias_claude_tools;
use crate::cloak::claude_prompt::relocate_claude_system_prompt;
use crate::cloak::{
    CloakedRequest, Engine, Profile, RequestInput, ResponseUncloaker, sanitize_cross_client_headers,
};
use crate::crypto::{form_urlencode, parse_query_pairs, uuid_v5_oid};
use crate::headers::Headers;

pub const CLAUDE_CLI_VERSION: &str = "2.1.321";
pub const CLAUDE_USER_AGENT: &str = "claude-cli/2.1.321 (external, cli)";
const CLAUDE_PACKAGE_VERSION: &str = "0.128.0";
const CLAUDE_RUNTIME_VERSION: &str = "v26.12.1";
const CLAUDE_STAINLESS_OS: &str = "MacOS";
const CLAUDE_STAINLESS_ARCH: &str = "arm64";
const CLAUDE_STAINLESS_LANG: &str = "js";
const CLAUDE_STAINLESS_RUNTIME: &str = "node";
const CLAUDE_STAINLESS_TIMEOUT: &str = "600";
const CLAUDE_ANTHROPIC_VERSION: &str = "2023-06-01";

const CLAUDE_MESSAGES_HEADER_ORDER: &[&str] = &[
    "Accept",
    "Authorization",
    "Content-Type",
    "User-Agent",
    "X-Claude-Code-Session-Id",
    "X-Stainless-Arch",
    "X-Stainless-Lang",
    "X-Stainless-OS",
    "X-Stainless-Package-Version",
    "X-Stainless-Retry-Count",
    "X-Stainless-Runtime",
    "X-Stainless-Runtime-Version",
    "X-Stainless-Timeout",
    "anthropic-beta",
    "anthropic-dangerous-direct-browser-access",
    "anthropic-version",
    "x-app",
    "x-client-request-id",
    "Connection",
    "Host",
    "Accept-Encoding",
    "Content-Length",
];

const CLAUDE_COUNT_TOKENS_HEADER_ORDER: &[&str] = &[
    "Accept",
    "Authorization",
    "Content-Type",
    "User-Agent",
    "X-Claude-Code-Session-Id",
    "X-Stainless-Arch",
    "X-Stainless-Lang",
    "X-Stainless-OS",
    "X-Stainless-Package-Version",
    "X-Stainless-Retry-Count",
    "X-Stainless-Runtime",
    "X-Stainless-Runtime-Version",
    "anthropic-beta",
    "anthropic-dangerous-direct-browser-access",
    "anthropic-version",
    "x-app",
    "x-client-request-id",
    "Connection",
    "Host",
    "Accept-Encoding",
    "Content-Length",
];

#[derive(Debug, Clone, Copy, Default)]
pub struct ClaudeHeaderOrder;

impl RequestHeaderOrder for ClaudeHeaderOrder {
    fn header_order(&self, _method: &str, request_target: &str) -> Vec<String> {
        let list = if request_target.starts_with("/v1/messages/count_tokens")
            || request_target.contains("/count_tokens")
        {
            CLAUDE_COUNT_TOKENS_HEADER_ORDER
        } else {
            CLAUDE_MESSAGES_HEADER_ORDER
        };
        list.iter().map(|&s| s.to_owned()).collect()
    }
}

pub fn claude_wire_header_casing() -> BTreeMap<String, String> {
    BTreeMap::from([
        ("X-Stainless-Os".to_owned(), "X-Stainless-OS".to_owned()),
        ("Anthropic-Beta".to_owned(), "anthropic-beta".to_owned()),
        (
            "Anthropic-Version".to_owned(),
            "anthropic-version".to_owned(),
        ),
        ("X-App".to_owned(), "x-app".to_owned()),
        (
            "X-Client-Request-Id".to_owned(),
            "x-client-request-id".to_owned(),
        ),
        (
            "Anthropic-Dangerous-Direct-Browser-Access".to_owned(),
            "anthropic-dangerous-direct-browser-access".to_owned(),
        ),
    ])
}

pub(crate) fn cloak_claude(
    engine: &Engine,
    input: &RequestInput,
) -> Result<CloakedRequest, String> {
    let count_tokens = is_claude_count_tokens_path(&input.path);
    let session_id = resolve_claude_session_uuid(input);
    let mut body = input.body.clone();

    let mut uncloaker: Option<Arc<dyn ResponseUncloaker>> = None;
    if !count_tokens && !input.claude_code_native && !body.is_empty() {
        let secret = claude_identity_seed(input);
        let (aliased, table) = alias_claude_tools(&body, secret)?;
        body = aliased;
        if let Some(tbl) = table
            && !tbl.is_empty()
        {
            uncloaker = Some(Arc::new(tbl));
        }
    }

    if !body.is_empty() && !input.claude_code_native {
        body = apply_claude_payload_cloaking(engine, &body, input, &session_id, count_tokens)?;
    } else if !body.is_empty() && input.is_oauth {
        body = apply_claude_oauth_native_identity(&body, input, &session_id, count_tokens)?;
    }

    let suppressed = engine.suppressed_betas(&input.upstream_key);
    let headers = build_claude_headers(input, &body, &session_id, count_tokens, &suppressed);
    let query = ensure_claude_beta_query(&input.path, &input.query);
    Ok(CloakedRequest {
        headers,
        wire_headers: claude_wire_header_casing(),
        header_order: Some(Arc::new(ClaudeHeaderOrder)),
        query,
        body,
        content_encoded: String::new(),
        session_id,
        uncloaker,
    })
}

fn apply_claude_payload_cloaking(
    engine: &Engine,
    body: &[u8],
    input: &RequestInput,
    session_id: &str,
    count_tokens: bool,
) -> Result<Vec<u8>, String> {
    let device_id = derive_claude_device_id(claude_identity_seed(input), session_id);
    let account_uuid = resolve_claude_account_uuid(input);
    let updated = apply_claude_metadata_user_id(body, &device_id, &account_uuid, session_id)?;
    if count_tokens {
        return Ok(updated);
    }
    let first_user = extract_first_user_text(&updated);
    let prompt_id =
        uuid_v5_oid(format!("olp-claude-prompt\x00{session_id}").as_bytes()).to_string();
    let turn_origin = if input.is_subagent { "" } else { "human" };
    let billing = generate_billing_header(
        true,
        CLAUDE_CLI_VERSION,
        &first_user,
        "cli",
        "",
        input.is_subagent,
        &input.prev_request_id,
        &prompt_id,
        turn_origin,
    );
    let pinned_date = engine.date_pins.pin(session_id, engine.now(input.now));
    let relocated = relocate_claude_system_prompt(
        &updated,
        &billing,
        &pinned_date,
        input.is_oauth && !input.keep_caller_system,
    )?;
    sign_claude_body_cch(&relocated)
}

fn apply_claude_oauth_native_identity(
    body: &[u8],
    input: &RequestInput,
    session_id: &str,
    count_tokens: bool,
) -> Result<Vec<u8>, String> {
    let device_id = derive_claude_device_id(claude_identity_seed(input), session_id);
    let account_uuid = resolve_claude_account_uuid(input);
    let updated = apply_claude_metadata_user_id(body, &device_id, &account_uuid, session_id)?;
    if count_tokens {
        return Ok(updated);
    }
    let first_user = extract_first_user_text(&updated);
    let fallback_billing = generate_billing_header(
        true,
        CLAUDE_CLI_VERSION,
        &first_user,
        "cli",
        "",
        input.is_subagent,
        &input.prev_request_id,
        "",
        "",
    );
    let with_cch = ensure_claude_billing_cch_placeholder(&updated, &fallback_billing)?;
    sign_claude_body_cch(&with_cch)
}

fn build_claude_headers(
    input: &RequestInput,
    body: &[u8],
    session_id: &str,
    count_tokens: bool,
    suppressed: &[String],
) -> Headers {
    let mut h = sanitize_cross_client_headers(&input.headers, Profile::ClaudeCodeCli);
    let requested_betas = input.headers.values("anthropic-beta");

    let mut set = |name: &str, fallback: &str| {
        if input.claude_code_native {
            let existing = input.headers.get_trimmed(name);
            if !existing.is_empty() {
                h.set(name, existing);
                return;
            }
        }
        h.set(name, fallback);
    };

    set("User-Agent", CLAUDE_USER_AGENT);
    set("Anthropic-Version", CLAUDE_ANTHROPIC_VERSION);
    set("Anthropic-Dangerous-Direct-Browser-Access", "true");
    set("X-App", "cli");
    set("X-Stainless-Arch", CLAUDE_STAINLESS_ARCH);
    set("X-Stainless-Lang", CLAUDE_STAINLESS_LANG);
    set("X-Stainless-OS", CLAUDE_STAINLESS_OS);
    set("X-Stainless-Package-Version", CLAUDE_PACKAGE_VERSION);
    set("X-Stainless-Retry-Count", "0");
    set("X-Stainless-Runtime", CLAUDE_STAINLESS_RUNTIME);
    set("X-Stainless-Runtime-Version", CLAUDE_RUNTIME_VERSION);
    if count_tokens {
        h.remove_ci("X-Stainless-Timeout");
    } else {
        set("X-Stainless-Timeout", CLAUDE_STAINLESS_TIMEOUT);
    }
    h.set("X-Claude-Code-Session-Id", session_id);

    let existing_req_id = input.headers.get_trimmed("x-client-request-id");
    let req_id = if input.claude_code_native && !existing_req_id.is_empty() {
        existing_req_id
    } else {
        Uuid::new_v4().to_string()
    };
    h.set("X-Client-Request-Id", req_id);
    h.set("Accept", "application/json");
    h.set("Accept-Encoding", "gzip, deflate, br, zstd");
    h.set("Connection", "keep-alive");

    let betas = build_claude_betas(
        body,
        &requested_betas,
        input.is_oauth,
        input.is_subagent,
        count_tokens,
        suppressed,
    );
    h.remove_ci("Anthropic-Beta");
    if !betas.is_empty() {
        h.set("Anthropic-Beta", betas);
    }
    h
}

pub fn derive_claude_device_id(account_seed: &str, session_id: &str) -> String {
    let pool_slot = if session_id.is_empty() {
        0usize
    } else {
        let mut h = Sha256::new();
        h.update(b"olp-claude-slot\x00");
        h.update(session_id.as_bytes());
        usize::from(h.finalize()[0]) % 4
    };
    let mut sum = Sha256::new();
    sum.update(format!("olp-claude-device-v1\x00{account_seed}\x00{pool_slot}").as_bytes());
    hex::encode(sum.finalize())
}

pub fn apply_claude_metadata_user_id(
    body: &[u8],
    device_id: &str,
    account_uuid: &str,
    session_id: &str,
) -> Result<Vec<u8>, String> {
    let mut root: Map<String, Value> =
        serde_json::from_slice(body).map_err(|e| format!("parse claude body for metadata: {e}"))?;
    let mut meta: Map<String, Value> = match root.get("metadata") {
        Some(Value::Object(map)) => map.clone(),
        Some(Value::Null) | None => Map::new(),
        Some(_) => return Err("parse claude metadata object: expected object".to_owned()),
    };
    let existing = meta
        .get("user_id")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    let user_id_json = build_ordered_claude_user_id(&existing, device_id, account_uuid, session_id);
    meta.insert("user_id".to_owned(), Value::String(user_id_json));
    root.insert("metadata".to_owned(), Value::Object(meta));
    serde_json::to_vec(&root).map_err(|e| e.to_string())
}

fn build_ordered_claude_user_id(
    existing: &str,
    device_id: &str,
    account_uuid: &str,
    session_id: &str,
) -> String {
    let mut extras: Vec<(String, Value)> = Vec::new();
    let trimmed = existing.trim();
    if trimmed.starts_with('{')
        && let Ok(Value::Object(map)) = serde_json::from_str::<Value>(trimmed)
    {
        for (k, v) in map {
            if !matches!(k.as_str(), "device_id" | "account_uuid" | "session_id") {
                extras.push((k, v));
            }
        }
    }
    let mut out = String::new();
    out.push_str(r#"{"device_id":"#);
    out.push_str(&serde_json::to_string(device_id).unwrap_or_else(|_| "\"\"".to_owned()));
    out.push_str(r#","account_uuid":"#);
    out.push_str(&serde_json::to_string(account_uuid).unwrap_or_else(|_| "\"\"".to_owned()));
    out.push_str(r#","session_id":"#);
    out.push_str(&serde_json::to_string(session_id).unwrap_or_else(|_| "\"\"".to_owned()));
    for (k, v) in extras {
        out.push(',');
        out.push_str(&serde_json::to_string(&k).unwrap_or_else(|_| "\"\"".to_owned()));
        out.push(':');
        out.push_str(&serde_json::to_string(&v).unwrap_or_else(|_| "null".to_owned()));
    }
    out.push('}');
    out
}

pub fn resolve_claude_session_uuid(input: &RequestInput) -> String {
    for candidate in [
        input.headers.get_trimmed("X-Claude-Code-Session-Id"),
        input.session_id.trim().to_owned(),
        input.conversation_id.trim().to_owned(),
    ] {
        if candidate.is_empty() {
            continue;
        }
        if let Ok(parsed) = Uuid::parse_str(&candidate) {
            return parsed.to_string();
        }
        return uuid_v5_oid(format!("olp-claude-session\x00{candidate}").as_bytes()).to_string();
    }
    Uuid::new_v4().to_string()
}

pub fn resolve_claude_account_uuid(input: &RequestInput) -> String {
    let raw = input.account_uuid.trim();
    if !raw.is_empty() {
        let trimmed = raw.strip_prefix("claude:").unwrap_or(raw).trim();
        if let Ok(parsed) = Uuid::parse_str(trimmed) {
            return parsed.to_string();
        }
        return uuid_v5_oid(format!("olp-claude-account\x00{raw}").as_bytes()).to_string();
    }
    let seed = claude_identity_seed(input);
    uuid_v5_oid(format!("olp-claude-account\x00{seed}").as_bytes()).to_string()
}

fn claude_identity_seed(input: &RequestInput) -> &str {
    let acct = input.account_id.trim();
    if !acct.is_empty() {
        return acct;
    }
    let uuid = input.account_uuid.trim();
    if !uuid.is_empty() {
        return uuid;
    }
    "default"
}

pub fn extract_first_user_text(body: &[u8]) -> String {
    #[derive(Deserialize)]
    struct Msg {
        #[serde(default)]
        role: String,
        #[serde(default)]
        content: Value,
    }
    #[derive(Deserialize)]
    struct Root {
        #[serde(default)]
        messages: Vec<Msg>,
    }
    let Ok(parsed) = serde_json::from_slice::<Root>(body) else {
        return String::new();
    };
    for msg in parsed.messages {
        if msg.role != "user" {
            continue;
        }
        if let Some(s) = msg.content.as_str() {
            return s.to_owned();
        }
        if let Some(parts) = msg.content.as_array() {
            for part in parts {
                if part.get("type").and_then(Value::as_str) == Some("text")
                    && let Some(text) = part.get("text").and_then(Value::as_str)
                    && !text.is_empty()
                {
                    return text.to_owned();
                }
            }
        }
    }
    String::new()
}

fn ensure_claude_beta_query(path: &str, raw_query: &str) -> String {
    if !is_claude_messages_path(path) {
        return raw_query.to_owned();
    }
    let Some(mut pairs) = parse_query_pairs(raw_query) else {
        return if raw_query.is_empty() {
            "beta=true".to_owned()
        } else {
            format!("{raw_query}&beta=true")
        };
    };
    if !pairs.iter().any(|(k, v)| k == "beta" && !v.is_empty()) {
        pairs.retain(|(k, _)| k != "beta");
        pairs.push(("beta".to_owned(), "true".to_owned()));
    }
    pairs.sort_by(|a, b| a.0.cmp(&b.0));
    let refs: Vec<(&str, &str)> = pairs
        .iter()
        .map(|(k, v)| (k.as_str(), v.as_str()))
        .collect();
    form_urlencode(&refs)
}

fn is_claude_count_tokens_path(path: &str) -> bool {
    path.to_ascii_lowercase().contains("count_tokens")
}

fn is_claude_messages_path(path: &str) -> bool {
    let lower = path.trim_start_matches('/').to_ascii_lowercase();
    lower == "v1/messages" || lower == "messages" || lower.ends_with("/v1/messages")
}
