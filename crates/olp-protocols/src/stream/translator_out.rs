use serde_json::{Map, Value as JsonValue, json};

use crate::jsonshape::append_json_string;
use crate::wire::{WireError, WireFormat};

use super::translator::{StreamTranslator, format_sse_event, json_map};

impl StreamTranslator {
    pub(super) fn reasoning_delta(
        &mut self,
        text: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if text.is_empty() || !self.config.show_reasoning {
            return Ok(());
        }
        self.start("", emit)?;
        self.reasoning.push_str(text);
        match self.target {
            WireFormat::Chat => self.emit_chat_delta_string("reasoning_content", text, emit),
            WireFormat::Gemini | WireFormat::GeminiStream => {
                self.emit_gemini_text_delta(text, true, emit)
            }
            _ => Ok(()),
        }
    }

    pub(super) fn refusal_delta(
        &mut self,
        text: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if text.is_empty() {
            return Ok(());
        }
        self.state.refused = true;
        self.start("", emit)?;
        self.reserve(text.len())?;
        self.refusal.push_str(text);
        match self.target {
            WireFormat::Chat => self.emit_chat_delta_string("refusal", text, emit),
            WireFormat::Responses => {
                let block = if let Some(idx) = self.refusal_block {
                    idx
                } else {
                    let idx = self.next_block;
                    self.next_block += 1;
                    self.refusal_block = Some(idx);
                    self.send(
                        "response.output_item.added",
                        json_map(json!({
                            "type": "response.output_item.added",
                            "output_index": idx,
                            "item": { "id": format!("msg_{}", self.id), "type": "message", "role": "assistant", "status": "in_progress", "content": [] }
                        })),
                        emit,
                    )?;
                    idx
                };
                self.emit_responses_delta(
                    "response.refusal.delta",
                    "\"content_index\":0,",
                    &format!("msg_{}", self.id),
                    block,
                    text,
                    emit,
                )
            }
            _ => self.text_delta(text, emit),
        }
    }

    pub(super) fn text_delta(
        &mut self,
        text: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if text.is_empty() {
            return Ok(());
        }
        self.start("", emit)?;
        self.reserve(text.len())?;
        self.text.push_str(text);
        match self.target {
            WireFormat::Chat => self.emit_chat_delta_string("content", text, emit),
            WireFormat::Anthropic => {
                let block = if let Some(idx) = self.text_block {
                    idx
                } else {
                    let idx = self.next_block;
                    self.next_block += 1;
                    self.text_block = Some(idx);
                    let frame = format!(
                        "event: content_block_start\ndata: {{\"content_block\":{{\"text\":\"\",\"type\":\"text\"}},\"index\":{idx},\"type\":\"content_block_start\"}}\n\n"
                    );
                    emit(frame.as_bytes())?;
                    idx
                };
                emit_anthropic_delta(block, "text", "text_delta", text, emit)
            }
            WireFormat::Responses => {
                let block = if let Some(idx) = self.text_block {
                    idx
                } else {
                    let idx = self.next_block;
                    self.next_block += 1;
                    self.text_block = Some(idx);
                    self.send(
                        "response.output_item.added",
                        json_map(json!({
                            "type": "response.output_item.added",
                            "output_index": idx,
                            "item": { "id": format!("msg_{}", self.id), "type": "message", "role": "assistant", "status": "in_progress", "content": [] }
                        })),
                        emit,
                    )?;
                    self.send(
                        "response.content_part.added",
                        json_map(json!({
                            "type": "response.content_part.added",
                            "item_id": format!("msg_{}", self.id),
                            "output_index": idx,
                            "content_index": 0,
                            "part": { "type": "output_text", "text": "", "annotations": [] }
                        })),
                        emit,
                    )?;
                    idx
                };
                self.emit_responses_delta(
                    "response.output_text.delta",
                    "\"content_index\":0,",
                    &format!("msg_{}", self.id),
                    block,
                    text,
                    emit,
                )
            }
            _ => self.emit_gemini_text_delta(text, false, emit),
        }
    }

    pub(super) fn tool_delta(
        &mut self,
        index: usize,
        id: &str,
        name: &str,
        args: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        self.start("", emit)?;
        self.reserve(id.len() + name.len() + args.len())?;
        let call = self.calls.entry(index).or_default();
        call.id.push_str(id);
        call.name.push_str(name);
        call.arguments.push_str(args);
        if self.target == WireFormat::Chat {
            let next_pos = self.blocks.len();
            let pos = *self.blocks.entry(index).or_insert(next_pos);
            return self.emit_chat_tool_delta(pos, id, name, args, emit);
        }
        if self.buffers_chat_tools() {
            if !args.is_empty()
                && let Some(c) = self.calls.get_mut(&index)
            {
                c.argument_ends.push(c.arguments.len());
            }
            return Ok(());
        }
        let Some(c) = self.calls.get(&index) else {
            return Ok(());
        };
        if c.id.is_empty() || c.name.is_empty() || c.arguments.is_empty() {
            return Ok(());
        }
        let (cid, cname, partial) = if self.blocks.contains_key(&index) {
            (c.id.clone(), c.name.clone(), args.to_owned())
        } else {
            (c.id.clone(), c.name.clone(), c.arguments.clone())
        };
        self.emit_tool_block(index, &cid, &cname, &partial, emit)
    }

