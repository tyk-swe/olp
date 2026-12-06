use olp_domain::oif::{Kind, Value as OifValue};
use serde_json::{Map, Value as JsonValue, json};

use crate::codec::json_str;
use crate::wire::{ProtocolError, UpstreamError, Usage, WireError};

pub fn decode_chat_usage(val: &OifValue) -> Result<Option<Usage>, WireError> {
    if matches!(val.kind(), Kind::Absent | Kind::Null) {
        return Ok(None);
    }
    if val.kind() != Kind::Object {
        return Err(ProtocolError::new("usage is not an object").into());
    }
    let Some(prompt) = val.lookup("prompt_tokens").and_then(|v| v.as_i64()) else {
        return Ok(None);
    };
    let Some(completion) = val.lookup("completion_tokens").and_then(|v| v.as_i64()) else {
        return Ok(None);
    };
    let total = val
        .lookup("total_tokens")
        .and_then(|v| v.as_i64())
        .unwrap_or(prompt.saturating_add(completion));
    let mut usage = Usage {
        input_tokens: prompt,
        output_tokens: completion,
        total_tokens: total,
        ..Usage::default()
    };
    if let Some(pd) = val.lookup("prompt_tokens_details") {
        usage.cached_input_tokens = pd.lookup("cached_tokens").and_then(|v| v.as_i64());
        usage.cache_write_input_tokens = pd.lookup("cache_write_tokens").and_then(|v| v.as_i64());
        usage.audio_input_tokens = pd.lookup("audio_tokens").and_then(|v| v.as_i64());
    }
    if let Some(cd) = val.lookup("completion_tokens_details") {
        usage.reasoning_tokens = cd.lookup("reasoning_tokens").and_then(|v| v.as_i64());
        usage.audio_output_tokens = cd.lookup("audio_tokens").and_then(|v| v.as_i64());
    }
    Ok(Some(usage))
}

pub fn decode_responses_usage(val: &OifValue) -> Result<Option<Usage>, WireError> {
    if matches!(val.kind(), Kind::Absent | Kind::Null) {
        return Ok(None);
    }
    if val.kind() != Kind::Object {
        return Err(ProtocolError::new("usage is not an object").into());
    }
    let Some(input) = val.lookup("input_tokens").and_then(|v| v.as_i64()) else {
        return Ok(None);
    };
    let Some(output) = val.lookup("output_tokens").and_then(|v| v.as_i64()) else {
        return Ok(None);
    };
    let total = val
        .lookup("total_tokens")
        .and_then(|v| v.as_i64())
        .unwrap_or(input.saturating_add(output));
    let mut usage = Usage {
        input_tokens: input,
        output_tokens: output,
        total_tokens: total,
        ..Usage::default()
    };
    if let Some(id) = val.lookup("input_tokens_details") {
        usage.cached_input_tokens = id.lookup("cached_tokens").and_then(|v| v.as_i64());
    }
    if let Some(od) = val.lookup("output_tokens_details") {
        usage.reasoning_tokens = od.lookup("reasoning_tokens").and_then(|v| v.as_i64());
    }
    Ok(Some(usage))
}

pub fn render_chat_usage(u: &Usage) -> JsonValue {
    let mut obj = Map::new();
    obj.insert("prompt_tokens".to_owned(), json!(u.input_tokens));
    obj.insert("completion_tokens".to_owned(), json!(u.output_tokens));
    obj.insert("total_tokens".to_owned(), json!(u.total_tokens));
    if u.cached_input_tokens.is_some()
        || u.cache_write_input_tokens.is_some()
        || u.audio_input_tokens.is_some()
    {
        let mut pd = Map::new();
        if let Some(v) = u.cached_input_tokens {
            pd.insert("cached_tokens".to_owned(), json!(v));
        }
        if let Some(v) = u.cache_write_input_tokens {
            pd.insert("cache_write_tokens".to_owned(), json!(v));
        }
        if let Some(v) = u.audio_input_tokens {
            pd.insert("audio_tokens".to_owned(), json!(v));
        }
        obj.insert("prompt_tokens_details".to_owned(), JsonValue::Object(pd));
    }
    if u.reasoning_tokens.is_some() || u.audio_output_tokens.is_some() {
        let mut cd = Map::new();
        if let Some(v) = u.reasoning_tokens {
            cd.insert("reasoning_tokens".to_owned(), json!(v));
        }
        if let Some(v) = u.audio_output_tokens {
            cd.insert("audio_tokens".to_owned(), json!(v));
        }
        obj.insert(
            "completion_tokens_details".to_owned(),
            JsonValue::Object(cd),
        );
    }
    JsonValue::Object(obj)
}

pub fn render_responses_usage(u: &Usage) -> JsonValue {
    let mut obj = Map::new();
    obj.insert("input_tokens".to_owned(), json!(u.input_tokens));
    obj.insert("output_tokens".to_owned(), json!(u.output_tokens));
    obj.insert("total_tokens".to_owned(), json!(u.total_tokens));
    if let Some(cached) = u.cached_input_tokens {
        obj.insert(
            "input_tokens_details".to_owned(),
            json!({ "cached_tokens": cached }),
        );
    }
    if let Some(reasoning) = u.reasoning_tokens {
        obj.insert(
            "output_tokens_details".to_owned(),
            json!({ "reasoning_tokens": reasoning }),
        );
    }
    JsonValue::Object(obj)
}

pub fn parse_error_body(body: &[u8]) -> Option<UpstreamError> {
    let value: JsonValue = serde_json::from_slice(body).ok()?;
    let target = match &value {
        JsonValue::Object(_) => &value,
        JsonValue::Array(arr) if arr.len() == 1 => &arr[0],
        _ => return None,
    };
    let err_val = target
        .get("error")
        .or_else(|| target.get("errors").and_then(JsonValue::as_array)?.first())?;
    if let Some(msg) = err_val.as_str() {
        return Some(UpstreamError {
            kind: String::new(),
            code: String::new(),
            message: msg.to_owned(),
        });
    }
    let obj = err_val.as_object()?;
    let kind = non_empty(json_str(obj, "type"))
        .or_else(|| non_empty(json_str(obj, "status")))
        .or_else(|| non_empty(json_str(obj, "name")))
        .unwrap_or("")
        .to_owned();
    let code = match obj.get("code") {
        Some(JsonValue::String(s)) => s.clone(),
        Some(JsonValue::Number(n)) => n.to_string(),
        _ => String::new(),
    };
    let message = json_str(obj, "message").to_owned();
    Some(UpstreamError {
        kind,
        code,
        message,
    })
}

fn non_empty(s: &str) -> Option<&str> {
    (!s.is_empty()).then_some(s)
}
