use olp_domain::oif::{Kind, Value as OifValue};

use crate::wire::{ProtocolError, WireError, WireFormat};

use super::translator::StreamTranslator;

impl StreamTranslator {
    pub fn push_doc(
        &mut self,
        root: &OifValue,
        kind: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if root.kind() != Kind::Object {
            return Err(ProtocolError::new("invalid translated event").into());
        }
        match self.source {
            WireFormat::Chat => self.push_chat(root, emit),
            WireFormat::Responses => self.push_responses(root, emit),
            WireFormat::Anthropic => self.push_anthropic(root, emit),
            WireFormat::Gemini | WireFormat::GeminiStream => self.push_gemini(root, emit),
            WireFormat::Bedrock => self.push_bedrock(kind, root, emit),
            _ => Ok(()),
        }
    }

    fn push_chat(
        &mut self,
        root: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let id = root.lookup("id").and_then(|v| v.text()).unwrap_or_default();
        self.start(&id, emit)?;
        if let Some(choices) = root.lookup("choices") {
            for choice in choices.elements() {
                if let Some(delta) = choice.lookup("delta").filter(|v| v.kind() == Kind::Object) {
                    if let Some(r) = delta.lookup("reasoning_content").and_then(|v| v.text()) {
                        self.reasoning_delta(&r, emit)?;
                    }
                    if let Some(refusal) = delta.lookup("refusal").and_then(|v| v.text()) {
                        self.refusal_delta(&refusal, emit)?;
                    }
                    if let Some(content) = delta.lookup("content").and_then(|v| v.text()) {
                        self.text_delta(&content, emit)?;
                    }
                    if let Some(calls) = delta.lookup("tool_calls") {
                        for call in calls.elements() {
                            let idx = usize::try_from(
                                call.lookup("index").and_then(|v| v.as_i64()).unwrap_or(0),
                            )
                            .unwrap_or(0);
                            let cid = call.lookup("id").and_then(|v| v.text()).unwrap_or_default();
                            let func = call.lookup("function").unwrap_or_default();
                            let name = func
                                .lookup("name")
                                .and_then(|v| v.text())
                                .unwrap_or_default();
                            let args = func
                                .lookup("arguments")
                                .and_then(|v| v.text())
                                .unwrap_or_default();
                            self.tool_delta(idx, &cid, &name, &args, emit)?;
                        }
                    }
                }
                if self.buffers_chat_tools()
                    && choice
                        .lookup("finish_reason")
                        .and_then(|v| v.text())
                        .is_some_and(|s| !s.is_empty())
                {
                    let keys: Vec<usize> = self.calls.keys().copied().collect();
                    for idx in keys {
                        self.finish_tool(idx, emit)?;
                    }
                }
            }
        }
        Ok(())
    }