    pub(super) fn emit_tool_block(
        &mut self,
        index: usize,
        call_id: &str,
        name: &str,
        partial: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let block = if let Some(&b) = self.blocks.get(&index) {
            b
        } else {
            let b = self.next_block;
            self.next_block += 1;
            self.blocks.insert(index, b);
            match self.target {
                WireFormat::Anthropic => {
                    self.send(
                        "content_block_start",
                        json_map(json!({
                            "type": "content_block_start",
                            "index": b,
                            "content_block": { "type": "tool_use", "id": call_id, "name": name, "input": {} }
                        })),
                        emit,
                    )?;
                }
                WireFormat::Responses => {
                    self.send(
                        "response.output_item.added",
                        json_map(json!({
                            "type": "response.output_item.added",
                            "output_index": b,
                            "item": { "type": "function_call", "id": format!("fc_{call_id}"), "call_id": call_id, "name": name, "arguments": "", "status": "in_progress" }
                        })),
                        emit,
                    )?;
                }
                _ => {}
            }
            b
        };
        if partial.is_empty() {
            return Ok(());
        }
        match self.target {
            WireFormat::Anthropic => {
                emit_anthropic_delta(block, "partial_json", "input_json_delta", partial, emit)
            }
            WireFormat::Responses => self.emit_responses_delta(
                "response.function_call_arguments.delta",
                "",
                &format!("fc_{call_id}"),
                block,
                partial,
                emit,
            ),
            _ => Ok(()),
        }
    }

    fn emit_chat_delta_string(
        &self,
        field: &str,
        text: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let mut out =
            Vec::with_capacity(self.quoted_id.len() + self.quoted_route.len() + text.len() + 140);
        out.extend_from_slice(b"data: {\"choices\":[{\"delta\":{\"");
        out.extend_from_slice(field.as_bytes());
        out.extend_from_slice(b"\":");
        append_json_string(&mut out, text);
        out.extend_from_slice(b"},\"finish_reason\":null,\"index\":0}],\"created\":0,\"id\":");
        out.extend_from_slice(self.quoted_id.as_bytes());
        out.extend_from_slice(b",\"model\":");
        out.extend_from_slice(self.quoted_route.as_bytes());
        out.extend_from_slice(b",\"object\":\"chat.completion.chunk\"}\n\n");
        emit(&out)
    }

    fn emit_chat_tool_delta(
        &self,
        pos: usize,
        id: &str,
        name: &str,
        args: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let mut func = Map::new();
        if !args.is_empty() {
            func.insert("arguments".to_owned(), json!(args));
        }
        if !name.is_empty() {
            func.insert("name".to_owned(), json!(name));
        }
        let mut call = Map::new();
        call.insert("index".to_owned(), json!(pos));
        call.insert("function".to_owned(), JsonValue::Object(func));
        if !id.is_empty() {
            call.insert("id".to_owned(), json!(id));
            call.insert("type".to_owned(), json!("function"));
        }
        let payload = json!({
            "id": self.id,
            "object": "chat.completion.chunk",
            "created": 0,
            "model": self.route,
            "choices": [{
                "index": 0,
                "delta": { "tool_calls": [JsonValue::Object(call)] },
                "finish_reason": JsonValue::Null,
            }]
        });
        emit(&format_sse_event("", &payload))
    }

    fn emit_responses_delta(
        &mut self,
        event: &str,
        prefix: &str,
        item_id: &str,
        block: usize,
        delta: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let seq = self.sequence;
        self.sequence += 1;
        let mut out = Vec::with_capacity(item_id.len() + delta.len() + event.len() + 160);
        out.extend_from_slice(b"event: ");
        out.extend_from_slice(event.as_bytes());
        out.extend_from_slice(b"\ndata: {");
        out.extend_from_slice(prefix.as_bytes());
        out.extend_from_slice(b"\"delta\":");
        append_json_string(&mut out, delta);
        out.extend_from_slice(b",\"item_id\":");
        append_json_string(&mut out, item_id);
        out.extend_from_slice(b",\"output_index\":");
        out.extend_from_slice(block.to_string().as_bytes());
        out.extend_from_slice(b",\"sequence_number\":");
        out.extend_from_slice(seq.to_string().as_bytes());
        out.extend_from_slice(b",\"type\":\"");
        out.extend_from_slice(event.as_bytes());
        out.extend_from_slice(b"\"}\n\n");
        emit(&out)
    }

    fn emit_gemini_text_delta(
        &self,
        text: &str,
        thought: bool,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let mut out =
            Vec::with_capacity(self.quoted_id.len() + self.quoted_route.len() + text.len() + 148);
        out.extend_from_slice(b"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":");
        append_json_string(&mut out, text);
        if thought {
            out.extend_from_slice(b",\"thought\":true");
        }
        out.extend_from_slice(b"}],\"role\":\"model\"},\"index\":0}],\"modelVersion\":");
        out.extend_from_slice(self.quoted_route.as_bytes());
        out.extend_from_slice(b",\"responseId\":");
        out.extend_from_slice(self.quoted_id.as_bytes());
        out.extend_from_slice(b"}\n\n");
        emit(&out)
    }
}

fn emit_anthropic_delta(
    block: usize,
    field: &str,
    kind: &str,
    text: &str,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
) -> Result<(), WireError> {
    let mut out = Vec::with_capacity(text.len() + 128);
    out.extend_from_slice(b"event: content_block_delta\ndata: {\"delta\":{\"");
    out.extend_from_slice(field.as_bytes());
    out.extend_from_slice(b"\":");
    append_json_string(&mut out, text);
    out.extend_from_slice(b",\"type\":\"");
    out.extend_from_slice(kind.as_bytes());
    out.extend_from_slice(b"\"},\"index\":");
    out.extend_from_slice(block.to_string().as_bytes());
    out.extend_from_slice(b",\"type\":\"content_block_delta\"}\n\n");
    emit(&out)
}
