use olp_domain::oif::{Kind, Value as OifValue};

use crate::wire::WireFormat;

use super::capture::{CaptureState, CaptureStream};

impl CaptureStream {
    pub(super) fn capture_sse_root(&mut self, root: &OifValue) {
        match self.family {
            WireFormat::Completions => self.capture_completions(root),
            WireFormat::Chat | WireFormat::MistralFim => self.capture_chat(root),
            WireFormat::Responses => self.capture_responses(root),
            WireFormat::Anthropic => self.capture_anthropic(root),
            WireFormat::Gemini | WireFormat::GeminiStream => self.capture_gemini(root),
            WireFormat::CohereChat => self.capture_cohere(root),
            _ => self.state = CaptureState::Invalid,
        }
    }

    pub(super) fn capture_bedrock(&mut self, kind: &str, root: &OifValue) {
        let idx = root
            .lookup("contentBlockIndex")
            .and_then(|v| v.as_i64())
            .unwrap_or(0)
            .to_string();
        match kind {
            "contentBlockStart" => {
                if let Some(tu) = root.lookup("start").and_then(|s| s.lookup("toolUse")) {
                    let name = tu.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                    self.add_tool(&idx, &name, "", false, false);
                }
            }
            "contentBlockDelta" => {
                if let Some(d) = root.lookup("delta") {
                    if let Some(t) = d.lookup("text").and_then(|v| v.text()) {
                        self.add_text(&idx, &t, false);
                    }
                    if let Some(inp) = d
                        .lookup("toolUse")
                        .and_then(|tu| tu.lookup("input"))
                        .and_then(|v| v.text())
                    {
                        self.add_tool(&idx, "", &inp, false, false);
                    }
                }
            }
            "contentBlockStop" => self.mark_done(&idx),
            "messageStop" => self.state = CaptureState::Terminal,
            _ => {}
        }
    }

    fn capture_completions(&mut self, root: &OifValue) {
        if let Some(choices) = root.lookup("choices") {
            for ch in choices.elements() {
                let idx = ch
                    .lookup("index")
                    .and_then(|v| v.as_i64())
                    .unwrap_or(0)
                    .to_string();
                self.groups.entry(idx.clone()).or_insert(false);
                if let Some(t) = ch.lookup("text").and_then(|v| v.text()) {
                    self.add_text(&idx, &t, false);
                }
                if ch
                    .lookup("finish_reason")
                    .and_then(|v| v.text())
                    .is_some_and(|s| !s.is_empty())
                {
                    self.groups.insert(idx.clone(), true);
                    self.mark_done(&idx);
                }
            }
        }
    }

    fn capture_chat(&mut self, root: &OifValue) {
        if let Some(choices) = root.lookup("choices") {
            for ch in choices.elements() {
                let idx = ch
                    .lookup("index")
                    .and_then(|v| v.as_i64())
                    .unwrap_or(0)
                    .to_string();
                self.groups.entry(idx.clone()).or_insert(false);
                if let Some(delta) = ch.lookup("delta") {
                    if let Some(t) = delta.lookup("content").and_then(|v| v.text()) {
                        self.add_text(&idx, &t, false);
                    }
                    if let Some(calls) = delta.lookup("tool_calls") {
                        for call in calls.elements() {
                            let cidx = call.lookup("index").and_then(|v| v.as_i64()).unwrap_or(0);
                            let key = format!("{idx}:{cidx}");
                            let func = call.lookup("function").unwrap_or_default();
                            let name = func
                                .lookup("name")
                                .and_then(|v| v.text())
                                .unwrap_or_default();
                            let args = func
                                .lookup("arguments")
                                .and_then(|v| v.text())
                                .unwrap_or_default();
                            self.add_tool(&key, &name, &args, false, false);
                        }
                    }
                }
                if ch
                    .lookup("finish_reason")
                    .and_then(|v| v.text())
                    .is_some_and(|s| !s.is_empty())
                {
                    self.groups.insert(idx.clone(), true);
                    self.mark_done(&idx);
                    let prefix = format!("{idx}:");
                    for (k, p) in &mut self.calls {
                        if k.starts_with(&prefix) {
                            p.done = true;
                        }
                    }
                }
            }
        }
    }

