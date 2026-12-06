use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use chrono::{DateTime, Duration, Utc};
use olp_platform::httpwire::{ContentEncoding, encode};
use serde_json::{Map, Value};
use sha2::{Digest as _, Sha256};
use uuid::Uuid;

use crate::cloak::{CloakedRequest, Engine, Profile, RequestInput, sanitize_cross_client_headers};
use crate::headers::Headers;

pub const CODEX_VERSION: &str = "0.154.0";
pub const CODEX_TUI_ORIGINATOR: &str = "codex-tui";
pub const CODEX_USER_AGENT: &str =
    "codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)";
pub const CODEX_HTTP_BETA: &str = "responses=experimental";
pub const CODEX_WEBSOCKET_BETA: &str = "responses_websockets=2026-02-06";
const CODEX_DEFAULT_PROMPT: &str = "You are a helpful coding assistant.";

const TURN_STATE_TTL_HOURS: i64 = 2;
const TURN_STATE_MAX_ENTRIES: usize = 4096;

#[derive(Clone)]
struct TurnStateRecord {
    account_id: String,
    state: String,
    updated_at: DateTime<Utc>,
}

struct TurnStateInner {
    by_turn: BTreeMap<String, TurnStateRecord>,
    by_state: BTreeMap<String, TurnStateRecord>,
}

pub struct TurnStateStore {
    inner: Mutex<TurnStateInner>,
    clock: Option<Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>>,
}

impl TurnStateStore {
    pub fn new(clock: Option<Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>>) -> Self {
        Self {
            inner: Mutex::new(TurnStateInner {
                by_turn: BTreeMap::new(),
                by_state: BTreeMap::new(),
            }),
            clock,
        }
    }

    fn now(&self) -> DateTime<Utc> {
        self.clock.as_ref().map_or_else(Utc::now, |c| c())
    }

    pub fn capture(&self, account_id: &str, session_id: &str, headers: &Headers) {
        let acct = account_id.trim();
        let sess = session_id.trim();
        let state = headers.get_trimmed("X-Codex-Turn-State");
        if acct.is_empty() || state.is_empty() {
            return;
        }
        let now = self.now();
        let mut guard = self
            .inner
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if guard.by_state.len() >= TURN_STATE_MAX_ENTRIES
            || guard.by_turn.len() >= TURN_STATE_MAX_ENTRIES
        {
            evict_expired(&mut guard, now);
        }
        let rec = TurnStateRecord {
            account_id: acct.to_owned(),
            state: state.clone(),
            updated_at: now,
        };
        guard.by_state.insert(state, rec.clone());
        if !sess.is_empty() {
            guard.by_turn.insert(format!("{acct}\x00{sess}"), rec);
        }
    }

    pub fn get(&self, account_id: &str, session_id: &str) -> String {
        let acct = account_id.trim();
        let sess = session_id.trim();
        if acct.is_empty() || sess.is_empty() {
            return String::new();
        }
        let now = self.now();
        let mut guard = self
            .inner
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let key = format!("{acct}\x00{sess}");
        let ttl = Duration::hours(TURN_STATE_TTL_HOURS);
        let Some(rec) = guard.by_turn.get_mut(&key) else {
            return String::new();
        };
        if now.signed_duration_since(rec.updated_at) > ttl {
            guard.by_turn.remove(&key);
            return String::new();
        }
        rec.updated_at = now;
        rec.state.clone()
    }

    pub fn belongs_to_account(&self, account_id: &str, state: &str) -> bool {
        if account_id.is_empty() || state.is_empty() {
            return false;
        }
        let now = self.now();
        let mut guard = self
            .inner
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let ttl = Duration::hours(TURN_STATE_TTL_HOURS);
        let Some(rec) = guard.by_state.get(state) else {
            return false;
        };
        if now.signed_duration_since(rec.updated_at) > ttl {
            guard.by_state.remove(state);
            return false;
        }
        rec.account_id == account_id
    }
}

fn evict_expired(inner: &mut TurnStateInner, now: DateTime<Utc>) {
    let ttl = Duration::hours(TURN_STATE_TTL_HOURS);
    inner
        .by_state
        .retain(|_, v| now.signed_duration_since(v.updated_at) <= ttl);
    inner
        .by_turn
        .retain(|_, v| now.signed_duration_since(v.updated_at) <= ttl);
    if inner.by_state.len() >= TURN_STATE_MAX_ENTRIES {
        inner.by_state.clear();
    }
    if inner.by_turn.len() >= TURN_STATE_MAX_ENTRIES {
        inner.by_turn.clear();
    }
}

