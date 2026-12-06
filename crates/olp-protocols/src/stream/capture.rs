use std::collections::BTreeMap;

use olp_domain::oif::{Kind, Limits, parse_json_str};
use serde_json::{Value as JsonValue, json};
use thiserror::Error;

use crate::awsframe::decode_message;
use crate::wire::WireFormat;

#[derive(Debug, Error)]
#[error("capture stream unavailable or incomplete")]
pub struct CaptureError;

#[derive(Default)]
pub(super) struct CapturePart {
    pub(super) text: String,
    pub(super) name: String,
    pub(super) done: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum CaptureState {
    Active,
    Terminal,
    Invalid,
}

#[derive(Debug, Clone, Copy)]
pub(super) struct CaptureTargets {
    pub(super) output: bool,
    pub(super) tools: bool,
}

pub struct CaptureStream {
    pub(super) family: WireFormat,
    pub(super) limit: usize,
    pub(super) targets: CaptureTargets,
    pub(super) text: BTreeMap<String, CapturePart>,
    pub(super) text_order: Vec<String>,
    pub(super) calls: BTreeMap<String, CapturePart>,
    pub(super) call_order: Vec<String>,
    pub(super) groups: BTreeMap<String, bool>,
    pub(super) text_size: usize,
    pub(super) tool_size: usize,
    pub(super) state: CaptureState,
    pub(super) gemini_call_seq: u64,
}

impl CaptureStream {
    pub fn new(family: WireFormat, limit: usize, output: bool, tools: bool) -> Self {
        Self {
            family,
            limit,
            targets: CaptureTargets { output, tools },
            text: BTreeMap::new(),
            text_order: Vec::new(),
            calls: BTreeMap::new(),
            call_order: Vec::new(),
            groups: BTreeMap::new(),
            text_size: 0,
            tool_size: 0,
            state: CaptureState::Active,
            gemini_call_seq: 0,
        }
    }

    pub fn push(&mut self, frame: &[u8]) -> Result<(), CaptureError> {
        if self.state == CaptureState::Invalid || frame.len() > (8 << 20) {
            self.state = CaptureState::Invalid;
            return Err(CaptureError);
        }
        if self.family == WireFormat::Bedrock {
            return self.push_bedrock(frame);
        }
        let text = std::str::from_utf8(frame).map_err(|_| {
            self.state = CaptureState::Invalid;
            CaptureError
        })?;
        let normalized = if text.contains("\r\n") {
            text.replace("\r\n", "\n")
        } else {
            text.to_owned()
        };
        for event in normalized.split("\n\n") {
            if event.is_empty() {
                continue;
            }
            self.push_sse_event(event)?;
        }
        self.check_bounds()
    }

    pub fn finish(&mut self) -> Result<(String, Vec<JsonValue>), CaptureError> {
        self.check_bounds()?;
        if self.groups.values().any(|&done| !done) {
            return Err(CaptureError);
        }
        if matches!(
            self.family,
            WireFormat::Completions
                | WireFormat::Chat
                | WireFormat::MistralFim
                | WireFormat::Gemini
                | WireFormat::GeminiStream
        ) && self.groups.is_empty()
        {
            return Err(CaptureError);
        }
        if !matches!(self.family, WireFormat::Gemini | WireFormat::GeminiStream)
            && self.state != CaptureState::Terminal
        {
            return Err(CaptureError);
        }
        let mut texts = Vec::new();
        for id in &self.text_order {
            if let Some(p) = self.text.get(id) {
                if self.family == WireFormat::Responses && !p.done {
                    return Err(CaptureError);
                }
                if !p.text.is_empty() {
                    texts.push(p.text.as_str());
                }
            }
        }
        let mut calls = Vec::new();
        let mut total_tool_bytes = 0usize;
        for id in &self.call_order {
            let Some(p) = self.calls.get(id) else {
                continue;
            };
            if !p.done || p.name.is_empty() {
                return Err(CaptureError);
            }
            let args: JsonValue = serde_json::from_str(&p.text).map_err(|_| CaptureError)?;
            let entry = json!({ "id": id, "name": p.name, "arguments": args });
            let size = serde_json::to_vec(&entry).map_or(usize::MAX, |v| v.len());
            total_tool_bytes = total_tool_bytes.saturating_add(size);
            if total_tool_bytes > self.limit {
                return Err(CaptureError);
            }
            calls.push(entry);
        }
        let output = texts.join("\n");
        if output.len() > self.limit {
            return Err(CaptureError);
        }
        Ok((output, calls))
    }

    pub(super) fn check_bounds(&mut self) -> Result<(), CaptureError> {
        if self.state == CaptureState::Invalid
            || self.text_size > self.limit
            || self.tool_size > self.limit
            || self.groups.len() > 2048
        {
            self.state = CaptureState::Invalid;
            return Err(CaptureError);
        }
        Ok(())
    }