    fn capture_responses(&mut self, root: &OifValue) {
        let kind = root
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        let idx = root
            .lookup("output_index")
            .and_then(|v| v.as_i64())
            .unwrap_or(0)
            .to_string();
        match kind.as_str() {
            "response.output_text.delta" => {
                if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                    self.add_text(&idx, &d, false);
                }
            }
            "response.output_text.done" => {
                if let Some(t) = root.lookup("text").and_then(|v| v.text()) {
                    self.add_text(&idx, &t, true);
                }
                self.mark_done(&idx);
            }
            "response.output_item.added" => {
                if let Some(item) = root.lookup("item")
                    && item.lookup("type").and_then(|v| v.text()).as_deref()
                        == Some("function_call")
                {
                    let name = item
                        .lookup("name")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    let args = item
                        .lookup("arguments")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    self.add_tool(&idx, &name, &args, false, false);
                }
            }
            "response.function_call_arguments.delta" => {
                if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                    self.add_tool(&idx, "", &d, false, false);
                }
            }
            "response.function_call_arguments.done" => {
                if let Some(a) = root.lookup("arguments").and_then(|v| v.text()) {
                    self.add_tool(&idx, "", &a, true, true);
                }
            }
            "response.output_item.done" => self.mark_done(&idx),
            "response.completed" | "response.incomplete" | "response.failed" => {
                self.state = CaptureState::Terminal;
            }
            _ => {}
        }
    }

    fn capture_anthropic(&mut self, root: &OifValue) {
        let idx = root
            .lookup("index")
            .and_then(|v| v.as_i64())
            .unwrap_or(0)
            .to_string();
        match root.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("content_block_start") => {
                if let Some(b) = root.lookup("content_block") {
                    match b.lookup("type").and_then(|v| v.text()).as_deref() {
                        Some("text") => {
                            if let Some(t) = b.lookup("text").and_then(|v| v.text()) {
                                self.add_text(&idx, &t, false);
                            }
                        }
                        Some("tool_use") => {
                            let name = b.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                            self.add_tool(&idx, &name, "", false, false);
                        }
                        _ => {}
                    }
                }
            }
            Some("content_block_delta") => {
                if let Some(d) = root.lookup("delta") {
                    match d.lookup("type").and_then(|v| v.text()).as_deref() {
                        Some("text_delta") => {
                            if let Some(t) = d.lookup("text").and_then(|v| v.text()) {
                                self.add_text(&idx, &t, false);
                            }
                        }
                        Some("input_json_delta") => {
                            if let Some(p) = d.lookup("partial_json").and_then(|v| v.text()) {
                                self.add_tool(&idx, "", &p, false, false);
                            }
                        }
                        _ => {}
                    }
                }
            }
            Some("content_block_stop") => self.mark_done(&idx),
            Some("message_stop") => self.state = CaptureState::Terminal,
            _ => {}
        }
    }

    fn capture_gemini(&mut self, root: &OifValue) {
        if let Some(candidates) = root.lookup("candidates") {
            for cand in candidates.elements() {
                let idx = cand
                    .lookup("index")
                    .and_then(|v| v.as_i64())
                    .unwrap_or(0)
                    .to_string();
                self.groups.entry(idx.clone()).or_insert(false);
                if let Some(parts) = cand.lookup("content").and_then(|c| c.lookup("parts")) {
                    for part in parts.elements() {
                        if part.lookup("thought").and_then(|v| v.as_bool()) == Some(true) {
                            continue;
                        }
                        if let Some(t) = part.lookup("text").and_then(|v| v.text()) {
                            self.add_text(&idx, &t, false);
                        }
                        if let Some(fc) = part
                            .lookup("functionCall")
                            .filter(|v| v.kind() == Kind::Object)
                        {
                            let id = fc
                                .lookup("id")
                                .and_then(|v| v.text())
                                .filter(|s| !s.is_empty())
                                .unwrap_or_else(|| {
                                    let seq = self.gemini_call_seq;
                                    self.gemini_call_seq += 1;
                                    format!("call_{seq}")
                                });
                            let name = fc.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                            let args = fc
                                .lookup("args")
                                .map_or_else(|| "{}".to_owned(), |a| a.raw().to_owned());
                            self.add_tool(&id, &name, &args, true, true);
                        }
                    }
                }
                if cand
                    .lookup("finishReason")
                    .and_then(|v| v.text())
                    .is_some_and(|s| !s.is_empty())
                {
                    self.groups.insert(idx.clone(), true);
                    self.mark_done(&idx);
                }
            }
        }
    }

    fn capture_cohere(&mut self, root: &OifValue) {
        let idx = root
            .lookup("index")
            .and_then(|v| v.as_i64())
            .unwrap_or(0)
            .to_string();
        match root.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("content-delta") => {
                if let Some(t) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("message"))
                    .and_then(|m| m.lookup("content"))
                    .and_then(|c| c.lookup("text"))
                    .and_then(|v| v.text())
                {
                    self.add_text(&idx, &t, false);
                }
            }
            Some("content-end" | "tool-call-end") => self.mark_done(&idx),
            Some("tool-call-start") => {
                if let Some(tc) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("message"))
                    .and_then(|m| m.lookup("tool_calls"))
                {
                    let name = tc
                        .lookup("function")
                        .and_then(|f| f.lookup("name"))
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    self.add_tool(&idx, &name, "", false, false);
                }
            }
            Some("tool-call-delta") => {
                if let Some(args) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("message"))
                    .and_then(|m| m.lookup("tool_calls"))
                    .and_then(|tc| tc.lookup("function"))
                    .and_then(|f| f.lookup("arguments"))
                    .and_then(|v| v.text())
                {
                    self.add_tool(&idx, "", &args, false, false);
                }
            }
            Some("message-end") => self.state = CaptureState::Terminal,
            _ => {}
        }
    }
}
