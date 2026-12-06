use olp_domain::oif::{Kind, Limits, OifResult, Outcome, parse_json};
use serde_json::{Map, Value as JsonValue, json};

use crate::codec::{
    CanonicalMessage, CanonicalPart, CanonicalRequest, SurfaceCodec, parse_json_object,
    splice_model_body,
};
use crate::wire::{Completion, ProtocolError, RequestError, WireError, WireFormat, WireRequest};

use super::copy_param;
use super::usage::{decode_chat_usage, render_chat_usage};

pub struct OpenAiCompletionsCodec;

impl SurfaceCodec for OpenAiCompletionsCodec {
    fn format(&self) -> WireFormat {
        WireFormat::Completions
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError> {
        let obj = parse_json_object(req.document().bytes())?;
        let prompt = match obj.get("prompt") {
            Some(JsonValue::String(s)) => s.clone(),
            Some(JsonValue::Array(arr)) => arr
                .iter()
                .filter_map(JsonValue::as_str)
                .collect::<Vec<_>>()
                .join("\n"),
            _ => {
                return Err(RequestError::new(
                    "missing_required_parameter",
                    "prompt is required",
                    "prompt",
                )
                .into());
            }
        };
        let mut out = CanonicalRequest {
            stream: req.stream,
            messages: vec![CanonicalMessage {
                role: "user".to_owned(),
                parts: vec![CanonicalPart::text(prompt)],
                ..CanonicalMessage::default()
            }],
            ..CanonicalRequest::default()
        };
        copy_param(&obj, &mut out, "max_tokens", "max_output_tokens");
        for key in ["temperature", "top_p", "stop", "seed", "n"] {
            copy_param(&obj, &mut out, key, key);
        }
        Ok(out)
    }

    fn encode_canonical(
        &self,
        req: &CanonicalRequest,
        model: &str,
    ) -> Result<Map<String, JsonValue>, WireError> {
        let prompt = req
            .messages
            .iter()
            .map(CanonicalMessage::joined_text)
            .collect::<Vec<_>>()
            .join("\n");
        let mut out = Map::new();
        out.insert("model".to_owned(), json!(model));
        out.insert("prompt".to_owned(), json!(prompt));
        if let Some(v) = req.parameters.get("max_output_tokens") {
            out.insert("max_tokens".to_owned(), v.clone());
        }
        for key in ["temperature", "top_p", "stop", "seed", "n"] {
            if let Some(v) = req.parameters.get(key) {
                out.insert(key.to_owned(), v.clone());
            }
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
            return Err(ProtocolError::new("completion is not a JSON object").into());
        }
        let first = root
            .lookup("choices")
            .filter(|v| v.kind() == Kind::Array && !v.is_empty())
            .and_then(|v| v.elem(0))
            .ok_or_else(|| ProtocolError::new("completion has no choices"))?;
        let usage = root
            .lookup("usage")
            .map(|u| decode_chat_usage(&u))
            .transpose()?
            .flatten();
        let native = OifResult::new(
            WireFormat::Completions.descriptor(false),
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
            finish_reason: first
                .lookup("finish_reason")
                .and_then(|v| v.text())
                .unwrap_or_else(|| "stop".to_owned()),
            output_text: first
                .lookup("text")
                .and_then(|v| v.text())
                .unwrap_or_default(),
            usage_complete: usage.is_some(),
            usage,
            terminal: true,
            ..Completion::default()
        })
    }

    fn render_response(&self, c: &Completion, route: &str, _show_reasoning: bool) -> Vec<u8> {
        let id = if c.upstream_id.is_empty() {
            "olp_completion"
        } else {
            &c.upstream_id
        };
        let mut out = json!({
            "id": id,
            "object": "text_completion",
            "created": 0,
            "model": route,
            "choices": [{
                "index": 0,
                "text": c.output_text,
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
