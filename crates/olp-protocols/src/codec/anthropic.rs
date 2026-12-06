use olp_domain::oif::{Kind, Limits, OifResult, Outcome, Value as OifValue, parse_json};
use serde_json::{Map, Value as JsonValue, json};

use crate::wire::{Completion, ProtocolError, ToolCall, Usage, WireError, WireFormat, WireRequest};

use super::openai::parse_error_body;
use super::reasoning::decode_anthropic_reasoning;
use super::{
    CanonicalMessage, CanonicalPart, CanonicalRequest, CanonicalTool, PartKind, SurfaceCodec,
    json_str, parse_json_object, splice_model_body,
};

pub struct AnthropicCodec;

pub fn anthropic_finish(reason: &str) -> &'static str {
    match reason {
        "tool_use" => "tool_calls",
        "max_tokens" => "length",
        "refusal" => "content_filter",
        _ => "stop",
    }
}

pub fn to_anthropic_stop_reason(finish_reason: &str, has_refusal: bool) -> &'static str {
    match finish_reason {
        "tool_calls" => "tool_use",
        "length" => "max_tokens",
        "content_filter" => "refusal",
        _ if has_refusal => "refusal",
        _ => "end_turn",
    }
}

impl SurfaceCodec for AnthropicCodec {
    fn format(&self) -> WireFormat {
        WireFormat::Anthropic
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError> {
        let obj = parse_json_object(req.document().bytes())?;
        let mut out = CanonicalRequest {
            stream: req.stream,
            reasoning: decode_anthropic_reasoning(obj.get("output_config"), obj.get("thinking"))?,
            ..CanonicalRequest::default()
        };
        if let Some(v) = obj.get("max_tokens").filter(|v| !v.is_null()) {
            out.parameters
                .insert("max_output_tokens".to_owned(), v.clone());
        }
        if let Some(v) = obj.get("temperature").filter(|v| !v.is_null()) {
            out.parameters.insert("temperature".to_owned(), v.clone());
        }
        if let Some(v) = obj.get("top_p").filter(|v| !v.is_null()) {
            out.parameters.insert("top_p".to_owned(), v.clone());
        }
        if let Some(v) = obj.get("stop_sequences").filter(|v| !v.is_null()) {
            out.parameters.insert("stop".to_owned(), v.clone());
        }
        if let Some(sys) = obj.get("system") {
            let text = match sys {
                JsonValue::String(s) => s.clone(),
                JsonValue::Array(arr) => arr
                    .iter()
                    .filter_map(|p| p.get("text").and_then(JsonValue::as_str))
                    .collect::<Vec<_>>()
                    .join("\n"),
                _ => String::new(),
            };
            if !text.is_empty() {
                out.messages.push(CanonicalMessage {
                    role: "system".to_owned(),
                    parts: vec![CanonicalPart::text(text)],
                    ..CanonicalMessage::default()
                });
            }
        }
        if let Some(messages) = obj.get("messages").and_then(JsonValue::as_array) {
            for msg in messages {
                decode_anthropic_message(msg, &mut out.messages);
            }
        }
        if let Some(tools) = obj.get("tools").and_then(JsonValue::as_array) {
            for tool in tools {
                if let Some(to) = tool.as_object() {
                    out.tools.push(CanonicalTool {
                        name: json_str(to, "name").to_owned(),
                        description: json_str(to, "description").to_owned(),
                        schema: to
                            .get("input_schema")
                            .cloned()
                            .unwrap_or_else(|| json!({ "type": "object" })),
                    });
                }
            }
        }
        Ok(out)
    }

    fn encode_canonical(
        &self,
        req: &CanonicalRequest,
        model: &str,
    ) -> Result<Map<String, JsonValue>, WireError> {
        let mut out = Map::new();
        out.insert("model".to_owned(), json!(model));
        let max_tokens = req
            .parameters
            .get("max_output_tokens")
            .cloned()
            .unwrap_or_else(|| json!(4096));
        out.insert("max_tokens".to_owned(), max_tokens);
        if let Some(v) = req.parameters.get("temperature") {
            out.insert("temperature".to_owned(), v.clone());
        }
        if let Some(v) = req.parameters.get("top_p") {
            out.insert("top_p".to_owned(), v.clone());
        }
        if let Some(v) = req.parameters.get("stop") {
            let seqs = match v {
                JsonValue::String(s) => json!([s]),
                other => other.clone(),
            };
            out.insert("stop_sequences".to_owned(), seqs);
        }
        let (system_parts, messages) = encode_anthropic_messages(&req.messages);
        if !system_parts.is_empty() {
            out.insert("system".to_owned(), json!(system_parts.join("\n")));
        }
        out.insert("messages".to_owned(), JsonValue::Array(messages));
        if !req.tools.is_empty() {
            let tools = req
                .tools
                .iter()
                .map(|t| {
                    json!({
                        "name": t.name,
                        "description": t.description,
                        "input_schema": t.schema,
                    })
                })
                .collect();
            out.insert("tools".to_owned(), JsonValue::Array(tools));
        }
        if req.stream {
            out.insert("stream".to_owned(), json!(true));
        }
        Ok(out)
    }

    fn decode_response(
        &self,
        body: &[u8],
        route: &str,
        target: WireFormat,
    ) -> Result<Completion, WireError> {
        let doc = parse_json(body, Limits::default())?;
        let root = doc.root();
        if root.kind() != Kind::Object {
            return Err(ProtocolError::new("message is not an object").into());
        }
        let typ = root
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        if typ == "error" {
            if let Some(err) = parse_error_body(body) {
                return Err(err.into());
            }
            return Err(ProtocolError::new("invalid native error envelope").into());
        }
        if typ != "message"
            || root.lookup("role").and_then(|v| v.text()).as_deref() != Some("assistant")
        {
            return Err(ProtocolError::new("invalid Anthropic message").into());
        }
        let reason = root
            .lookup("stop_reason")
            .and_then(|v| v.text())
            .filter(|s| !s.is_empty())
            .ok_or_else(|| ProtocolError::new("message has no stop reason"))?;
        let content = root
            .lookup("content")
            .filter(|v| v.kind() == Kind::Array)
            .ok_or_else(|| ProtocolError::new("message content is not an array"))?;
        let (output_text, reasoning_text, tool_calls) = decode_anthropic_content(&content)?;
        let usage = root
            .lookup("usage")
            .map(|u| decode_anthropic_usage(&u))
            .transpose()?
            .flatten();
        let native = OifResult::new(
            WireFormat::Anthropic.descriptor(false),
            doc.clone(),
            Outcome::Complete,
        )?;
        let out_body = if target == WireFormat::Anthropic || target.operation() != "generation" {
            splice_model_body(&doc, "model", route, true)
        } else {
            Vec::new()
        };
        Ok(Completion {
            native: Some(native),
            body: out_body,
            upstream_id: root.lookup("id").and_then(|v| v.text()).unwrap_or_default(),
            provider_model: root
                .lookup("model")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            finish_reason: anthropic_finish(&reason).to_owned(),
            output_text,
            reasoning_text,
            refusal: String::new(),
            tool_calls,
            usage_complete: usage.is_some(),
            usage,
            terminal: true,
            failure: None,
        })
    }

    fn render_response(&self, c: &Completion, route: &str, _show_reasoning: bool) -> Vec<u8> {
        let id = if c.upstream_id.is_empty() {
            "olp_completion"
        } else {
            &c.upstream_id
        };
        let mut content = Vec::new();
        let text = format!("{}{}", c.output_text, c.refusal);
        if !text.is_empty() {
            content.push(json!({ "type": "text", "text": text }));
        }
        for tc in &c.tool_calls {
            let input: JsonValue =
                serde_json::from_str(&tc.arguments).unwrap_or_else(|_| json!({}));
            content.push(json!({
                "type": "tool_use",
                "id": tc.id,
                "name": tc.name,
                "input": input,
            }));
        }
        let stop_reason = to_anthropic_stop_reason(&c.finish_reason, !c.refusal.is_empty());
        let mut out = json!({
            "id": id,
            "type": "message",
            "role": "assistant",
            "model": route,
            "content": content,
            "stop_reason": stop_reason,
            "stop_sequence": JsonValue::Null,
        });
        if let Some(usage) = c.usage.as_ref()
            && let Some(obj) = out.as_object_mut()
        {
            obj.insert("usage".to_owned(), render_anthropic_usage(usage));
        }
        serde_json::to_vec(&out).unwrap_or_default()
    }
}

fn encode_anthropic_messages(msgs: &[CanonicalMessage]) -> (Vec<String>, Vec<JsonValue>) {
    let mut system_parts = Vec::new();
    let mut messages = Vec::new();
    for msg in msgs {
        if matches!(msg.role.as_str(), "system" | "developer") {
            system_parts.push(msg.joined_text());
            continue;
        }
        if msg.role == "tool" {
            messages.push(json!({
                "role": "user",
                "content": [{ "type": "tool_result", "tool_use_id": msg.tool_id, "content": msg.joined_text(), "is_error": msg.tool_error }]
            }));
            continue;
        }
        let mut content = Vec::new();
        for p in &msg.parts {
            match p.kind {
                Some(PartKind::Image) if !p.data.is_empty() => content.push(
                    json!({ "type": "image", "source": { "type": "base64", "media_type": p.mime, "data": p.data } }),
                ),
                Some(PartKind::Image) if !p.url.is_empty() => {
                    content.push(json!({ "type": "image", "source": { "type": "url", "url": p.url } }));
                }
                _ => content.push(json!({ "type": "text", "text": p.text })),
            }
        }
        for call in &msg.calls {
            let input: JsonValue =
                serde_json::from_str(&call.arguments).unwrap_or_else(|_| json!({}));
            content.push(
                json!({ "type": "tool_use", "id": call.id, "name": call.name, "input": input }),
            );
        }
        messages.push(json!({ "role": msg.role, "content": content }));
    }
    (system_parts, messages)
}

fn decode_anthropic_content(
    content: &OifValue,
) -> Result<(String, String, Vec<ToolCall>), WireError> {
    let mut output_text = String::new();
    let mut reasoning_text = String::new();
    let mut tool_calls = Vec::new();
    for block in content.elements() {
        if block.kind() != Kind::Object {
            return Err(ProtocolError::new("invalid message content").into());
        }
        match block.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("text") => {
                let t = block
                    .lookup("text")
                    .and_then(|v| v.text())
                    .ok_or_else(|| ProtocolError::new("invalid text block"))?;
                output_text.push_str(&t);
            }
            Some("thinking") => {
                if let Some(t) = block.lookup("thinking").and_then(|v| v.text()) {
                    reasoning_text.push_str(&t);
                }
            }
            Some("tool_use") => {
                let id = block
                    .lookup("id")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                let name = block
                    .lookup("name")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                if id.is_empty() || name.is_empty() {
                    return Err(ProtocolError::new("incomplete tool call").into());
                }
                let input = block
                    .lookup("input")
                    .filter(|v| v.kind() == Kind::Object)
                    .ok_or_else(|| ProtocolError::new("invalid tool input"))?;
                tool_calls.push(ToolCall {
                    id,
                    name,
                    arguments: input.raw().to_owned(),
                });
            }
            _ => {}
        }
    }
    Ok((output_text, reasoning_text, tool_calls))
}

