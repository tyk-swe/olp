use olp_domain::oif::{Kind, Limits, OifResult, Outcome, Value as OifValue, parse_json};
use serde_json::{Map, Value as JsonValue, json};

use crate::codec::reasoning::decode_responses_reasoning;
use crate::codec::{
    CanonicalMessage, CanonicalPart, CanonicalRequest, CanonicalTool, SurfaceCodec, json_str,
    parse_json_object, splice_model_body,
};
use crate::wire::{
    Completion, ProtocolError, RequestError, ToolCall, WireError, WireFormat, WireRequest,
};

use super::copy_param;
use super::usage::{decode_responses_usage, parse_error_body, render_responses_usage};

pub struct OpenAiResponsesCodec;

impl SurfaceCodec for OpenAiResponsesCodec {
    fn format(&self) -> WireFormat {
        WireFormat::Responses
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError> {
        let obj = parse_json_object(req.document().bytes())?;
        let mut out = CanonicalRequest {
            stream: req.stream,
            reasoning: decode_responses_reasoning(obj.get("reasoning"))?,
            ..CanonicalRequest::default()
        };
        for key in [
            "max_output_tokens",
            "temperature",
            "top_p",
            "tool_choice",
            "parallel_tool_calls",
        ] {
            copy_param(&obj, &mut out, key, key);
        }
        if let Some(instructions) = obj.get("instructions").and_then(JsonValue::as_str)
            && !instructions.is_empty()
        {
            out.messages.push(CanonicalMessage {
                role: "system".to_owned(),
                parts: vec![CanonicalPart::text(instructions)],
                ..CanonicalMessage::default()
            });
        }
        if let Some(input) = obj.get("input") {
            decode_responses_input(input, &mut out.messages)?;
        }
        if let Some(tools) = obj.get("tools").and_then(JsonValue::as_array) {
            for tool in tools {
                if tool.get("type").and_then(JsonValue::as_str) == Some("function")
                    && let Some(t) = tool.as_object()
                {
                    out.tools.push(CanonicalTool {
                        name: json_str(t, "name").to_owned(),
                        description: json_str(t, "description").to_owned(),
                        schema: t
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
        let mut input = Vec::new();
        let mut instructions = Vec::new();
        for msg in &req.messages {
            if matches!(msg.role.as_str(), "system" | "developer") {
                instructions.push(msg.joined_text());
                continue;
            }
            if msg.role == "tool" {
                input.push(json!({
                    "type": "function_call_output",
                    "call_id": msg.tool_id,
                    "output": msg.joined_text(),
                }));
                continue;
            }
            if !msg.parts.is_empty() {
                let kind = if msg.role == "assistant" {
                    "output_text"
                } else {
                    "input_text"
                };
                let content: Vec<JsonValue> = msg
                    .parts
                    .iter()
                    .map(|p| json!({ "type": kind, "text": p.text }))
                    .collect();
                input.push(json!({ "type": "message", "role": msg.role, "content": content }));
            }
            for call in &msg.calls {
                input.push(json!({
                    "type": "function_call",
                    "call_id": call.id,
                    "name": call.name,
                    "arguments": call.arguments,
                }));
            }
        }
        if !instructions.is_empty() {
            out.insert("instructions".to_owned(), json!(instructions.join("\n")));
        }
        out.insert("input".to_owned(), JsonValue::Array(input));
        if !req.tools.is_empty() {
            let tools = req
                .tools
                .iter()
                .map(|t| {
                    json!({
                        "type": "function",
                        "name": t.name,
                        "description": t.description,
                        "parameters": t.schema,
                    })
                })
                .collect();
            out.insert("tools".to_owned(), JsonValue::Array(tools));
        }
        for key in [
            "max_output_tokens",
            "temperature",
            "top_p",
            "tool_choice",
            "parallel_tool_calls",
        ] {
            if let Some(val) = req.parameters.get(key) {
                out.insert(key.to_owned(), val.clone());
            }
        }
        out.insert("stream".to_owned(), json!(req.stream));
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
            return Err(ProtocolError::new("response is not a JSON object").into());
        }
        if root
            .lookup("error")
            .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null))
            && let Some(err) = parse_error_body(body)
        {
            return Err(err.into());
        }
        let status = root
            .lookup("status")
            .and_then(|v| v.text())
            .unwrap_or_else(|| "completed".to_owned());
        let (output_text, reasoning_text, refusal, tool_calls) = extract_responses_output(&root);
        let finish_reason = if status == "incomplete" {
            match root
                .lookup("incomplete_details")
                .and_then(|d| d.lookup("reason"))
                .and_then(|v| v.text())
                .as_deref()
            {
                Some("content_filter") => "content_filter".to_owned(),
                _ => "length".to_owned(),
            }
        } else if !tool_calls.is_empty() {
            "tool_calls".to_owned()
        } else {
            "stop".to_owned()
        };
        let usage = root
            .lookup("usage")
            .map(|u| decode_responses_usage(&u))
            .transpose()?
            .flatten();
        let native = OifResult::new(
            WireFormat::Responses.descriptor(false),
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
            finish_reason,
            output_text,
            reasoning_text,
            refusal,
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
        let mut output = Vec::new();
        if !c.output_text.is_empty() || !c.refusal.is_empty() {
            let mut content = Vec::new();
            if !c.output_text.is_empty() {
                content.push(json!({
                    "type": "output_text",
                    "text": c.output_text,
                    "annotations": [],
                }));
            }
            if !c.refusal.is_empty() {
                content.push(json!({ "type": "refusal", "refusal": c.refusal }));
            }
            output.push(json!({
                "id": format!("msg_{id}"),
                "type": "message",
                "role": "assistant",
                "status": "completed",
                "content": content,
            }));
        }
        for tc in &c.tool_calls {
            output.push(json!({
                "id": format!("fc_{}", tc.id),
                "type": "function_call",
                "call_id": tc.id,
                "name": tc.name,
                "arguments": tc.arguments,
                "status": "completed",
            }));
        }
        let (status, incomplete_details) = match c.finish_reason.as_str() {
            "length" => ("incomplete", json!({ "reason": "max_output_tokens" })),
            "content_filter" => ("incomplete", json!({ "reason": "content_filter" })),
            _ => ("completed", JsonValue::Null),
        };
        let mut out = json!({
            "id": id,
            "object": "response",
            "created_at": 0,
            "model": route,
            "status": status,
            "error": JsonValue::Null,
            "incomplete_details": incomplete_details,
            "output": output,
        });
        if let Some(usage) = c.usage.as_ref()
            && let Some(obj) = out.as_object_mut()
        {
            obj.insert("usage".to_owned(), render_responses_usage(usage));
        }
        serde_json::to_vec(&out).unwrap_or_default()
    }
}

fn extract_responses_output(root: &OifValue) -> (String, String, String, Vec<ToolCall>) {
    let mut output_text = String::new();
    let mut reasoning_text = String::new();
    let mut refusal = String::new();
    let mut tool_calls = Vec::new();
    let Some(output) = root.lookup("output") else {
        return (output_text, reasoning_text, refusal, tool_calls);
    };
    for item in output.elements() {
        match item.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("message") => {
                if let Some(content) = item.lookup("content") {
                    for part in content.elements() {
                        match part.lookup("type").and_then(|v| v.text()).as_deref() {
                            Some("output_text") => {
                                if let Some(t) = part.lookup("text").and_then(|v| v.text()) {
                                    output_text.push_str(&t);
                                }
                            }
                            Some("refusal") => {
                                if let Some(r) = part.lookup("refusal").and_then(|v| v.text()) {
                                    refusal.push_str(&r);
                                }
                            }
                            _ => {}
                        }
                    }
                }
            }
            Some("reasoning") => {
                if let Some(summary) = item.lookup("summary") {
                    for part in summary.elements() {
                        if part.lookup("type").and_then(|v| v.text()).as_deref()
                            == Some("summary_text")
                            && let Some(t) = part.lookup("text").and_then(|v| v.text())
                        {
                            reasoning_text.push_str(&t);
                        }
                    }
                }
            }
            Some("function_call") => {
                tool_calls.push(ToolCall {
                    id: item
                        .lookup("call_id")
                        .and_then(|v| v.text())
                        .unwrap_or_default(),
                    name: item
                        .lookup("name")
                        .and_then(|v| v.text())
                        .unwrap_or_default(),
                    arguments: item
                        .lookup("arguments")
                        .and_then(|v| v.text())
                        .unwrap_or_default(),
                });
            }
            _ => {}
        }
    }
    (output_text, reasoning_text, refusal, tool_calls)
}

fn decode_responses_input(
    input: &JsonValue,
    messages: &mut Vec<CanonicalMessage>,
) -> Result<(), WireError> {
    match input {
        JsonValue::String(s) => {
            messages.push(CanonicalMessage {
                role: "user".to_owned(),
                parts: vec![CanonicalPart::text(s)],
                ..CanonicalMessage::default()
            });
            Ok(())
        }
        JsonValue::Array(items) => {
            for item in items {
                let Some(obj) = item.as_object() else {
                    continue;
                };
                match json_str(obj, "type") {
                    "function_call" => {
                        messages.push(CanonicalMessage {
                            role: "assistant".to_owned(),
                            calls: vec![ToolCall {
                                id: json_str(obj, "call_id").to_owned(),
                                name: json_str(obj, "name").to_owned(),
                                arguments: json_str(obj, "arguments").to_owned(),
                            }],
                            ..CanonicalMessage::default()
                        });
                    }
                    "function_call_output" => {
                        messages.push(CanonicalMessage {
                            role: "tool".to_owned(),
                            tool_id: json_str(obj, "call_id").to_owned(),
                            parts: vec![CanonicalPart::text(json_str(obj, "output"))],
                            ..CanonicalMessage::default()
                        });
                    }
                    _ => {
                        let role = json_str(obj, "role");
                        let mut parts = Vec::new();
                        match obj.get("content") {
                            Some(JsonValue::String(s)) => parts.push(CanonicalPart::text(s)),
                            Some(JsonValue::Array(arr)) => {
                                for p in arr {
                                    if let Some(po) = p.as_object()
                                        && matches!(
                                            json_str(po, "type"),
                                            "input_text" | "output_text" | "text"
                                        )
                                    {
                                        parts.push(CanonicalPart::text(json_str(po, "text")));
                                    }
                                }
                            }
                            _ => {}
                        }
                        messages.push(CanonicalMessage {
                            role: if role.is_empty() { "user" } else { role }.to_owned(),
                            parts,
                            ..CanonicalMessage::default()
                        });
                    }
                }
            }
            Ok(())
        }
        _ => Err(RequestError::new("invalid_request", "invalid responses input", "input").into()),
    }
}
