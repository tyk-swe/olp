use olp_domain::oif::{Kind, Limits, OifResult, Outcome, Value as OifValue, parse_json};
use serde_json::{Map, Value as JsonValue, json};

use crate::wire::{
    Completion, ProtocolError, RequestError, ToolCall, Usage, WireError, WireFormat, WireRequest,
};

use super::{
    CanonicalMessage, CanonicalPart, CanonicalRequest, CanonicalTool, SurfaceCodec, json_str,
    parse_json_object,
};

pub struct BedrockCodec;

pub fn bedrock_finish(reason: &str) -> &'static str {
    match reason {
        "tool_use" => "tool_calls",
        "max_tokens" | "model_context_window_exceeded" => "length",
        "content_filtered" | "guardrail_intervened" => "content_filter",
        _ => "stop",
    }
}

pub fn to_bedrock_stop_reason(finish_reason: &str) -> &'static str {
    match finish_reason {
        "tool_calls" => "tool_use",
        "length" => "max_tokens",
        "content_filter" => "content_filtered",
        _ => "end_turn",
    }
}

impl SurfaceCodec for BedrockCodec {
    fn format(&self) -> WireFormat {
        WireFormat::Bedrock
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError> {
        let obj = parse_json_object(req.document().bytes())?;
        let mut out = CanonicalRequest {
            stream: req.stream,
            ..CanonicalRequest::default()
        };
        if let Some(inf) = obj.get("inferenceConfig").and_then(JsonValue::as_object) {
            for (from, to) in [
                ("maxTokens", "max_output_tokens"),
                ("temperature", "temperature"),
                ("topP", "top_p"),
                ("stopSequences", "stop"),
            ] {
                if let Some(v) = inf.get(from).filter(|v| !v.is_null()) {
                    out.parameters.insert(to.to_owned(), v.clone());
                }
            }
        }
        if let Some(sys) = obj.get("system").and_then(JsonValue::as_array) {
            let text = sys
                .iter()
                .filter_map(|p| p.get("text").and_then(JsonValue::as_str))
                .collect::<Vec<_>>()
                .join("\n");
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
                decode_bedrock_message(msg, &mut out.messages);
            }
        }
        if let Some(tools) = obj
            .get("toolConfig")
            .and_then(|tc| tc.get("tools"))
            .and_then(JsonValue::as_array)
        {
            for tool in tools {
                if let Some(spec) = tool.get("toolSpec").and_then(JsonValue::as_object) {
                    let schema = spec
                        .get("inputSchema")
                        .and_then(|is| is.get("json"))
                        .cloned()
                        .unwrap_or_else(|| json!({ "type": "object" }));
                    out.tools.push(CanonicalTool {
                        name: json_str(spec, "name").to_owned(),
                        description: json_str(spec, "description").to_owned(),
                        schema,
                    });
                }
            }
        }
        Ok(out)
    }

    fn encode_canonical(
        &self,
        req: &CanonicalRequest,
        _model: &str,
    ) -> Result<Map<String, JsonValue>, WireError> {
        for forbidden in ["seed", "parallel_tool_calls"] {
            if req.parameters.contains_key(forbidden) {
                return Err(RequestError::new(
                    "unsupported_parameter",
                    format!("{forbidden} is unsupported on Bedrock Converse"),
                    forbidden,
                )
                .into());
            }
        }
        let mut system = Vec::new();
        let mut messages = Vec::new();
        for msg in &req.messages {
            if matches!(msg.role.as_str(), "system" | "developer") {
                system.push(json!({ "text": msg.joined_text() }));
                continue;
            }
            if msg.role == "tool" {
                let mut tr = json!({
                    "toolUseId": msg.tool_id,
                    "content": [{ "text": msg.joined_text() }],
                });
                if msg.tool_error
                    && let Some(o) = tr.as_object_mut()
                {
                    o.insert("status".to_owned(), json!("error"));
                }
                messages.push(json!({ "role": "user", "content": [{ "toolResult": tr }] }));
                continue;
            }
            let mut content = Vec::new();
            for p in &msg.parts {
                if !p.text.is_empty() {
                    content.push(json!({ "text": p.text }));
                }
            }
            for call in &msg.calls {
                let input: JsonValue =
                    serde_json::from_str(&call.arguments).unwrap_or_else(|_| json!({}));
                content.push(json!({
                    "toolUse": { "toolUseId": call.id, "name": call.name, "input": input }
                }));
            }
            messages.push(json!({ "role": msg.role, "content": content }));
        }
        let mut out = Map::new();
        out.insert("messages".to_owned(), JsonValue::Array(messages));
        if !system.is_empty() {
            out.insert("system".to_owned(), JsonValue::Array(system));
        }
        let mut inference = Map::new();
        for (from, to) in [
            ("max_output_tokens", "maxTokens"),
            ("temperature", "temperature"),
            ("top_p", "topP"),
            ("stop", "stopSequences"),
        ] {
            if let Some(v) = req.parameters.get(from) {
                let value = if from == "stop"
                    && let Some(s) = v.as_str()
                {
                    json!([s])
                } else {
                    v.clone()
                };
                inference.insert(to.to_owned(), value);
            }
        }
        if !inference.is_empty() {
            out.insert("inferenceConfig".to_owned(), JsonValue::Object(inference));
        }
        if !req.tools.is_empty() {
            let tools: Vec<JsonValue> = req
                .tools
                .iter()
                .map(|t| {
                    json!({
                        "toolSpec": {
                            "name": t.name,
                            "description": t.description,
                            "inputSchema": { "json": t.schema },
                        }
                    })
                })
                .collect();
            out.insert("toolConfig".to_owned(), json!({ "tools": tools }));
        }
        Ok(out)
    }

