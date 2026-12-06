use std::collections::BTreeMap;

use serde_json::{Map, Value as JsonValue, json};

use crate::wire::{Completion, ProtocolError, ToolCall, WireError, WireFormat};

#[derive(Default)]
pub(super) struct StreamCall {
    pub(super) id: String,
    pub(super) name: String,
    pub(super) arguments: String,
    pub(super) argument_ends: Vec<usize>,
}

#[derive(Debug, Clone, Copy)]
pub(super) struct TranslatorConfig {
    pub(super) include_usage: bool,
    pub(super) show_reasoning: bool,
}

#[derive(Debug, Clone, Copy, Default)]
pub(super) struct TranslatorState {
    pub(super) started: bool,
    pub(super) refused: bool,
}

pub struct StreamTranslator {
    pub(super) source: WireFormat,
    pub(super) target: WireFormat,
    pub(super) route: String,
    pub(super) quoted_route: String,
    pub(super) limit: usize,
    pub(super) config: TranslatorConfig,
    pub(super) state: TranslatorState,
    pub(super) id: String,
    pub(super) quoted_id: String,
    pub(super) text: String,
    pub(super) reasoning: String,
    pub(super) refusal: String,
    pub(super) calls: BTreeMap<usize, StreamCall>,
    pub(super) blocks: BTreeMap<usize, usize>,
    pub(super) text_block: Option<usize>,
    pub(super) refusal_block: Option<usize>,
    pub(super) response_texts: BTreeMap<usize, String>,
    pub(super) response_refusals: BTreeMap<usize, String>,
    pub(super) response_reasoning: BTreeMap<(usize, usize), String>,
    pub(super) sequence: usize,
    pub(super) next_block: usize,
    pub(super) retained_bytes: usize,
}

impl StreamTranslator {
    pub fn new(
        source: WireFormat,
        target: WireFormat,
        route: &str,
        limit: usize,
        include_usage: bool,
        show_reasoning: bool,
    ) -> Self {
        let quoted_route = quote_str(route);
        Self {
            source,
            target,
            route: route.to_owned(),
            quoted_route,
            limit: limit.max(1),
            config: TranslatorConfig {
                include_usage,
                show_reasoning,
            },
            state: TranslatorState::default(),
            id: String::new(),
            quoted_id: String::new(),
            text: String::new(),
            reasoning: String::new(),
            refusal: String::new(),
            calls: BTreeMap::new(),
            blocks: BTreeMap::new(),
            text_block: None,
            refusal_block: None,
            response_texts: BTreeMap::new(),
            response_refusals: BTreeMap::new(),
            response_reasoning: BTreeMap::new(),
            sequence: 0,
            next_block: 0,
            retained_bytes: 0,
        }
    }

    pub(super) fn reserve(&mut self, n: usize) -> Result<(), WireError> {
        self.retained_bytes = self.retained_bytes.saturating_add(n);
        if self.retained_bytes > self.limit {
            return Err(WireError::EventTooLarge);
        }
        Ok(())
    }

    pub(super) fn buffers_chat_tools(&self) -> bool {
        self.source == WireFormat::Chat
            && matches!(self.target, WireFormat::Responses | WireFormat::Anthropic)
    }

    pub(super) fn send(
        &mut self,
        event: &str,
        mut payload: Map<String, JsonValue>,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if self.target == WireFormat::Responses {
            payload.insert("sequence_number".to_owned(), json!(self.sequence));
            self.sequence += 1;
        }
        let encoded = format_sse_event(event, &JsonValue::Object(payload));
        emit(&encoded)
    }

