use olp_domain::oif::{Kind, Limits, OifResult, Outcome, Value as OifValue, parse_json};
use serde_json::{Map, Value as JsonValue, json};

use crate::wire::{Completion, ProtocolError, ToolCall, WireError, WireFormat, WireRequest};

pub use super::gemini_usage::{decode_gemini_usage, render_gemini_usage};

use super::openai::parse_error_body;
use super::reasoning::decode_gemini_reasoning;
use super::{
    CanonicalMessage, CanonicalPart, CanonicalRequest, CanonicalTool, PartKind, SurfaceCodec,
    json_str, parse_json_object, splice_model_body,
};

pub struct GeminiCodec {
    pub stream: bool,
}

pub fn gemini_finish(reason: &str) -> &'static str {
    match reason {
        "MAX_TOKENS" => "length",
        "SAFETY" | "RECITATION" | "BLOCKLIST" | "PROHIBITED_CONTENT" | "SPII" => "content_filter",
        _ => "stop",
    }
}

pub fn to_gemini_finish_reason(finish_reason: &str) -> &'static str {
    match finish_reason {
        "length" => "MAX_TOKENS",
        "content_filter" => "SAFETY",
        _ => "STOP",
    }
}

impl SurfaceCodec for GeminiCodec {
    fn format(&self) -> WireFormat {
        if self.stream {
            WireFormat::GeminiStream
        } else {
            WireFormat::Gemini
        }
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError> {
        let obj = parse_json_object(req.document().bytes())?;
        let gen_cfg = obj.get("generationConfig").and_then(JsonValue::as_object);
        let mut out = CanonicalRequest {
            stream: req.stream,
            reasoning: decode_gemini_reasoning(gen_cfg.and_then(|c| c.get("thinkingConfig")))?,
            ..CanonicalRequest::default()
        };
        if let Some(cfg) = gen_cfg {
            for (from, to) in [
                ("maxOutputTokens", "max_output_tokens"),
                ("temperature", "temperature"),
                ("topP", "top_p"),
                ("stopSequences", "stop"),
                ("seed", "seed"),
                ("candidateCount", "n"),
            ] {
                if let Some(v) = cfg.get(from).filter(|v| !v.is_null()) {
                    out.parameters.insert(to.to_owned(), v.clone());
                }
            }
        }
        if let Some(sys) = obj.get("systemInstruction").and_then(JsonValue::as_object)
            && let Some(parts) = sys.get("parts").and_then(JsonValue::as_array)
        {
            let text = parts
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
        if let Some(contents) = obj.get("contents").and_then(JsonValue::as_array) {
            for item in contents {
                decode_gemini_content(item, &mut out.messages);
            }
        }
        if let Some(tools) = obj.get("tools").and_then(JsonValue::as_array) {
            for entry in tools {
                if let Some(decls) = entry
                    .get("functionDeclarations")
                    .and_then(JsonValue::as_array)
                {
                    for decl in decls {
                        if let Some(d) = decl.as_object() {
                            out.tools.push(CanonicalTool {
                                name: json_str(d, "name").to_owned(),
                                description: json_str(d, "description").to_owned(),
                                schema: d
                                    .get("parameters")
                                    .cloned()
                                    .unwrap_or_else(|| json!({ "type": "object" })),
                            });
                        }
                    }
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
        let mut out = Map::new();
        let (system_parts, contents) = encode_gemini_messages(&req.messages);
        if !system_parts.is_empty() {
            out.insert(
                "systemInstruction".to_owned(),
                json!({ "parts": system_parts }),
            );
        }
        out.insert("contents".to_owned(), JsonValue::Array(contents));
        let mut gen_cfg = Map::new();
        for (from, to) in [
            ("max_output_tokens", "maxOutputTokens"),
            ("temperature", "temperature"),
            ("top_p", "topP"),
            ("stop", "stopSequences"),
            ("seed", "seed"),
            ("n", "candidateCount"),
        ] {
            if let Some(v) = req.parameters.get(from) {
                let value = if from == "stop"
                    && let Some(s) = v.as_str()
                {
                    json!([s])
                } else {
                    v.clone()
                };
                gen_cfg.insert(to.to_owned(), value);
            }
        }
        if !gen_cfg.is_empty() {
            out.insert("generationConfig".to_owned(), JsonValue::Object(gen_cfg));
        }
        if !req.tools.is_empty() {
            let decls: Vec<JsonValue> = req
                .tools
                .iter()
                .map(|t| {
                    json!({
                        "name": t.name,
                        "description": t.description,
                        "parameters": t.schema,
                    })
                })
                .collect();
            out.insert(
                "tools".to_owned(),
                json!([{ "functionDeclarations": decls }]),
            );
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
            return Err(ProtocolError::new("generation is not an object").into());
        }
        if root
            .lookup("error")
            .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null))
            && let Some(err) = parse_error_body(body)
        {
            return Err(err.into());
        }
        let candidates = root.lookup("candidates").unwrap_or_default();
        let cand_len = if candidates.kind() == Kind::Array {
            candidates.len()
        } else {
            0
        };
        let has_feedback = root
            .lookup("promptFeedback")
            .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null));
        if cand_len == 0 && !has_feedback {
            return Err(ProtocolError::new("generation has no candidates").into());
        }
        let mut output_text = String::new();
        let mut reasoning_text = String::new();
        let mut tool_calls = Vec::new();
        let mut finish_reason = if cand_len == 0 && has_feedback {
            "content_filter".to_owned()
        } else {
            "stop".to_owned()
        };
        if let Some(first) = candidates.elem(0) {
            decode_gemini_candidate(
                &first,
                &mut output_text,
                &mut reasoning_text,
                &mut tool_calls,
                &mut finish_reason,
            )?;
        }
        let usage = root
            .lookup("usageMetadata")
            .map(|u| decode_gemini_usage(&u))
            .transpose()?
            .flatten();
        let native = OifResult::new(
            self.format().descriptor(false),
            doc.clone(),
            Outcome::Complete,
        )?;
        let out_body = if matches!(target, WireFormat::Gemini | WireFormat::GeminiStream)
            || target.operation() != "generation"
        {
            if root.lookup("modelVersion").is_some() {
                splice_model_body(&doc, "modelVersion", route, false)
            } else {
                splice_model_body(&doc, "", route, false)
            }
        } else {
            Vec::new()
        };
        Ok(Completion {
            native: Some(native),
            body: out_body,
            upstream_id: root
                .lookup("responseId")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            provider_model: root
                .lookup("modelVersion")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            finish_reason,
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

    fn render_response(&self, c: &Completion, route: &str, show_reasoning: bool) -> Vec<u8> {
        let id = if c.upstream_id.is_empty() {
            "olp_completion"
        } else {
            &c.upstream_id
        };
        let mut parts = Vec::new();
        if show_reasoning && !c.reasoning_text.is_empty() {
            parts.push(json!({ "text": c.reasoning_text, "thought": true }));
        }
        let text = format!("{}{}", c.output_text, c.refusal);
        if !text.is_empty() {
            parts.push(json!({ "text": text }));
        }
        for tc in &c.tool_calls {
            let args: JsonValue = serde_json::from_str(&tc.arguments).unwrap_or_else(|_| json!({}));
            parts.push(json!({
                "functionCall": { "id": tc.id, "name": tc.name, "args": args }
            }));
        }
        let mut out = json!({
            "responseId": id,
            "modelVersion": route,
            "candidates": [{
                "index": 0,
                "content": { "role": "model", "parts": parts },
                "finishReason": to_gemini_finish_reason(&c.finish_reason),
            }]
        });
        if let Some(usage) = c.usage.as_ref()
            && let Some(obj) = out.as_object_mut()
        {
            obj.insert("usageMetadata".to_owned(), render_gemini_usage(usage));
        }
        serde_json::to_vec(&out).unwrap_or_default()
    }
}

fn encode_gemini_messages(msgs: &[CanonicalMessage]) -> (Vec<JsonValue>, Vec<JsonValue>) {
    let mut system_parts = Vec::new();
    let mut contents = Vec::new();
    for msg in msgs {
        if matches!(msg.role.as_str(), "system" | "developer") {
            system_parts.push(json!({ "text": msg.joined_text() }));
            continue;
        }
        if msg.role == "tool" {
            let resp: JsonValue = serde_json::from_str(&msg.joined_text())
                .unwrap_or_else(|_| json!({ "result": msg.joined_text() }));
            let name = if msg.name.is_empty() {
                "tool"
            } else {
                &msg.name
            };
            contents.push(json!({ "role": "user", "parts": [{ "functionResponse": { "name": name, "id": msg.tool_id, "response": resp } }] }));
            continue;
        }
        let role = if msg.role == "assistant" {
            "model"
        } else {
            "user"
        };
        let mut parts = Vec::new();
        for p in &msg.parts {
            match p.kind {
                Some(PartKind::Image | PartKind::Audio | PartKind::Document | PartKind::Video)
                    if !p.data.is_empty() =>
                {
                    parts.push(json!({ "inlineData": { "mimeType": p.mime, "data": p.data } }));
                }
                _ => parts.push(json!({ "text": p.text })),
            }
        }
        for call in &msg.calls {
            let args: JsonValue =
                serde_json::from_str(&call.arguments).unwrap_or_else(|_| json!({}));
            parts.push(
                json!({ "functionCall": { "id": call.id, "name": call.name, "args": args } }),
            );
        }
        contents.push(json!({ "role": role, "parts": parts }));
    }
    (system_parts, contents)
}

fn decode_gemini_candidate(
    first: &OifValue,
    output_text: &mut String,
    reasoning_text: &mut String,
    tool_calls: &mut Vec<ToolCall>,
    finish_reason: &mut String,
) -> Result<(), WireError> {
    if let Some(parts) = first.lookup("content").and_then(|c| c.lookup("parts")) {
        for (j, part) in parts.elements().iter().enumerate() {
            if let Some(text) = part.lookup("text").and_then(|v| v.text()) {
                if part.lookup("thought").and_then(|v| v.as_bool()) == Some(true) {
                    reasoning_text.push_str(&text);
                } else {
                    output_text.push_str(&text);
                }
            }
            if let Some(fc) = part
                .lookup("functionCall")
                .filter(|v| v.kind() == Kind::Object)
            {
                let name = fc.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                if name.is_empty() {
                    return Err(ProtocolError::new("function call has no name").into());
                }
                let id = fc
                    .lookup("id")
                    .and_then(|v| v.text())
                    .filter(|s| !s.is_empty())
                    .unwrap_or_else(|| format!("call_{j}"));
                let args = fc
                    .lookup("args")
                    .map_or_else(|| "{}".to_owned(), |a| a.raw().to_owned());
                tool_calls.push(ToolCall {
                    id,
                    name,
                    arguments: args,
                });
            }
        }
    }
    if let Some(reason) = first.lookup("finishReason").and_then(|v| v.text()) {
        gemini_finish(&reason).clone_into(finish_reason);
        if finish_reason == "stop" && !tool_calls.is_empty() {
            "tool_calls".clone_into(finish_reason);
        }
    }
    Ok(())
}

fn decode_gemini_content(value: &JsonValue, out: &mut Vec<CanonicalMessage>) {
    let Some(obj) = value.as_object() else { return };
    let role = match json_str(obj, "role") {
        "model" => "assistant",
        other if !other.is_empty() => other,
        _ => "user",
    };
    let mut parts = Vec::new();
    let mut calls = Vec::new();
    if let Some(arr) = obj.get("parts").and_then(JsonValue::as_array) {
        for (idx, part) in arr.iter().enumerate() {
            let Some(po) = part.as_object() else { continue };
            if let Some(text) = po.get("text").and_then(JsonValue::as_str) {
                parts.push(CanonicalPart::text(text));
            }
            if let Some(inline) = po.get("inlineData").and_then(JsonValue::as_object) {
                let mime = json_str(inline, "mimeType");
                parts.push(CanonicalPart {
                    kind: PartKind::from_mime(mime),
                    mime: mime.to_owned(),
                    data: json_str(inline, "data").to_owned(),
                    ..CanonicalPart::default()
                });
            }
            if let Some(fc) = po.get("functionCall").and_then(JsonValue::as_object) {
                let id = json_str(fc, "id");
                let args = fc
                    .get("args")
                    .and_then(|v| serde_json::to_string(v).ok())
                    .unwrap_or_else(|| "{}".to_owned());
                calls.push(ToolCall {
                    id: if id.is_empty() {
                        format!("call_{idx}")
                    } else {
                        id.to_owned()
                    },
                    name: json_str(fc, "name").to_owned(),
                    arguments: args,
                });
            }
            if let Some(fr) = po.get("functionResponse").and_then(JsonValue::as_object) {
                let resp = fr
                    .get("response")
                    .and_then(|v| serde_json::to_string(v).ok())
                    .unwrap_or_else(|| "{}".to_owned());
                out.push(CanonicalMessage {
                    role: "tool".to_owned(),
                    name: json_str(fr, "name").to_owned(),
                    tool_id: json_str(fr, "id").to_owned(),
                    parts: vec![CanonicalPart::text(resp)],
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
