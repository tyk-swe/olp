use serde_json::{Map, Value as JsonValue, json};

use crate::codec::anthropic::{render_anthropic_usage, to_anthropic_stop_reason};
use crate::codec::openai::render_chat_usage;
use crate::codec::render_response;
use crate::wire::{Completion, WireError, WireFormat};

use super::translator::{StreamTranslator, json_map};

impl StreamTranslator {
    pub(super) fn emit_terminal(
        &mut self,
        summary: &Completion,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        match self.target {
            WireFormat::Chat => self.finish_chat(summary, emit),
            WireFormat::Anthropic => self.finish_anthropic(summary, emit),
            WireFormat::Responses => self.finish_responses(summary, emit),
            _ => {
                let mut terminal_summary = summary.clone();
                terminal_summary.output_text.clear();
                terminal_summary.reasoning_text.clear();
                let body = render_response(
                    self.target,
                    &terminal_summary,
                    &self.route,
                    self.config.show_reasoning,
                );
                let mut frame = Vec::with_capacity(body.len() + 8);
                frame.extend_from_slice(b"data: ");
                frame.extend_from_slice(&body);
                frame.extend_from_slice(b"\n\n");
                emit(&frame)
            }
        }
    }

    fn finish_chat(
        &mut self,
        summary: &Completion,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let end = json_map(json!({
            "id": self.id,
            "object": "chat.completion.chunk",
            "created": 0,
            "model": self.route,
            "choices": [{ "index": 0, "delta": {}, "finish_reason": summary.finish_reason }],
        }));
        self.send("", end, emit)?;
        if self.config.include_usage
            && let Some(u) = summary.usage.as_ref()
        {
            let usage_chunk = json_map(json!({
                "id": self.id,
                "object": "chat.completion.chunk",
                "created": 0,
                "model": self.route,
                "choices": [],
                "usage": render_chat_usage(u),
            }));
            self.send("", usage_chunk, emit)?;
        }
        emit(b"data: [DONE]\n\n")
    }

    fn finish_anthropic(
        &mut self,
        summary: &Completion,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        for idx in 0..self.next_block {
            self.send(
                "content_block_stop",
                json_map(json!({ "type": "content_block_stop", "index": idx })),
                emit,
            )?;
        }
        let reason = to_anthropic_stop_reason(&summary.finish_reason, !summary.refusal.is_empty());
        let mut delta = json_map(json!({
            "type": "message_delta",
            "delta": { "stop_reason": reason, "stop_sequence": JsonValue::Null },
        }));
        if let Some(u) = summary.usage.as_ref() {
            delta.insert("usage".to_owned(), render_anthropic_usage(u));
        }
        self.send("message_delta", delta, emit)?;
        self.send(
            "message_stop",
            json_map(json!({ "type": "message_stop" })),
            emit,
        )
    }

    fn finish_responses(
        &mut self,
        summary: &Completion,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let output = self.build_responses_output(emit)?;
        for (i, item) in output.iter().enumerate() {
            self.send(
                "response.output_item.done",
                json_map(json!({
                    "type": "response.output_item.done",
                    "output_index": i,
                    "item": item,
                })),
                emit,
            )?;
        }
        let rendered = render_response(
            self.target,
            summary,
            &self.route,
            self.config.show_reasoning,
        );
        let mut resp_obj =
            serde_json::from_slice::<Map<String, JsonValue>>(&rendered).unwrap_or_default();
        resp_obj.insert("output".to_owned(), JsonValue::Array(output));
        let status = resp_obj
            .get("status")
            .and_then(JsonValue::as_str)
            .unwrap_or("completed")
            .to_owned();
        let kind = format!("response.{status}");
        self.send(
            &kind,
            json_map(json!({ "type": kind, "response": JsonValue::Object(resp_obj) })),
            emit,
        )
    }

    fn build_responses_output(
        &mut self,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<Vec<JsonValue>, WireError> {
        let mut output: Vec<JsonValue> = vec![JsonValue::Null; self.next_block];
        if let Some(idx) = self.text_block {
            let part = json!({ "type": "output_text", "text": self.text, "annotations": [] });
            self.send(
                "response.output_text.done",
                json_map(json!({
                    "type": "response.output_text.done",
                    "item_id": format!("msg_{}", self.id),
                    "output_index": idx,
                    "content_index": 0,
                    "text": self.text,
                })),
                emit,
            )?;
            self.send(
                "response.content_part.done",
                json_map(json!({
                    "type": "response.content_part.done",
                    "item_id": format!("msg_{}", self.id),
                    "output_index": idx,
                    "content_index": 0,
                    "part": part,
                })),
                emit,
            )?;
            output[idx] = json!({
                "id": format!("msg_{}", self.id),
                "type": "message",
                "role": "assistant",
                "status": "completed",
                "content": [part],
            });
        }
        let call_entries: Vec<(usize, String, String, String)> = self
            .calls
            .iter()
            .filter_map(|(&k, c)| {
                let block = *self.blocks.get(&k)?;
                Some((block, c.id.clone(), c.name.clone(), c.arguments.clone()))
            })
            .collect();
        for (block, cid, name, args) in call_entries {
            self.send(
                "response.function_call_arguments.done",
                json_map(json!({
                    "type": "response.function_call_arguments.done",
                    "item_id": format!("fc_{cid}"),
                    "output_index": block,
                    "arguments": args,
                })),
                emit,
            )?;
            output[block] = json!({
                "id": format!("fc_{cid}"),
                "type": "function_call",
                "status": "completed",
                "call_id": cid,
                "name": name,
                "arguments": args,
            });
        }
        if let Some(idx) = self.refusal_block {
            let part = json!({ "type": "refusal", "refusal": self.refusal });
            self.send(
                "response.refusal.done",
                json_map(json!({
                    "type": "response.refusal.done",
                    "item_id": format!("msg_{}", self.id),
                    "output_index": idx,
                    "content_index": 0,
                    "refusal": self.refusal,
                })),
                emit,
            )?;
            output[idx] = json!({
                "id": format!("msg_{}", self.id),
                "type": "message",
                "role": "assistant",
                "status": "completed",
                "content": [part],
            });
        }
        Ok(output)
    }
}
