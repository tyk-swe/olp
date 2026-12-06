use olp_domain::oif::{Kind, Limits, OifResult, Outcome, Value as OifValue, parse_json};
use serde_json::{Map, Value as JsonValue, json};

use crate::codec::reasoning::decode_chat_reasoning;
use crate::codec::{
    CanonicalMessage, CanonicalPart, CanonicalRequest, CanonicalTool, PartKind, SurfaceCodec,
    json_str, parse_base64_data_url, parse_json_object, splice_model_body,
};
use crate::wire::{
    Completion, ProtocolError, RequestError, ToolCall, WireError, WireFormat, WireRequest,
};

use super::copy_param;
use super::usage::{decode_chat_usage, parse_error_body, render_chat_usage};

pub struct OpenAiChatCodec;

impl SurfaceCodec for OpenAiChatCodec {
    fn format(&self) -> WireFormat {
        WireFormat::Chat
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError> {
        let obj = parse_json_object(req.document().bytes())?;
        let mut out = CanonicalRequest {
            stream: req.stream,
            reasoning: decode_chat_reasoning(obj.get("reasoning_effort"))?,
            ..CanonicalRequest::default()
        };
        copy_param(&obj, &mut out, "max_completion_tokens", "max_output_tokens");
        if !out.parameters.contains_key("max_output_tokens") {
            copy_param(&obj, &mut out, "max_tokens", "max_output_tokens");
        }
        for key in [
            "temperature",
            "top_p",
            "stop",
            "seed",
            "n",
            "tool_choice",
            "parallel_tool_calls",
            "response_format",
        ] {
            copy_param(&obj, &mut out, key, key);
        }
        if let Some(messages) = obj.get("messages").and_then(JsonValue::as_array) {
            for msg in messages {
                out.messages.push(decode_chat_message(msg)?);
            }
        }
        if let Some(tools) = obj.get("tools").and_then(JsonValue::as_array) {
            for tool in tools {
                if let Some(func) = tool.get("function").and_then(JsonValue::as_object) {
                    out.tools.push(CanonicalTool {
                        name: json_str(func, "name").to_owned(),
                        description: json_str(func, "description").to_owned(),
                        schema: func
                            .get("parameters")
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
        out.insert(
            "messages".to_owned(),
            JsonValue::Array(req.messages.iter().map(encode_chat_message).collect()),
        );
        if !req.tools.is_empty() {
            let tools = req
                .tools
                .iter()
                .map(|t| {
                    json!({
                        "type": "function",
                        "function": {
                            "name": t.name,
                            "description": t.description,
                            "parameters": t.schema,
                        }
                    })
                })
                .collect();
            out.insert("tools".to_owned(), JsonValue::Array(tools));
        }
        for (k, v) in &req.parameters {
            let target_key = if k == "max_output_tokens" {
                "max_completion_tokens"
            } else {
                k.as_str()
            };
            out.insert(target_key.to_owned(), v.clone());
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
        _target: WireFormat,
    ) -> Result<Completion, WireError> {
        let doc = parse_json(body, Limits::default())?;
        let root = doc.root();
        if root.kind() != Kind::Object {
            return Err(ProtocolError::new("chat completion is not a JSON object").into());
        }
        if root
            .lookup("error")
            .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null))
            && let Some(err) = parse_error_body(body)
        {
            return Err(err.into());
        }
        if let Some(kind) = root.lookup("object").and_then(|v| v.text())
            && kind != "chat.completion"
        {
            return Err(ProtocolError::new(format!("unexpected object {kind}")).into());
        }
        let first = root
            .lookup("choices")
            .filter(|v| v.kind() == Kind::Array && !v.is_empty())
            .and_then(|v| v.elem(0))
            .ok_or_else(|| ProtocolError::new("chat completion has no choices"))?;
        let finish = first
            .lookup("finish_reason")
            .and_then(|v| v.text())
            .filter(|s| !s.is_empty())
            .ok_or_else(|| ProtocolError::new("choice has no terminal finish reason"))?;
        let msg = first
            .lookup("message")
            .filter(|v| v.kind() == Kind::Object)
            .ok_or_else(|| ProtocolError::new("choice message is not an object"))?;
        let tool_calls = extract_chat_tool_calls(&msg)?;
        let usage = root
            .lookup("usage")
            .map(|u| decode_chat_usage(&u))
            .transpose()?
            .flatten();
        let native = OifResult::new(
            WireFormat::Chat.descriptor(false),
            doc.clone(),
            Outcome::Complete,
        )?;
        Ok(Completion {
            native: Some(native),
            body: splice_model_body(&doc, "model", route, true),
            upstream_id: root.lookup("id").and_then(|v| v.text()).unwrap_or_default(),
            provider_model: root
                .lookup("model")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            finish_reason: finish,
            output_text: msg
                .lookup("content")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            reasoning_text: msg
                .lookup("reasoning_content")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            refusal: msg
                .lookup("refusal")
                .and_then(|v| v.text())
                .unwrap_or_default(),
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
        let mut msg = Map::new();
        msg.insert("role".to_owned(), json!("assistant"));
        msg.insert("content".to_owned(), json!(c.output_text));
        if !c.reasoning_text.is_empty() {
            msg.insert("reasoning_content".to_owned(), json!(c.reasoning_text));
        }
        if !c.refusal.is_empty() {
            msg.insert("refusal".to_owned(), json!(c.refusal));
        }
        if !c.tool_calls.is_empty() {
            let calls: Vec<JsonValue> = c
                .tool_calls
                .iter()
                .map(|tc| {
                    json!({
                        "id": tc.id,
                        "type": "function",
                        "function": { "name": tc.name, "arguments": tc.arguments }
                    })
                })
                .collect();
            msg.insert("tool_calls".to_owned(), JsonValue::Array(calls));
        }
        let mut out = json!({
            "id": id,
            "object": "chat.completion",
            "created": 0,
            "model": route,
            "choices": [{
                "index": 0,
                "message": JsonValue::Object(msg),
                "finish_reason": c.finish_reason,
            }]
        });
        if let Some(usage) = c.usage.as_ref()
            && let Some(obj) = out.as_object_mut()
        {
            obj.insert("usage".to_owned(), render_chat_usage(usage));
        }
        serde_json::to_vec(&out).unwrap_or_default()
    }
}

fn decode_chat_message(value: &JsonValue) -> Result<CanonicalMessage, WireError> {
    let obj = value.as_object().ok_or_else(|| {
        RequestError::new("invalid_request", "message must be an object", "messages")
    })?;
    let mut msg = CanonicalMessage {
        role: json_str(obj, "role").to_owned(),
        name: json_str(obj, "name").to_owned(),
        tool_id: json_str(obj, "tool_call_id").to_owned(),
        ..CanonicalMessage::default()
    };
    if let Some(content) = obj.get("content") {
        match content {
            JsonValue::String(s) => msg.parts.push(CanonicalPart::text(s)),
            JsonValue::Array(items) => {
                for item in items {
                    if let Some(p) = decode_chat_part(item) {
                        msg.parts.push(p);
                    }
                }
            }
            _ => {}
        }
    }
    if let Some(calls) = obj.get("tool_calls").and_then(JsonValue::as_array) {
        for call in calls {
            if let Some(func) = call.get("function").and_then(JsonValue::as_object) {
                msg.calls.push(ToolCall {
                    id: call
                        .get("id")
                        .and_then(JsonValue::as_str)
                        .unwrap_or("")
                        .to_owned(),
                    name: json_str(func, "name").to_owned(),
                    arguments: json_str(func, "arguments").to_owned(),
                });
            }
        }
    }
    Ok(msg)
}

fn decode_chat_part(item: &JsonValue) -> Option<CanonicalPart> {
    let obj = item.as_object()?;
    match json_str(obj, "type") {
        "text" => Some(CanonicalPart::text(json_str(obj, "text"))),
        "image_url" => {
            let img = obj.get("image_url")?.as_object()?;
            let url = json_str(img, "url");
            let detail = json_str(img, "detail").to_owned();
            if let Some((mime, data)) = parse_base64_data_url(url) {
                Some(CanonicalPart {
                    kind: Some(PartKind::Image),
                    mime: mime.to_owned(),
                    data: data.to_owned(),
                    detail,
                    ..CanonicalPart::default()
                })
            } else {
                Some(CanonicalPart {
                    kind: Some(PartKind::Image),
                    url: url.to_owned(),
                    detail,
                    ..CanonicalPart::default()
                })
            }
        }
        _ => None,
    }
}

fn encode_chat_message(msg: &CanonicalMessage) -> JsonValue {
    let mut obj = Map::new();
    obj.insert("role".to_owned(), json!(msg.role));
    if !msg.name.is_empty() {
        obj.insert("name".to_owned(), json!(msg.name));
    }
    if !msg.tool_id.is_empty() {
        obj.insert("tool_call_id".to_owned(), json!(msg.tool_id));
    }
    if msg.parts.len() == 1 && msg.parts[0].kind == Some(PartKind::Text) {
        obj.insert("content".to_owned(), json!(msg.parts[0].text));
    } else if !msg.parts.is_empty() {
        let parts: Vec<JsonValue> = msg
            .parts
            .iter()
            .map(|p| match p.kind {
                Some(PartKind::Image) => {
                    let url = if p.url.is_empty() {
                        format!("data:{};base64,{}", p.mime, p.data)
                    } else {
                        p.url.clone()
                    };
                    json!({ "type": "image_url", "image_url": { "url": url } })
                }
                _ => json!({ "type": "text", "text": p.text }),
            })
            .collect();
        obj.insert("content".to_owned(), JsonValue::Array(parts));
    } else if !msg.calls.is_empty() {
        obj.insert("content".to_owned(), JsonValue::Null);
    } else {
        obj.insert("content".to_owned(), json!(""));
    }
    if !msg.calls.is_empty() {
        let calls: Vec<JsonValue> = msg
            .calls
            .iter()
            .map(|tc| {
                json!({
                    "id": tc.id,
                    "type": "function",
                    "function": { "name": tc.name, "arguments": tc.arguments }
                })
            })
            .collect();
        obj.insert("tool_calls".to_owned(), JsonValue::Array(calls));
    }
    JsonValue::Object(obj)
}

fn extract_chat_tool_calls(msg: &OifValue) -> Result<Vec<ToolCall>, WireError> {
    let Some(calls) = msg.lookup("tool_calls") else {
        return Ok(Vec::new());
    };
    if matches!(calls.kind(), Kind::Absent | Kind::Null) {
        return Ok(Vec::new());
    }
    if calls.kind() != Kind::Array {
        return Err(ProtocolError::new("message tool_calls is not an array").into());
    }
    let mut out = Vec::with_capacity(calls.len());
    for call in calls.elements() {
        let func = call.lookup("function").unwrap_or_default();
        out.push(ToolCall {
            id: call.lookup("id").and_then(|v| v.text()).unwrap_or_default(),
            name: func
                .lookup("name")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            arguments: func
                .lookup("arguments")
                .and_then(|v| v.text())
                .unwrap_or_default(),
        });
    }
    Ok(out)
}
