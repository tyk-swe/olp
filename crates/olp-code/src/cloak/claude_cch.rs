use serde_json::{Map, Value};
use sha2::{Digest as _, Sha256};

use crate::cloak::claude::CLAUDE_CLI_VERSION;
use crate::crypto::xxhash64;

const CLAUDE_FINGERPRINT_SALT: &str = "59cf53e54c78";
const CLAUDE_CCH_SEED: u64 = 0x4D65_9218_E32A_3268;
const CLAUDE_CCH_LENGTH: usize = 5;
const CLAUDE_CCH_ZERO: &[u8; 5] = b"00000";
pub const BILLING_HEADER_PREFIX: &str = "x-anthropic-billing-header:";

pub fn compute_claude_build_hash(first_user_text: &str, version: &str) -> String {
    let units: Vec<u16> = first_user_text.encode_utf16().collect();
    let sampled: [u16; 3] = [
        units.get(4).copied().unwrap_or(u16::from(b'0')),
        units.get(7).copied().unwrap_or(u16::from(b'0')),
        units.get(20).copied().unwrap_or(u16::from(b'0')),
    ];
    let sampled_str = String::from_utf16_lossy(&sampled);
    let input = format!("{CLAUDE_FINGERPRINT_SALT}{sampled_str}{version}");
    let sum = Sha256::digest(input.as_bytes());
    hex::encode(sum)[..3].to_owned()
}

#[allow(
    clippy::too_many_arguments,
    reason = "matches exact Claude Code billing header field layout"
)]
pub fn generate_billing_header(
    cch_signing: bool,
    version: &str,
    first_user_text: &str,
    entrypoint: &str,
    workload: &str,
    is_subagent: bool,
    prev_req: &str,
    prompt_id: &str,
    turn_origin: &str,
) -> String {
    let entrypoint = if entrypoint.is_empty() {
        "cli"
    } else {
        entrypoint
    };
    let version = if version.is_empty() {
        CLAUDE_CLI_VERSION
    } else {
        version
    };
    let build_hash = compute_claude_build_hash(first_user_text, version);
    let mut b = format!(
        "{BILLING_HEADER_PREFIX} cc_version={version}.{build_hash}; cc_entrypoint={entrypoint};"
    );
    if cch_signing {
        b.push_str(" cch=00000;");
    }
    if !workload.is_empty() {
        b.push_str(" cc_workload=");
        b.push_str(workload);
        b.push(';');
    }
    if is_subagent {
        b.push_str(" cc_is_subagent=true;");
    }
    if cch_signing {
        if !prev_req.is_empty() {
            b.push_str(" cc_prev_req=");
            b.push_str(prev_req);
            b.push(';');
        }
        if !prompt_id.is_empty() {
            b.push_str(" cc_prompt_id=");
            b.push_str(prompt_id);
            b.push(';');
        }
        if turn_origin == "human" {
            b.push_str(" cc_turn_origin=human;");
        }
    }
    b
}

pub fn ensure_claude_billing_cch_placeholder(
    body: &[u8],
    fallback_billing: &str,
) -> Result<Vec<u8>, String> {
    if find_cch_digits_offset(body).is_some() {
        return Ok(body.to_vec());
    }
    let mut root: Map<String, Value> = serde_json::from_slice(body)
        .map_err(|e| format!("parse claude request for cch placeholder: {e}"))?;
    let Some(sys_val) = root.get("system").cloned() else {
        if fallback_billing.is_empty() {
            return Ok(body.to_vec());
        }
        let block = serde_json::json!([{"type": "text", "text": fallback_billing}]);
        root.insert("system".to_owned(), block);
        return serde_json::to_vec(&root).map_err(|e| e.to_string());
    };
    let Some(updated) = ensure_system_billing_placeholder(sys_val, fallback_billing) else {
        return Ok(body.to_vec());
    };
    root.insert("system".to_owned(), updated);
    serde_json::to_vec(&root).map_err(|e| e.to_string())
}

fn ensure_system_billing_placeholder(sys_val: Value, fallback_billing: &str) -> Option<Value> {
    match sys_val {
        Value::String(s) => {
            if is_billing_header_text(&s) {
                return insert_cch_placeholder(&s).map(Value::String);
            }
            if fallback_billing.is_empty() {
                return None;
            }
            Some(serde_json::json!([
                {"type": "text", "text": fallback_billing},
                {"type": "text", "text": s}
            ]))
        }
        Value::Array(mut blocks) => {
            if let Some(first) = blocks.first_mut()
                && let Some(obj) = first.as_object_mut()
                && let Some(text) = obj.get("text").and_then(Value::as_str).map(str::to_owned)
                && is_billing_header_text(&text)
            {
                let with_cch = insert_cch_placeholder(&text)?;
                obj.insert("text".to_owned(), Value::String(with_cch));
                return Some(Value::Array(blocks));
            }
            if fallback_billing.is_empty() {
                return None;
            }
            blocks.insert(
                0,
                serde_json::json!({"type": "text", "text": fallback_billing}),
            );
            Some(Value::Array(blocks))
        }
        _ => None,
    }
}

