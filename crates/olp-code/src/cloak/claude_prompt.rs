use std::collections::BTreeMap;
use std::sync::Mutex;

use chrono::{DateTime, Duration, Utc};
use serde_json::{Map, Value};

use crate::cloak::claude_cch::{is_billing_header_text, strip_billing_line_from_text};

pub const CLAUDE_CODE_IDENTITY_PROMPT: &str =
    "You are Claude Code, Anthropic's official CLI for Claude.";
const DATE_PIN_MAX_ENTRIES: usize = 4096;
const DATE_PIN_TTL_HOURS: i64 = 24;
const MAX_CLAUDE_CACHE_BREAKPOINTS: usize = 4;

struct DatePinEntry {
    date: String,
    expires_at: DateTime<Utc>,
}

#[derive(Default)]
pub struct DatePinStore {
    entries: Mutex<BTreeMap<String, DatePinEntry>>,
}

impl DatePinStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn pin(&self, session_id: &str, now: DateTime<Utc>) -> String {
        let today = now.format("%Y-%m-%d").to_string();
        let key = session_id.trim();
        if key.is_empty() {
            return today;
        }
        let mut guard = self
            .entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(entry) = guard.get(key)
            && now < entry.expires_at
        {
            return entry.date.clone();
        }
        if guard.len() >= DATE_PIN_MAX_ENTRIES {
            guard.retain(|_, v| now < v.expires_at);
            if guard.len() >= DATE_PIN_MAX_ENTRIES {
                guard.clear();
            }
        }
        guard.insert(
            key.to_owned(),
            DatePinEntry {
                date: today.clone(),
                expires_at: now + Duration::hours(DATE_PIN_TTL_HOURS),
            },
        );
        today
    }
}

pub fn relocate_claude_system_prompt(
    body: &[u8],
    billing_header: &str,
    pinned_date: &str,
    relocate_caller_system: bool,
) -> Result<Vec<u8>, String> {
    let mut root: Map<String, Value> = serde_json::from_slice(body)
        .map_err(|e| format!("parse claude body for system prompt: {e}"))?;
    let caller_blocks = extract_caller_system_blocks(root.get("system"));
    let mut top_system: Vec<Value> = Vec::new();
    if !billing_header.is_empty() {
        top_system.push(serde_json::json!({"type": "text", "text": billing_header}));
    }
    let mut identity_block = Map::new();
    identity_block.insert("type".to_owned(), Value::String("text".to_owned()));
    identity_block.insert(
        "text".to_owned(),
        Value::String(CLAUDE_CODE_IDENTITY_PROMPT.to_owned()),
    );
    if can_attach_identity_cache_control(&root, &caller_blocks, relocate_caller_system) {
        identity_block.insert(
            "cache_control".to_owned(),
            serde_json::json!({"type": "ephemeral"}),
        );
    }
    top_system.push(Value::Object(identity_block));

    if relocate_caller_system {
        if let Some(messages) = root.get("messages").cloned()
            && let Some(relocated) =
                prepend_system_reminder_to_first_user(messages, &caller_blocks, pinned_date)
        {
            root.insert("messages".to_owned(), relocated);
        }
    } else {
        for blk in caller_blocks {
            top_system.push(Value::Object(blk));
        }
    }
    root.insert("system".to_owned(), Value::Array(top_system));
    serde_json::to_vec(&root).map_err(|e| e.to_string())
}

fn extract_caller_system_blocks(raw: Option<&Value>) -> Vec<Map<String, Value>> {
    let Some(val) = raw else {
        return Vec::new();
    };
    match val {
        Value::String(s) => {
            let text = strip_billing_line_from_text(s);
            if text.trim().is_empty() || text.trim() == CLAUDE_CODE_IDENTITY_PROMPT {
                return Vec::new();
            }
            let mut blk = Map::new();
            blk.insert("type".to_owned(), Value::String("text".to_owned()));
            blk.insert("text".to_owned(), Value::String(text));
            vec![blk]
        }
        Value::Array(items) => {
            let mut out = Vec::with_capacity(items.len());
            for item in items {
                let Some(mut blk) = item.as_object().cloned() else {
                    continue;
                };
                if blk.get("type").and_then(Value::as_str) == Some("text") {
                    let mut text = blk
                        .get("text")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_owned();
                    if is_billing_header_text(&text) {
                        let rest = strip_billing_line_from_text(&text);
                        if rest.is_empty() {
                            continue;
                        }
                        blk.insert("text".to_owned(), Value::String(rest.clone()));
                        text = rest;
                    }
                    if text.trim() == CLAUDE_CODE_IDENTITY_PROMPT {
                        continue;
                    }
                }
                out.push(blk);
            }
            out
        }
        _ => Vec::new(),
    }
}