pub(crate) fn cloak_codex(engine: &Engine, input: &RequestInput) -> Result<CloakedRequest, String> {
    let mut body = input.body.clone();
    let session_id = resolve_codex_session_id(input, &body);
    let mut model = input.model.trim().to_owned();
    let mut tier = input.service_tier.trim().to_owned();

    if !body.is_empty() {
        let (shaped, detected_model, detected_tier) =
            shape_codex_body(&body, &session_id, !input.is_translated)?;
        body = shaped;
        if model.is_empty() {
            model = detected_model;
        }
        if tier.is_empty() {
            tier = detected_tier;
        }
    }

    let turn_state = lookup_codex_turn_state(engine, input, &session_id);
    let mut headers = build_codex_headers(input, &session_id, &model, &tier, &turn_state);
    let mut content_encoded = String::new();
    if input.compress_zstd
        && !input.is_websocket
        && !body.is_empty()
        && is_codex_responses_path(&input.path)
    {
        let compressed = encode(&body, ContentEncoding::Zstd, None).map_err(|e| e.to_string())?;
        if compressed.len() < body.len() {
            body = compressed;
            "zstd".clone_into(&mut content_encoded);
            headers.set("Content-Encoding", "zstd");
        }
    }

    Ok(CloakedRequest {
        headers,
        wire_headers: BTreeMap::new(),
        header_order: None,
        query: input.query.clone(),
        body,
        content_encoded,
        session_id,
        uncloaker: None,
    })
}

fn lookup_codex_turn_state(engine: &Engine, input: &RequestInput, session_id: &str) -> String {
    let explicit = input.turn_state.trim();
    if !explicit.is_empty() {
        return explicit.to_owned();
    }
    if !input.account_id.is_empty() {
        let existing = input.headers.get_trimmed("X-Codex-Turn-State");
        if !existing.is_empty()
            && engine
                .turn_states
                .belongs_to_account(&input.account_id, &existing)
        {
            return existing;
        }
        return engine.turn_states.get(&input.account_id, session_id);
    }
    String::new()
}

fn build_codex_headers(
    input: &RequestInput,
    session_id: &str,
    model: &str,
    tier: &str,
    turn_state: &str,
) -> Headers {
    let mut h = sanitize_cross_client_headers(&input.headers, Profile::CodexCli);
    for drop_name in [
        "User-Agent",
        "Originator",
        "Session_id",
        "Conversation_id",
        "X-Codex-Turn-State",
        "X-Codex-Routing-Hint",
    ] {
        h.remove_ci(drop_name);
    }
    h.set("User-Agent", CODEX_USER_AGENT);
    h.set("Originator", CODEX_TUI_ORIGINATOR);
    let version = input.headers.get_trimmed("Version");
    if version.is_empty() {
        h.set("Version", CODEX_VERSION);
    } else {
        h.set("Version", version);
    }
    if input.is_websocket {
        h.set("Openai-Beta", CODEX_WEBSOCKET_BETA);
    } else {
        h.set("Openai-Beta", CODEX_HTTP_BETA);
        h.set(
            "Accept",
            if input.stream {
                "text/event-stream"
            } else {
                "application/json"
            },
        );
        h.set("Accept-Encoding", "gzip, deflate, br, zstd");
        h.set("Connection", "Keep-Alive");
    }
    if !session_id.is_empty() {
        h.set("Session-Id", session_id);
        h.set("Thread-Id", session_id);
    }
    if !model.is_empty() {
        let hint = if tier.is_empty() {
            format!("model={model}")
        } else {
            format!("model={model};tier={tier}")
        };
        h.set("X-Codex-Routing-Hint", hint);
    }
    if !turn_state.is_empty() && !input.is_websocket {
        h.set("X-Codex-Turn-State", turn_state);
    }
    h
}

fn shape_codex_body(
    body: &[u8],
    session_id: &str,
    native: bool,
) -> Result<(Vec<u8>, String, String), String> {
    let Ok(mut m) = serde_json::from_slice::<Map<String, Value>>(body) else {
        return Ok((body.to_vec(), String::new(), String::new()));
    };
    if !native {
        for key in [
            "max_output_tokens",
            "max_completion_tokens",
            "temperature",
            "top_p",
            "previous_response_id",
            "user",
            "safety_identifier",
            "prompt_cache_options",
        ] {
            m.remove(key);
        }
    }
    if let Some(tier) = m
        .get("service_tier")
        .and_then(Value::as_str)
        .map(str::to_owned)
    {
        if tier == "fast" {
            m.insert(
                "service_tier".to_owned(),
                Value::String("priority".to_owned()),
            );
        } else if tier != "priority" && tier != "ultrafast" {
            m.remove("service_tier");
        }
    }
    let model = m
        .get("model")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    let tier = m
        .get("service_tier")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    normalize_codex_input_and_instructions(&mut m, &model, session_id, native);
    if !native {
        m.insert("store".to_owned(), Value::Bool(false));
        m.insert("stream".to_owned(), Value::Bool(true));
        ensure_codex_reasoning_include(&mut m);
    }
    let out = serde_json::to_vec(&m).map_err(|e| e.to_string())?;
    Ok((out, model, tier))
}