fn decode_anthropic_message(value: &JsonValue, out: &mut Vec<CanonicalMessage>) {
    let Some(obj) = value.as_object() else { return };
    let role = json_str(obj, "role");
    let mut parts = Vec::new();
    let mut calls = Vec::new();
    match obj.get("content") {
        Some(JsonValue::String(s)) => parts.push(CanonicalPart::text(s)),
        Some(JsonValue::Array(blocks)) => {
            for block in blocks {
                let Some(bo) = block.as_object() else {
                    continue;
                };
                match json_str(bo, "type") {
                    "text" => parts.push(CanonicalPart::text(json_str(bo, "text"))),
                    "tool_use" => {
                        let args = bo
                            .get("input")
                            .and_then(|v| serde_json::to_string(v).ok())
                            .unwrap_or_else(|| "{}".to_owned());
                        calls.push(ToolCall {
                            id: json_str(bo, "id").to_owned(),
                            name: json_str(bo, "name").to_owned(),
                            arguments: args,
                        });
                    }
                    "tool_result" => {
                        let text = match bo.get("content") {
                            Some(JsonValue::String(s)) => s.clone(),
                            Some(JsonValue::Array(arr)) => arr
                                .iter()
                                .filter_map(|p| p.get("text").and_then(JsonValue::as_str))
                                .collect::<Vec<_>>()
                                .join("\n"),
                            _ => String::new(),
                        };
                        out.push(CanonicalMessage {
                            role: "tool".to_owned(),
                            tool_id: json_str(bo, "tool_use_id").to_owned(),
                            tool_error: bo
                                .get("is_error")
                                .and_then(JsonValue::as_bool)
                                .unwrap_or(false),
                            parts: vec![CanonicalPart::text(text)],
                            ..CanonicalMessage::default()
                        });
                    }
                    _ => {}
                }
            }
        }
        _ => {}
    }
    if !parts.is_empty() || !calls.is_empty() {
        out.push(CanonicalMessage {
            role: role.to_owned(),
            parts,
            calls,
            ..CanonicalMessage::default()
        });
    }
}