fn prepend_system_reminder_to_first_user(
    raw_messages: Value,
    caller_blocks: &[Map<String, Value>],
    pinned_date: &str,
) -> Option<Value> {
    if caller_blocks.is_empty() && pinned_date.is_empty() {
        return None;
    }
    let Value::Array(mut messages) = raw_messages else {
        return None;
    };
    if messages.is_empty() {
        return None;
    }
    let mut reminders: Vec<Value> = Vec::new();
    if !pinned_date.is_empty() {
        reminders.push(serde_json::json!({
            "type": "text",
            "text": format!("<system-reminder>\n# currentDate\nToday's date is {pinned_date}.\n</system-reminder>")
        }));
    }
    for blk in caller_blocks {
        let text = blk.get("text").and_then(Value::as_str).unwrap_or_default();
        if text.trim().is_empty() {
            continue;
        }
        reminders.push(serde_json::json!({
            "type": "text",
            "text": format!("<system-reminder>\n{text}\n</system-reminder>")
        }));
    }
    if reminders.is_empty() {
        return None;
    }
    for msg in &mut messages {
        let Some(obj) = msg.as_object_mut() else {
            continue;
        };
        if obj.get("role").and_then(Value::as_str) != Some("user") {
            continue;
        }
        let existing = match obj.remove("content") {
            Some(Value::String(s)) => vec![serde_json::json!({"type": "text", "text": s})],
            Some(Value::Array(arr)) => arr,
            _ => Vec::new(),
        };
        reminders.extend(existing);
        obj.insert("content".to_owned(), Value::Array(reminders));
        return Some(Value::Array(messages));
    }
    None
}

fn can_attach_identity_cache_control(
    root: &Map<String, Value>,
    caller_blocks: &[Map<String, Value>],
    relocate_caller_system: bool,
) -> bool {
    if root.get("cache_control").is_some_and(|v| !v.is_null()) {
        return false;
    }
    let Some(mut total) = count_value_cache_controls(root.get("tools"), false) else {
        return false;
    };
    if !relocate_caller_system {
        let Some(n) = count_map_cache_controls(caller_blocks) else {
            return false;
        };
        total += n;
    }
    if let Some(Value::Array(messages)) = root.get("messages") {
        for msg in messages {
            if let Some(content) = msg.get("content") {
                let Some(n) = count_value_cache_controls(Some(content), true) else {
                    return false;
                };
                total += n;
            }
        }
    }
    total < MAX_CLAUDE_CACHE_BREAKPOINTS
}

fn count_value_cache_controls(raw: Option<&Value>, reject_non_default_ttl: bool) -> Option<usize> {
    let Some(Value::Array(blocks)) = raw else {
        return Some(0);
    };
    let mut count = 0usize;
    for blk in blocks {
        let Some(obj) = blk.as_object() else {
            continue;
        };
        if inspect_cache_control(obj.get("cache_control"), reject_non_default_ttl)? {
            count += 1;
        }
        if matches!(
            obj.get("type").and_then(Value::as_str),
            Some("tool_result" | "search_result" | "mcp_tool_result")
        ) {
            count += count_value_cache_controls(obj.get("content"), reject_non_default_ttl)?;
        }
    }
    Some(count)
}

fn count_map_cache_controls(blocks: &[Map<String, Value>]) -> Option<usize> {
    let mut count = 0usize;
    for blk in blocks {
        if inspect_cache_control(blk.get("cache_control"), true)? {
            count += 1;
        }
    }
    Some(count)
}

fn inspect_cache_control(raw: Option<&Value>, reject_non_default_ttl: bool) -> Option<bool> {
    let Some(val) = raw else {
        return Some(false);
    };
    if val.is_null() {
        return Some(false);
    }
    let obj = val.as_object()?;
    if reject_non_default_ttl
        && let Some(ttl) = obj.get("ttl").and_then(Value::as_str)
        && !ttl.is_empty()
        && ttl != "5m"
    {
        return None;
    }
    Some(true)
}