fn normalize_codex_input_and_instructions(
    m: &mut Map<String, Value>,
    model: &str,
    session_id: &str,
    native: bool,
) {
    if let Some(s) = m.get("input").and_then(Value::as_str).map(str::to_owned) {
        m.insert(
            "input".to_owned(),
            serde_json::json!([{
                "type": "message",
                "role": "user",
                "content": [{"type": "input_text", "text": s}]
            }]),
        );
    }
    let mut input = m
        .get("input")
        .and_then(Value::as_array)
        .map(|items| normalize_codex_items(items));
    if m.get("prompt_cache_key")
        .and_then(Value::as_str)
        .is_none_or(|k| k.trim().is_empty())
        && !session_id.is_empty()
    {
        m.insert(
            "prompt_cache_key".to_owned(),
            Value::String(session_id.to_owned()),
        );
    }
    let mut instructions = m
        .get("instructions")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    if instructions.trim().is_empty() && !native {
        CODEX_DEFAULT_PROMPT.clone_into(&mut instructions);
    }
    if !instructions.is_empty() && codex_instructions_after_input(model) {
        let dev_msg = serde_json::json!({
            "type": "message",
            "role": "developer",
            "content": [{"type": "input_text", "text": instructions}]
        });
        let mut list = input.unwrap_or_default();
        list.insert(0, dev_msg);
        input = Some(list);
        m.remove("instructions");
    } else if !instructions.is_empty() {
        m.insert("instructions".to_owned(), Value::String(instructions));
    }
    if let Some(items) = input {
        m.insert("input".to_owned(), Value::Array(items));
    }
}

fn normalize_codex_items(items: &[Value]) -> Vec<Value> {
    let mut out = Vec::with_capacity(items.len());
    for raw in items {
        let Some(mut obj) = raw.as_object().cloned() else {
            out.push(raw.clone());
            continue;
        };
        if obj.get("type").and_then(Value::as_str) == Some("item_reference") {
            continue;
        }
        if let Some(call_id) = obj.get("call_id").and_then(Value::as_str)
            && call_id.len() > 64
        {
            obj.insert(
                "call_id".to_owned(),
                Value::String(bound_codex_call_id(call_id)),
            );
        }
        if obj.get("role").and_then(Value::as_str) == Some("system") {
            obj.insert("role".to_owned(), Value::String("developer".to_owned()));
        }
        out.push(Value::Object(obj));
    }
    out
}

fn ensure_codex_reasoning_include(m: &mut Map<String, Value>) {
    let effort = m
        .get("reasoning")
        .and_then(Value::as_object)
        .and_then(|r| r.get("effort"))
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    if effort == "ultra"
        && let Some(reasoning) = m.get_mut("reasoning").and_then(Value::as_object_mut)
    {
        reasoning.insert("effort".to_owned(), Value::String("max".to_owned()));
    }
    if effort == "none" {
        m.remove("include");
        return;
    }
    let mut include = m
        .get("include")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    if !include
        .iter()
        .any(|item| item.as_str() == Some("reasoning.encrypted_content"))
    {
        include.push(Value::String("reasoning.encrypted_content".to_owned()));
        m.insert("include".to_owned(), Value::Array(include));
    }
}

pub fn bound_codex_call_id(id: &str) -> String {
    if id.len() <= 64 {
        id.to_owned()
    } else {
        hex::encode(Sha256::digest(id.trim().as_bytes()))
    }
}

pub fn codex_instructions_after_input(model: &str) -> bool {
    let name = model
        .rsplit('/')
        .next()
        .unwrap_or(model)
        .trim()
        .to_ascii_lowercase();
    let Some(rest) = name.strip_prefix("gpt-") else {
        return false;
    };
    let digits_end = rest
        .find(|c: char| !c.is_ascii_digit())
        .unwrap_or(rest.len());
    let Ok(major) = rest[..digits_end].parse::<u32>() else {
        return false;
    };
    let after = &rest[digits_end..];
    let (minor, tail) = if let Some(dot) = after.strip_prefix('.') {
        let end = dot.find(|c: char| !c.is_ascii_digit()).unwrap_or(dot.len());
        let Ok(m) = dot[..end].parse::<u32>() else {
            return false;
        };
        (m, &dot[end..])
    } else {
        (0, after)
    };
    (tail.is_empty() || tail.starts_with('-')) && (major > 6 || (major == 6 && minor >= 2))
}

fn resolve_codex_session_id(input: &RequestInput, body: &[u8]) -> String {
    if !body.is_empty()
        && let Ok(val) = serde_json::from_slice::<Value>(body)
        && let Some(key) = val.get("prompt_cache_key").and_then(Value::as_str)
        && !key.trim().is_empty()
    {
        return key.trim().to_owned();
    }
    for candidate in [
        input.headers.get_trimmed("Session-Id"),
        input.headers.get_trimmed("Thread-Id"),
        input.session_id.trim().to_owned(),
        input.conversation_id.trim().to_owned(),
    ] {
        if !candidate.is_empty() {
            return candidate;
        }
    }
    Uuid::new_v4().to_string()
}

fn is_codex_responses_path(path: &str) -> bool {
    let lower = path.trim_matches('/').to_ascii_lowercase();
    lower == "responses" || lower.ends_with("/responses")
}