    pub(super) fn add_text(&mut self, id: &str, value: &str, snapshot: bool) {
        if self.state == CaptureState::Invalid
            || !self.targets.output
            || (!snapshot && value.is_empty())
        {
            return;
        }
        if !self.text.contains_key(id) {
            if id.len() > 256 || self.text.len() + self.calls.len() >= 2048 {
                self.state = CaptureState::Invalid;
                return;
            }
            self.text_order.push(id.to_owned());
            self.text_size = self.text_size.saturating_add(id.len());
            self.text.insert(id.to_owned(), CapturePart::default());
        }
        if let Some(p) = self.text.get_mut(id) {
            if snapshot {
                if !p.text.is_empty() && p.text != value {
                    self.state = CaptureState::Invalid;
                    return;
                }
                if p.text.is_empty() && !value.is_empty() {
                    p.text.push_str(value);
                    self.text_size = self.text_size.saturating_add(value.len());
                }
            } else {
                if p.done && !value.is_empty() {
                    self.state = CaptureState::Invalid;
                    return;
                }
                p.text.push_str(value);
                self.text_size = self.text_size.saturating_add(value.len());
            }
        }
    }

    pub(super) fn add_tool(
        &mut self,
        id: &str,
        name: &str,
        args: &str,
        snapshot: bool,
        done: bool,
    ) {
        if self.state == CaptureState::Invalid || !self.targets.tools {
            return;
        }
        if !self.calls.contains_key(id) {
            if id.len() > 256 || self.text.len() + self.calls.len() >= 2048 {
                self.state = CaptureState::Invalid;
                return;
            }
            self.call_order.push(id.to_owned());
            self.tool_size = self.tool_size.saturating_add(id.len());
            self.calls.insert(id.to_owned(), CapturePart::default());
        }
        if let Some(p) = self.calls.get_mut(id) {
            if !name.is_empty() {
                let append_name = p.name.is_empty()
                    || (!snapshot
                        && matches!(self.family, WireFormat::Chat | WireFormat::MistralFim));
                if append_name {
                    p.name.push_str(name);
                    self.tool_size = self.tool_size.saturating_add(name.len());
                } else if p.name != name {
                    self.state = CaptureState::Invalid;
                    return;
                }
            }
            if snapshot {
                if !p.text.is_empty() && p.text != args {
                    self.state = CaptureState::Invalid;
                    return;
                }
                if p.text.is_empty() && !args.is_empty() {
                    p.text.push_str(args);
                    self.tool_size = self.tool_size.saturating_add(args.len());
                }
            } else if !args.is_empty() {
                p.text.push_str(args);
                self.tool_size = self.tool_size.saturating_add(args.len());
            }
            p.done = p.done || done;
        }
    }

    pub(super) fn mark_done(&mut self, id: &str) {
        if let Some(p) = self.text.get_mut(id) {
            p.done = true;
        }
        if let Some(p) = self.calls.get_mut(id) {
            p.done = true;
        }
    }

    fn push_bedrock(&mut self, frame: &[u8]) -> Result<(), CaptureError> {
        let msg = decode_message(frame).map_err(|_| {
            self.state = CaptureState::Invalid;
            CaptureError
        })?;
        if msg.header_str(":message-type") != Some("event") {
            self.state = CaptureState::Invalid;
            return Err(CaptureError);
        }
        let kind = msg.header_str(":event-type").unwrap_or("");
        let text = std::str::from_utf8(&msg.payload).map_err(|_| {
            self.state = CaptureState::Invalid;
            CaptureError
        })?;
        let doc = parse_json_str(text, Limits::default()).map_err(|_| {
            self.state = CaptureState::Invalid;
            CaptureError
        })?;
        self.capture_bedrock(kind, &doc.root());
        self.check_bounds()
    }

    fn push_sse_event(&mut self, event: &str) -> Result<(), CaptureError> {
        let mut data_lines = Vec::new();
        for line in event.lines() {
            if let Some(rest) = line.strip_prefix("data:") {
                data_lines.push(rest.trim());
            }
        }
        if data_lines.is_empty() {
            return Ok(());
        }
        let data = data_lines.join("\n");
        if data == "[DONE]" {
            if matches!(
                self.family,
                WireFormat::Completions | WireFormat::Chat | WireFormat::MistralFim
            ) {
                if self.groups.is_empty() || self.groups.values().any(|&d| !d) {
                    self.state = CaptureState::Invalid;
                } else {
                    self.state = CaptureState::Terminal;
                }
                return Ok(());
            }
            self.state = CaptureState::Invalid;
            return Err(CaptureError);
        }
        let doc = parse_json_str(&data, Limits::default()).map_err(|_| {
            self.state = CaptureState::Invalid;
            CaptureError
        })?;
        let root = doc.root();
        if root.kind() != Kind::Object {
            self.state = CaptureState::Invalid;
            return Err(CaptureError);
        }
        self.capture_sse_root(&root);
        Ok(())
    }
}