fn insert_cch_placeholder(billing_text: &str) -> Option<String> {
    if find_cch_in_bytes(billing_text.as_bytes()).is_some() {
        return None;
    }
    let idx = billing_text.find("cc_entrypoint=")?;
    let semi = billing_text[idx..].find(';')?;
    let at = idx + semi + 1;
    Some(format!(
        "{} cch=00000;{}",
        &billing_text[..at],
        &billing_text[at..]
    ))
}

pub fn sign_claude_body_cch(body: &[u8]) -> Result<Vec<u8>, String> {
    let Some(offset) = find_cch_digits_offset(body) else {
        return Ok(body.to_vec());
    };
    let mut unsigned = body.to_vec();
    unsigned[offset..offset + CLAUDE_CCH_LENGTH].copy_from_slice(CLAUDE_CCH_ZERO);
    let normalized =
        normalize_cch_input(&unsigned).map_err(|e| format!("normalize claude cch input: {e}"))?;
    let hash = xxhash64(&normalized, CLAUDE_CCH_SEED);
    let cch = format!("{:05x}", hash & 0xFFFFF);
    unsigned[offset..offset + CLAUDE_CCH_LENGTH].copy_from_slice(cch.as_bytes());
    Ok(unsigned)
}

pub fn strip_billing_header(body: &[u8]) -> Vec<u8> {
    if body.is_empty()
        || !body
            .windows(BILLING_HEADER_PREFIX.len())
            .any(|w| w == BILLING_HEADER_PREFIX.as_bytes())
    {
        return body.to_vec();
    }
    let Ok(mut root) = serde_json::from_slice::<Map<String, Value>>(body) else {
        return body.to_vec();
    };
    let Some(sys_val) = root.get("system").cloned() else {
        return body.to_vec();
    };
    match sys_val {
        Value::String(s) => {
            if !is_billing_header_text(&s) {
                return body.to_vec();
            }
            let cleaned = strip_billing_line_from_text(&s);
            if cleaned.is_empty() {
                root.remove("system");
            } else {
                root.insert("system".to_owned(), Value::String(cleaned));
            }
            serde_json::to_vec(&root).unwrap_or_else(|_| body.to_vec())
        }
        Value::Array(blocks) => {
            let (kept, changed) = strip_billing_blocks(blocks);
            if !changed {
                return body.to_vec();
            }
            if kept.is_empty() {
                root.remove("system");
            } else {
                root.insert("system".to_owned(), Value::Array(kept));
            }
            serde_json::to_vec(&root).unwrap_or_else(|_| body.to_vec())
        }
        _ => body.to_vec(),
    }
}

fn strip_billing_blocks(blocks: Vec<Value>) -> (Vec<Value>, bool) {
    let mut kept = Vec::with_capacity(blocks.len());
    let mut changed = false;
    for mut block in blocks {
        if let Some(obj) = block.as_object_mut()
            && obj.get("type").and_then(Value::as_str) == Some("text")
            && let Some(text) = obj.get("text").and_then(Value::as_str).map(str::to_owned)
            && is_billing_header_text(&text)
        {
            changed = true;
            let rest = strip_billing_line_from_text(&text);
            if !rest.is_empty() {
                obj.insert("text".to_owned(), Value::String(rest));
                kept.push(block);
            }
            continue;
        }
        kept.push(block);
    }
    (kept, changed)
}

pub fn is_billing_header_text(text: &str) -> bool {
    text.trim_start().starts_with(BILLING_HEADER_PREFIX)
}

pub fn strip_billing_line_from_text(text: &str) -> String {
    let trimmed = text.trim_start();
    if !trimmed.starts_with(BILLING_HEADER_PREFIX) {
        return text.to_owned();
    }
    let Some((_, rest)) = trimmed.split_once('\n') else {
        return String::new();
    };
    rest.trim_start_matches(['\r', '\n']).to_owned()
}

pub fn find_cch_digits_offset(body: &[u8]) -> Option<usize> {
    let (span_start, span_end) = find_billing_string_span(body)?;
    let rel = find_cch_in_bytes(&body[span_start..span_end])?;
    Some(span_start + rel)
}

fn find_cch_in_bytes(raw: &[u8]) -> Option<usize> {
    let mut pos = 0;
    while pos + 4 < raw.len() {
        let rel = raw[pos..].windows(4).position(|w| w == b"cch=")?;
        let digits = pos + rel + 4;
        let end = digits + CLAUDE_CCH_LENGTH;
        if end < raw.len()
            && raw[end] == b';'
            && raw[digits..end]
                .iter()
                .all(|&c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
        {
            return Some(digits);
        }
        pos = digits;
    }
    None
}

#[path = "claude_cch_scan.rs"]
mod scan;
use scan::find_billing_string_span;
pub use scan::normalize_cch_input;