pub fn decode_anthropic_usage(val: &OifValue) -> Result<Option<Usage>, WireError> {
    if matches!(val.kind(), Kind::Absent | Kind::Null) {
        return Ok(None);
    }
    if val.kind() != Kind::Object {
        return Err(ProtocolError::new("expected response object").into());
    }
    let Some(base_in) = val.lookup("input_tokens").and_then(|v| v.as_i64()) else {
        return Ok(None);
    };
    let Some(output) = val.lookup("output_tokens").and_then(|v| v.as_i64()) else {
        return Ok(None);
    };
    let cached = val
        .lookup("cache_read_input_tokens")
        .and_then(|v| v.as_i64());
    let cache_write = val
        .lookup("cache_creation_input_tokens")
        .and_then(|v| v.as_i64());
    let mut write_short = None;
    let mut write_long = None;
    if let Some(cc) = val
        .lookup("cache_creation")
        .filter(|v| v.kind() == Kind::Object)
    {
        write_short = cc
            .lookup("ephemeral_5m_input_tokens")
            .and_then(|v| v.as_i64());
        write_long = cc
            .lookup("ephemeral_1h_input_tokens")
            .and_then(|v| v.as_i64());
    }
    let input = base_in
        .checked_add(cached.unwrap_or(0))
        .and_then(|v| v.checked_add(cache_write.unwrap_or(0)))
        .ok_or_else(|| ProtocolError::new("usage count overflow"))?;
    let total = input
        .checked_add(output)
        .ok_or_else(|| ProtocolError::new("usage count overflow"))?;
    let mut usage = Usage {
        input_tokens: input,
        output_tokens: output,
        total_tokens: total,
        cached_input_tokens: cached,
        cache_write_input_tokens: cache_write,
        cache_write_5m_input_tokens: write_short,
        cache_write_1h_input_tokens: write_long,
        ..Usage::default()
    };
    if let Some(tools) = val
        .lookup("server_tool_use")
        .filter(|v| v.kind() == Kind::Object)
    {
        for (wire_key, metric) in [
            ("web_search_requests", "web_search"),
            ("web_fetch_requests", "web_fetch"),
        ] {
            if let Some(n) = tools.lookup(wire_key).and_then(|v| v.as_i64())
                && n > 0
            {
                usage.tool_calls.insert(metric.to_owned(), n);
            }
        }
    }
    Ok(Some(usage))
}

pub fn render_anthropic_usage(u: &Usage) -> JsonValue {
    let input = u
        .input_tokens
        .saturating_sub(u.cached_input_tokens.unwrap_or(0))
        .saturating_sub(u.cache_write_input_tokens.unwrap_or(0));
    let mut obj = Map::new();
    obj.insert("input_tokens".to_owned(), json!(input));
    obj.insert("output_tokens".to_owned(), json!(u.output_tokens));
    if let Some(v) = u.cached_input_tokens {
        obj.insert("cache_read_input_tokens".to_owned(), json!(v));
    }
    if let Some(v) = u.cache_write_input_tokens {
        obj.insert("cache_creation_input_tokens".to_owned(), json!(v));
    }
    JsonValue::Object(obj)
}