    fn decode_response(
        &self,
        body: &[u8],
        route: &str,
        _target: WireFormat,
    ) -> Result<Completion, WireError> {
        let doc = parse_json(body, Limits::default())?;
        let root = doc.root();
        if root.kind() != Kind::Object {
            return Err(ProtocolError::new("invalid Converse result").into());
        }
        let message = root
            .lookup("output")
            .and_then(|o| o.lookup("message"))
            .filter(|m| {
                m.kind() == Kind::Object
                    && m.lookup("role").and_then(|v| v.text()).as_deref() == Some("assistant")
            })
            .ok_or_else(|| ProtocolError::new("invalid Converse message"))?;
        let stop_reason = root
            .lookup("stopReason")
            .and_then(|v| v.text())
            .filter(|s| !s.is_empty())
            .ok_or_else(|| ProtocolError::new("missing Converse stop reason"))?;
        let mut output_text = String::new();
        let mut reasoning_text = String::new();
        let mut tool_calls = Vec::new();
        if let Some(content) = message.lookup("content") {
            for part in content.elements() {
                if let Some(text) = part.lookup("text").and_then(|v| v.text()) {
                    output_text.push_str(&text);
                }
                if let Some(rt) = part
                    .lookup("reasoningContent")
                    .and_then(|r| r.lookup("reasoningText"))
                    .and_then(|t| t.lookup("text"))
                    .and_then(|v| v.text())
                {
                    reasoning_text.push_str(&rt);
                }
                if let Some(tu) = part.lookup("toolUse").filter(|v| v.kind() == Kind::Object) {
                    let id = tu
                        .lookup("toolUseId")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    let name = tu.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                    if id.is_empty() || name.is_empty() {
                        return Err(ProtocolError::new("invalid Converse tool call").into());
                    }
                    let input = tu
                        .lookup("input")
                        .filter(|v| v.kind() == Kind::Object)
                        .ok_or_else(|| ProtocolError::new("invalid Converse tool input"))?;
                    tool_calls.push(ToolCall {
                        id,
                        name,
                        arguments: input.raw().to_owned(),
                    });
                }
            }
        }
        let usage = root
            .lookup("usage")
            .map(|u| decode_bedrock_usage(&u))
            .transpose()?
            .flatten();
        let native = OifResult::new(
            WireFormat::Bedrock.descriptor(false),
            doc.clone(),
            Outcome::Complete,
        )?;
        Ok(Completion {
            native: Some(native),
            body: body.to_vec(),
            upstream_id: String::new(),
            provider_model: route.to_owned(),
            finish_reason: bedrock_finish(&stop_reason).to_owned(),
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

    fn render_response(&self, c: &Completion, _route: &str, _show_reasoning: bool) -> Vec<u8> {
        let mut content = Vec::new();
        let text = format!("{}{}", c.output_text, c.refusal);
        if !text.is_empty() {
            content.push(json!({ "text": text }));
        }
        for tc in &c.tool_calls {
            let input: JsonValue =
                serde_json::from_str(&tc.arguments).unwrap_or_else(|_| json!({}));
            content.push(json!({
                "toolUse": { "toolUseId": tc.id, "name": tc.name, "input": input }
            }));
        }
        let mut out = json!({
            "output": { "message": { "role": "assistant", "content": content } },
            "stopReason": to_bedrock_stop_reason(&c.finish_reason),
        });
        if let Some(u) = c.usage.as_ref()
            && let Some(obj) = out.as_object_mut()
        {
            let base_in = u
                .input_tokens
                .saturating_sub(u.cached_input_tokens.unwrap_or(0))
                .saturating_sub(u.cache_write_input_tokens.unwrap_or(0));
            let mut usage = json!({
                "inputTokens": base_in,
                "outputTokens": u.output_tokens,
                "totalTokens": u.total_tokens,
            });
            if let Some(uo) = usage.as_object_mut() {
                if let Some(v) = u.cached_input_tokens {
                    uo.insert("cacheReadInputTokens".to_owned(), json!(v));
                }
                if let Some(v) = u.cache_write_input_tokens {
                    uo.insert("cacheWriteInputTokens".to_owned(), json!(v));
                }
            }
            obj.insert("usage".to_owned(), usage);
        }
        serde_json::to_vec(&out).unwrap_or_default()
    }
}

fn decode_bedrock_message(value: &JsonValue, out: &mut Vec<CanonicalMessage>) {
    let Some(obj) = value.as_object() else { return };
    let role = json_str(obj, "role");
    let mut parts = Vec::new();
    let mut calls = Vec::new();
    if let Some(content) = obj.get("content").and_then(JsonValue::as_array) {
        for block in content {
            let Some(bo) = block.as_object() else {
                continue;
            };
            if let Some(t) = bo.get("text").and_then(JsonValue::as_str) {
                parts.push(CanonicalPart::text(t));
            }
            if let Some(tu) = bo.get("toolUse").and_then(JsonValue::as_object) {
                let args = tu
                    .get("input")
                    .and_then(|v| serde_json::to_string(v).ok())
                    .unwrap_or_else(|| "{}".to_owned());
                calls.push(ToolCall {
                    id: json_str(tu, "toolUseId").to_owned(),
                    name: json_str(tu, "name").to_owned(),
                    arguments: args,
                });
            }
            if let Some(tr) = bo.get("toolResult").and_then(JsonValue::as_object) {
                let text = tr
                    .get("content")
                    .and_then(JsonValue::as_array)
                    .map(|arr| {
                        arr.iter()
                            .filter_map(|p| p.get("text").and_then(JsonValue::as_str))
                            .collect::<Vec<_>>()
                            .join("\n")
                    })
                    .unwrap_or_default();
                out.push(CanonicalMessage {
                    role: "tool".to_owned(),
                    tool_id: json_str(tr, "toolUseId").to_owned(),
                    tool_error: json_str(tr, "status") == "error",
                    parts: vec![CanonicalPart::text(text)],
                    ..CanonicalMessage::default()
                });
            }
        }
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

pub fn decode_bedrock_usage(val: &OifValue) -> Result<Option<Usage>, WireError> {
    if matches!(val.kind(), Kind::Absent | Kind::Null) {
        return Ok(None);
    }
    if val.kind() != Kind::Object {
        return Err(ProtocolError::new("invalid Bedrock usage").into());
    }
    let input_raw = val.lookup("inputTokens").and_then(|v| v.as_i64());
    let output_raw = val.lookup("outputTokens").and_then(|v| v.as_i64());
    let read = val.lookup("cacheReadInputTokens").and_then(|v| v.as_i64());
    let write = val.lookup("cacheWriteInputTokens").and_then(|v| v.as_i64());
    let total_raw = val.lookup("totalTokens").and_then(|v| v.as_i64());
    if input_raw.is_none() && output_raw.is_none() && read.is_none() && write.is_none() {
        return Ok(None);
    }
    let base_in = input_raw.unwrap_or(0);
    let output = output_raw.unwrap_or(0);
    let input = base_in
        .checked_add(read.unwrap_or(0))
        .and_then(|v| v.checked_add(write.unwrap_or(0)))
        .ok_or_else(|| ProtocolError::new("usage count overflow"))?;
    let total = total_raw.unwrap_or_else(|| input.saturating_add(output));
    let mut usage = Usage {
        input_tokens: input,
        output_tokens: output,
        total_tokens: total,
        cached_input_tokens: read,
        cache_write_input_tokens: write,
        ..Usage::default()
    };
    if let Some(details) = val
        .lookup("cacheDetails")
        .filter(|v| v.kind() == Kind::Array)
    {
        for detail in details.elements() {
            let ttl = detail
                .lookup("ttl")
                .and_then(|v| v.text())
                .unwrap_or_default();
            let count = detail
                .lookup("inputTokens")
                .and_then(|v| v.as_i64())
                .ok_or_else(|| ProtocolError::new("invalid Bedrock cache detail count"))?;
            match ttl.as_str() {
                "5m" => usage.cache_write_5m_input_tokens = Some(count),
                "1h" => usage.cache_write_1h_input_tokens = Some(count),
                _ => return Err(ProtocolError::new("unknown Bedrock cache TTL").into()),
            }
        }
    }
    Ok(Some(usage))
}
