use olp_domain::oif::{Kind, Value as OifValue};
use serde_json::{Map, Value as JsonValue, json};

use crate::wire::{ProtocolError, Usage, WireError};

pub fn decode_gemini_usage(val: &OifValue) -> Result<Option<Usage>, WireError> {
    if matches!(val.kind(), Kind::Absent | Kind::Null) {
        return Ok(None);
    }
    if val.kind() != Kind::Object {
        return Err(ProtocolError::new("expected response object").into());
    }
    let prompt = val.lookup("promptTokenCount").and_then(|v| v.as_i64());
    let cand = val.lookup("candidatesTokenCount").and_then(|v| v.as_i64());
    let thoughts = val.lookup("thoughtsTokenCount").and_then(|v| v.as_i64());
    let cached = val
        .lookup("cachedContentTokenCount")
        .and_then(|v| v.as_i64());
    let tool_prompt = val
        .lookup("toolUsePromptTokenCount")
        .and_then(|v| v.as_i64());
    let total_reported = val.lookup("totalTokenCount").and_then(|v| v.as_i64());
    if prompt.is_none() && cand.is_none() && thoughts.is_none() && total_reported.is_none() {
        return Ok(None);
    }
    let input = prompt.unwrap_or(0).saturating_add(tool_prompt.unwrap_or(0));
    let output = cand.unwrap_or(0).saturating_add(thoughts.unwrap_or(0));
    let total = total_reported.unwrap_or_else(|| input.saturating_add(output));
    Ok(Some(Usage {
        input_tokens: input,
        output_tokens: output,
        total_tokens: total,
        cached_input_tokens: cached,
        reasoning_tokens: thoughts,
        ..Usage::default()
    }))
}

pub fn render_gemini_usage(u: &Usage) -> JsonValue {
    let candidates = u
        .output_tokens
        .saturating_sub(u.reasoning_tokens.unwrap_or(0));
    let mut obj = Map::from_iter([
        ("promptTokenCount".to_owned(), json!(u.input_tokens)),
        ("candidatesTokenCount".to_owned(), json!(candidates)),
        ("totalTokenCount".to_owned(), json!(u.total_tokens)),
    ]);
    if let Some(v) = u.cached_input_tokens {
        obj.insert("cachedContentTokenCount".to_owned(), json!(v));
    }
    if let Some(v) = u.reasoning_tokens {
        obj.insert("thoughtsTokenCount".to_owned(), json!(v));
    }
    JsonValue::Object(obj)
}