    pub(super) fn start(
        &mut self,
        id: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if self.state.started {
            return Ok(());
        }
        self.state.started = true;
        self.id = if id.is_empty() {
            "olp_stream".to_owned()
        } else {
            id.to_owned()
        };
        self.quoted_id = quote_str(&self.id);
        match self.target {
            WireFormat::Chat => {
                let frame = format!(
                    "data: {{\"choices\":[{{\"delta\":{{\"role\":\"assistant\"}},\"finish_reason\":null,\"index\":0}}],\"created\":0,\"id\":{},\"model\":{},\"object\":\"chat.completion.chunk\"}}\n\n",
                    self.quoted_id, self.quoted_route
                );
                emit(frame.as_bytes())
            }
            WireFormat::Anthropic => {
                let frame = format!(
                    "event: message_start\ndata: {{\"message\":{{\"content\":[],\"id\":{},\"model\":{},\"role\":\"assistant\",\"stop_reason\":null,\"stop_sequence\":null,\"type\":\"message\",\"usage\":{{\"input_tokens\":0,\"output_tokens\":0}}}},\"type\":\"message_start\"}}\n\n",
                    self.quoted_id, self.quoted_route
                );
                emit(frame.as_bytes())
            }
            WireFormat::Responses => {
                let seq = self.sequence;
                self.sequence += 1;
                let frame = format!(
                    "event: response.created\ndata: {{\"response\":{{\"created_at\":0,\"id\":{},\"model\":{},\"object\":\"response\",\"output\":[],\"status\":\"in_progress\"}},\"sequence_number\":{seq},\"type\":\"response.created\"}}\n\n",
                    self.quoted_id, self.quoted_route
                );
                emit(frame.as_bytes())
            }
            _ => Ok(()),
        }
    }

    pub(super) fn finish_tool(
        &mut self,
        index: usize,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let Some(call) = self.calls.get(&index) else {
            return Ok(());
        };
        if call.id.is_empty() || call.name.is_empty() {
            return Err(ProtocolError::new("incomplete translated tool call").into());
        }
        if self.buffers_chat_tools() && self.blocks.contains_key(&index) {
            return Ok(());
        }
        if call.arguments.is_empty() {
            self.tool_delta(index, "", "", "{}", emit)?;
        }
        let (cid, cname, args, ends) = {
            let Some(c) = self.calls.get_mut(&index) else {
                return Ok(());
            };
            (
                c.id.clone(),
                c.name.clone(),
                c.arguments.clone(),
                std::mem::take(&mut c.argument_ends),
            )
        };
        if !matches!(
            serde_json::from_str::<JsonValue>(&args),
            Ok(JsonValue::Object(_))
        ) {
            return Err(ProtocolError::new("incomplete translated tool arguments").into());
        }
        let mut start = 0usize;
        for end in ends {
            self.emit_tool_block(index, &cid, &cname, &args[start..end], emit)?;
            start = end;
        }
        Ok(())
    }

    pub fn finish(
        &mut self,
        completion: &Completion,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<Completion, WireError> {
        self.start(&completion.upstream_id, emit)?;
        let keys: Vec<usize> = self.calls.keys().copied().collect();
        for idx in keys {
            self.finish_tool(idx, emit)?;
        }
        let mut summary = completion.clone();
        summary.upstream_id.clone_from(&self.id);
        summary.output_text.clone_from(&self.text);
        summary.reasoning_text.clone_from(&self.reasoning);
        summary.refusal.clone_from(&self.refusal);
        if self.state.refused
            && summary.finish_reason == "stop"
            && self.target.surface() != "openai"
        {
            "content_filter".clone_into(&mut summary.finish_reason);
        }
        summary.tool_calls = self
            .calls
            .values()
            .map(|c| ToolCall {
                id: c.id.clone(),
                name: c.name.clone(),
                arguments: c.arguments.clone(),
            })
            .collect();
        if !summary.tool_calls.is_empty() && summary.finish_reason == "stop" {
            "tool_calls".clone_into(&mut summary.finish_reason);
        }
        self.emit_terminal(&summary, emit)?;
        Ok(summary)
    }
}

pub(super) fn format_sse_event(event: &str, payload: &JsonValue) -> Vec<u8> {
    let body = serde_json::to_vec(payload).unwrap_or_default();
    let mut out = Vec::with_capacity(event.len() + body.len() + 20);
    if !event.is_empty() {
        out.extend_from_slice(b"event: ");
        out.extend_from_slice(event.as_bytes());
        out.push(b'\n');
    }
    out.extend_from_slice(b"data: ");
    out.extend_from_slice(&body);
    out.extend_from_slice(b"\n\n");
    out
}

pub(super) fn quote_str(s: &str) -> String {
    serde_json::to_string(s).unwrap_or_else(|_| format!(r#""{s}""#))
}

pub(super) fn json_map(val: JsonValue) -> Map<String, JsonValue> {
    match val {
        JsonValue::Object(m) => m,
        _ => Map::new(),
    }
}