    fn push_responses(
        &mut self,
        root: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if let Some(resp) = root.lookup("response").filter(|v| v.kind() == Kind::Object) {
            let id = resp.lookup("id").and_then(|v| v.text()).unwrap_or_default();
            self.start(&id, emit)?;
        }
        let kind = root
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        let out_idx = usize::try_from(
            root.lookup("output_index")
                .and_then(|v| v.as_i64())
                .unwrap_or(0),
        )
        .unwrap_or(0);
        let sum_idx = usize::try_from(
            root.lookup("summary_index")
                .and_then(|v| v.as_i64())
                .unwrap_or(0),
        )
        .unwrap_or(0);
        match kind.as_str() {
            "response.reasoning_summary_text.delta" => {
                if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                    self.response_reasoning_delta(out_idx, sum_idx, &d, emit)?;
                }
            }
            "response.reasoning_summary_text.done" => {
                if let Some(t) = root.lookup("text").and_then(|v| v.text()) {
                    self.response_reasoning_snapshot(out_idx, sum_idx, &t, emit)?;
                }
            }
            "response.output_text.delta" => {
                if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                    self.response_texts.entry(out_idx).or_default().push_str(&d);
                    self.text_delta(&d, emit)?;
                }
            }
            "response.refusal.delta" => {
                if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                    self.response_refusals
                        .entry(out_idx)
                        .or_default()
                        .push_str(&d);
                    self.refusal_delta(&d, emit)?;
                }
            }
            "response.output_item.added" => {
                if let Some(item) = root.lookup("item").filter(|v| v.kind() == Kind::Object)
                    && item.lookup("type").and_then(|v| v.text()).as_deref()
                        == Some("function_call")
                {
                    let cid = item
                        .lookup("call_id")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    let name = item
                        .lookup("name")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    let args = item
                        .lookup("arguments")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    self.tool_delta(out_idx, &cid, &name, &args, emit)?;
                }
            }
            "response.function_call_arguments.delta" => {
                if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                    self.tool_delta(out_idx, "", "", &d, emit)?;
                }
            }
            "response.output_item.done" => {
                if let Some(item) = root.lookup("item").filter(|v| v.kind() == Kind::Object) {
                    self.push_responses_item_snapshot(out_idx, &item, emit)?;
                }
            }
            "response.completed" | "response.incomplete" => {
                if let Some(output) = root.lookup("response").and_then(|r| r.lookup("output")) {
                    for (idx, item) in output.elements().iter().enumerate() {
                        self.push_responses_item_snapshot(idx, item, emit)?;
                    }
                }
            }
            _ => {}
        }
        Ok(())
    }

    fn push_responses_item_snapshot(
        &mut self,
        index: usize,
        item: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        match item.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("reasoning") => {
                if let Some(summary) = item.lookup("summary") {
                    for (si, part) in summary.elements().iter().enumerate() {
                        if part.lookup("type").and_then(|v| v.text()).as_deref()
                            == Some("summary_text")
                            && let Some(t) = part.lookup("text").and_then(|v| v.text())
                        {
                            self.response_reasoning_snapshot(index, si, &t, emit)?;
                        }
                    }
                }
            }
            Some("function_call") => {
                let cid = item
                    .lookup("call_id")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                let name = item
                    .lookup("name")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                let args = item
                    .lookup("arguments")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                let suffix = self.calls.get(&index).map_or(args.as_str(), |c| {
                    args.strip_prefix(&c.arguments).unwrap_or("")
                });
                if self.calls.contains_key(&index) {
                    if !suffix.is_empty() {
                        let own = suffix.to_owned();
                        self.tool_delta(index, "", "", &own, emit)?;
                    }
                } else {
                    self.tool_delta(index, &cid, &name, &args, emit)?;
                }
            }
            Some("message") => self.push_responses_message_snapshot(index, item, emit)?,
            _ => {}
        }
        Ok(())
    }

    fn push_responses_message_snapshot(
        &mut self,
        index: usize,
        item: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let mut text = String::new();
        let mut refusal = String::new();
        if let Some(content) = item.lookup("content") {
            for part in content.elements() {
                match part.lookup("type").and_then(|v| v.text()).as_deref() {
                    Some("output_text") => {
                        if let Some(t) = part.lookup("text").and_then(|v| v.text()) {
                            text.push_str(&t);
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
        let prev_t = self.response_texts.entry(index).or_default().clone();
        if let Some(rem) = text.strip_prefix(&prev_t)
            && !rem.is_empty()
        {
            self.response_texts.entry(index).or_default().push_str(rem);
            self.text_delta(rem, emit)?;
        }
        let prev_r = self.response_refusals.entry(index).or_default().clone();
        if let Some(rem) = refusal.strip_prefix(&prev_r)
            && !rem.is_empty()
        {
            self.response_refusals
                .entry(index)
                .or_default()
                .push_str(rem);
            self.refusal_delta(rem, emit)?;
        }
        Ok(())
    }

    fn push_anthropic(
        &mut self,
        root: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let idx = usize::try_from(root.lookup("index").and_then(|v| v.as_i64()).unwrap_or(0))
            .unwrap_or(0);
        match root.lookup("type").and_then(|v| v.text()).as_deref() {
            Some("message_start") => {
                let id = root
                    .lookup("message")
                    .and_then(|m| m.lookup("id"))
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                self.start(&id, emit)?;
            }
            Some("content_block_start") => {
                if let Some(block) = root.lookup("content_block") {
                    match block.lookup("type").and_then(|v| v.text()).as_deref() {
                        Some("text") => {
                            if let Some(t) = block.lookup("text").and_then(|v| v.text()) {
                                self.text_delta(&t, emit)?;
                            }
                        }
                        Some("thinking") => {
                            if let Some(t) = block.lookup("thinking").and_then(|v| v.text()) {
                                self.reasoning_delta(&t, emit)?;
                            }
                        }
                        Some("tool_use") => {
                            let id = block
                                .lookup("id")
                                .and_then(|v| v.text())
                                .unwrap_or_default();
                            let name = block
                                .lookup("name")
                                .and_then(|v| v.text())
                                .unwrap_or_default();
                            let input = block
                                .lookup("input")
                                .filter(|v| v.kind() == Kind::Object && !v.is_empty())
                                .map_or_else(String::new, |v| v.raw().to_owned());
                            self.tool_delta(idx, &id, &name, &input, emit)?;
                        }
                        _ => {}
                    }
                }
            }
            Some("content_block_delta") => {
                if let Some(delta) = root.lookup("delta") {
                    match delta.lookup("type").and_then(|v| v.text()).as_deref() {
                        Some("text_delta") => {
                            if let Some(t) = delta.lookup("text").and_then(|v| v.text()) {
                                self.text_delta(&t, emit)?;
                            }
                        }
                        Some("thinking_delta") => {
                            if let Some(t) = delta.lookup("thinking").and_then(|v| v.text()) {
                                self.reasoning_delta(&t, emit)?;
                            }
                        }
                        Some("input_json_delta") => {
                            if let Some(p) = delta.lookup("partial_json").and_then(|v| v.text()) {
                                self.tool_delta(idx, "", "", &p, emit)?;
                            }
                        }
                        _ => {}
                    }
                }
            }
            _ => {}
        }
        Ok(())
    }

    fn push_gemini(
        &mut self,
        root: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let id = root
            .lookup("responseId")
            .and_then(|v| v.text())
            .unwrap_or_default();
        self.start(&id, emit)?;
        if let Some(candidates) = root.lookup("candidates")
            && let Some(cand) = candidates.elem(0)
            && let Some(parts) = cand.lookup("content").and_then(|c| c.lookup("parts"))
        {
            for part in parts.elements() {
                if let Some(text) = part.lookup("text").and_then(|v| v.text()) {
                    if part.lookup("thought").and_then(|v| v.as_bool()) == Some(true) {
                        self.reasoning_delta(&text, emit)?;
                    } else {
                        self.text_delta(&text, emit)?;
                    }
                }
                if let Some(fc) = part
                    .lookup("functionCall")
                    .filter(|v| v.kind() == Kind::Object)
                {
                    let idx = self.calls.len();
                    let cid = fc
                        .lookup("id")
                        .and_then(|v| v.text())
                        .filter(|s| !s.is_empty())
                        .unwrap_or_else(|| format!("call_{idx}"));
                    let name = fc.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                    let args = fc
                        .lookup("args")
                        .map_or_else(|| "{}".to_owned(), |a| a.raw().to_owned());
                    self.tool_delta(idx, &cid, &name, &args, emit)?;
                }
            }
        }
        Ok(())
    }

    fn push_bedrock(
        &mut self,
        kind: &str,
        root: &OifValue,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        let idx = usize::try_from(
            root.lookup("contentBlockIndex")
                .and_then(|v| v.as_i64())
                .unwrap_or(0),
        )
        .unwrap_or(0);
        match kind {
            "messageStart" => self.start("", emit),
            "contentBlockStart" => {
                if let Some(tu) = root
                    .lookup("start")
                    .and_then(|s| s.lookup("toolUse"))
                    .filter(|v| v.kind() == Kind::Object)
                {
                    let id = tu
                        .lookup("toolUseId")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    let name = tu.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                    return self.tool_delta(idx, &id, &name, "", emit);
                }
                Ok(())
            }
            "contentBlockDelta" => {
                if let Some(delta) = root.lookup("delta").filter(|v| v.kind() == Kind::Object) {
                    if let Some(text) = delta.lookup("text").and_then(|v| v.text()) {
                        self.text_delta(&text, emit)?;
                    }
                    if let Some(rc) = delta
                        .lookup("reasoningContent")
                        .filter(|v| v.kind() == Kind::Object)
                        && let Some(text) = rc.lookup("text").and_then(|v| v.text())
                    {
                        self.reasoning_delta(&text, emit)?;
                    }
                    if let Some(tu) = delta.lookup("toolUse").filter(|v| v.kind() == Kind::Object)
                        && let Some(input) = tu.lookup("input").and_then(|v| v.text())
                    {
                        self.tool_delta(idx, "", "", &input, emit)?;
                    }
                }
                Ok(())
            }
            _ => Ok(()),
        }
    }

    fn response_reasoning_delta(
        &mut self,
        out_idx: usize,
        sum_idx: usize,
        text: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if text.is_empty() || !self.config.show_reasoning {
            return Ok(());
        }
        self.reserve(text.len())?;
        self.response_reasoning
            .entry((out_idx, sum_idx))
            .or_default()
            .push_str(text);
        self.reasoning_delta(text, emit)
    }

    fn response_reasoning_snapshot(
        &mut self,
        out_idx: usize,
        sum_idx: usize,
        text: &str,
        emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    ) -> Result<(), WireError> {
        if text.is_empty() || !self.config.show_reasoning {
            return Ok(());
        }
        let existing = self
            .response_reasoning
            .get(&(out_idx, sum_idx))
            .cloned()
            .unwrap_or_default();
        if let Some(rem) = text.strip_prefix(&existing) {
            self.response_reasoning_delta(out_idx, sum_idx, rem, emit)
        } else {
            Err(ProtocolError::new(
                "Responses reasoning summary snapshot disagrees with streamed deltas",
            )
            .into())
        }
    }
}
