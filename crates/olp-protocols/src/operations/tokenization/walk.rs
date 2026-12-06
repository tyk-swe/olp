use crate::wire::WireFormat;

use super::breakdown::{Category, InputBreakdown};
use super::estimate::{
    EXACT_BYTES, IMAGE_TOKENS, MEDIA_TOKENS, SCAN_WINDOW, add_bounded, heuristic_tokens, prefix_of,
};
use super::node::{Node, Obj, schema_text};

const RETAIN_BYTES: usize = EXACT_BYTES + 2 * SCAN_WINDOW;

pub(crate) const PROMPT_FIELDS: &[&str] = &[
    "messages",
    "input",
    "instructions",
    "system",
    "contents",
    "systemInstruction",
    "generateContentRequest",
    "tools",
    "toolConfig",
    "response_format",
    "text",
    "output_config",
    "output_format",
    "generationConfig",
    "outputConfig",
];

pub(crate) const RESPONSE_SCHEMAS: &[&str] = &["responseSchema", "responseJsonSchema"];

pub(crate) fn prompt_members(name: &str) -> Option<&'static [&'static str]> {
    match name {
        "generationConfig" => Some(RESPONSE_SCHEMAS),
        "response_format" => Some(&["json_schema"]),
        "text" | "output_config" => Some(&["format"]),
        "output_format" => Some(&["schema"]),
        "outputConfig" => Some(&["textFormat"]),
        _ => None,
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Segment {
    pub text: String,
    pub rest: i64,
    pub heuristic: i64,
    pub category: Category,
}

#[derive(Debug, Clone, Default)]
pub(crate) struct Input {
    pub breakdown: Option<InputBreakdown>,
    pub text: Vec<Segment>,
    pub kept: usize,
    pub retain: usize,
    pub bytes: i64,
    pub heuristic: i64,
    pub roles: Vec<String>,
    pub messages: usize,
    pub names: usize,
    pub flat: i64,
    pub approx: bool,
}

impl Input {
    pub(crate) fn add_text(&mut self, text: &str, mut part: Category) {
        if text.is_empty() {
            return;
        }
        let charge = heuristic_tokens(text);
        if let Some(bd) = self.breakdown.as_mut() {
            let idx = part as usize;
            bd.heuristic.0[idx] = add_bounded(bd.heuristic.0[idx], charge);
        } else {
            part = Category::Unclassified;
        }
        self.heuristic = add_bounded(self.heuristic, charge);
        self.bytes += i64::try_from(text.len()).unwrap_or(i64::MAX);
        let retain = if self.retain > 0 {
            self.retain
        } else {
            RETAIN_BYTES
        };
        let room = retain.saturating_sub(self.kept);
        if room >= text.len() {
            self.text.push(Segment {
                text: text.to_owned(),
                rest: 0,
                heuristic: charge,
                category: part,
            });
            self.kept += text.len();
            return;
        }
        if room > 0 {
            let prefix = prefix_of(text, room);
            let rest_len = i64::try_from(text.len() - prefix.len()).unwrap_or(i64::MAX);
            if let Some(bd) = self.breakdown.as_mut()
                && prefix.is_empty()
            {
                bd.overflow.0[part as usize] += i64::try_from(text.len()).unwrap_or(i64::MAX);
            }
            self.text.push(Segment {
                text: prefix.to_owned(),
                rest: rest_len,
                heuristic: charge,
                category: part,
            });
            self.kept = retain;
            return;
        }
        let text_len = i64::try_from(text.len()).unwrap_or(i64::MAX);
        if let Some(bd) = self.breakdown.as_mut() {
            bd.overflow.0[part as usize] += text_len;
        }
        if let Some(last) = self.text.last_mut()
            && last.text.is_empty()
        {
            last.rest += text_len;
            last.heuristic = add_bounded(last.heuristic, charge);
            return;
        }
        self.text.push(Segment {
            text: String::new(),
            rest: text_len,
            heuristic: charge,
            category: Category::Unclassified,
        });
    }

    pub(crate) fn add_flat(&mut self, tokens: i64, part: Category) {
        self.flat = add_bounded(self.flat, tokens);
        if let Some(bd) = self.breakdown.as_mut() {
            let idx = part as usize;
            bd.flat.0[idx] = add_bounded(bd.flat.0[idx], tokens);
        }
    }

    pub(crate) fn add_media(&mut self, tokens: i64) {
        self.add_flat(tokens, Category::Media);
        self.approx = true;
    }

    pub(crate) fn is_empty(&self) -> bool {
        self.text.is_empty() && self.roles.is_empty() && self.messages == 0 && self.flat == 0
    }

    pub(crate) fn eq_input(&self, other: &Self) -> bool {
        if self.breakdown != other.breakdown
            || self.flat != other.flat
            || self.approx != other.approx
            || self.messages != other.messages
            || self.names != other.names
            || self.bytes != other.bytes
            || self.text.len() != other.text.len()
            || self.roles.len() != other.roles.len()
        {
            return false;
        }
        if self.text == other.text && self.roles == other.roles {
            return true;
        }
        let role_bytes: i64 = self
            .roles
            .iter()
            .map(|r| i64::try_from(r.len()).unwrap_or(0))
            .sum();
        if self.bytes + role_bytes > i64::try_from(EXACT_BYTES).unwrap_or(i64::MAX) {
            return false;
        }
        let mut a_seg = self.text.clone();
        let mut b_seg = other.text.clone();
        a_seg.sort_by(|a, b| (a.category, &a.text).cmp(&(b.category, &b.text)));
        b_seg.sort_by(|a, b| (a.category, &a.text).cmp(&(b.category, &b.text)));
        let mut a_roles = self.roles.clone();
        let mut b_roles = other.roles.clone();
        a_roles.sort();
        b_roles.sort();
        a_seg == b_seg && a_roles == b_roles
    }
}

pub(crate) struct Walker<'a> {
    pub(crate) input: &'a mut Input,
    pub(crate) category: Category,
}

impl Walker<'_> {
    pub(crate) fn reborrow(&mut self, part: Category) -> Walker<'_> {
        Walker {
            input: self.input,
            category: part,
        }
    }

    pub(crate) fn walk_input<F>(&mut self, family: WireFormat, field: F)
    where
        F: Fn(&str) -> Node,
    {
        match family {
            WireFormat::Completions => {
                self.reborrow(Category::Conversation)
                    .embedding(&field("prompt"));
            }
            WireFormat::Chat => self
                .reborrow(Category::Conversation)
                .items(&field("messages")),
            WireFormat::Embeddings => self.embedding(&field("input")),
            WireFormat::Responses | WireFormat::InputTokens | WireFormat::Moderation => {
                self.reborrow(Category::Conversation).items(&field("input"));
                self.reborrow(Category::Instructions)
                    .instructions(&field("instructions"));
            }
            _ => {}
        }
        if family.surface() != "openai" {
            self.walk_non_openai(family, &field);
            return;
        }
        self.reborrow(Category::ToolSchemas).tools(&field("tools"));
        self.structured(family, &field);
    }

    pub(crate) fn text(&mut self, n: &Node) -> bool {
        if let Some(t) = n.text() {
            self.input.add_text(&t, self.category);
            return true;
        }
        false
    }

    pub(crate) fn tool_text(&mut self, n: &Node) -> bool {
        let ok = self.text(n);
        if ok {
            self.input.approx = true;
        }
        ok
    }

    fn items(&mut self, n: &Node) {
        if self.text(n) {
            self.input.messages += 1;
            self.input.roles.push("user".to_owned());
            return;
        }
        for elem in n.elements() {
            let item = elem.object();
            if !item.exists() {
                continue;
            }
            self.message(&item);
            let part_cat = item_category(&item);
            if item.get("type").source() == "\"reasoning\"" {
                self.reborrow(Category::Unclassified).reasoning(&item);
            }
            self.reborrow(part_cat).content(&item.get("content"));
            self.reborrow(Category::ToolCallsResults)
                .content(&item.get("output"));
            self.reborrow(part_cat).text(&item.get("name"));
            for name in ["tool_call_id", "call_id", "arguments"] {
                self.reborrow(Category::ToolCallsResults)
                    .tool_text(&item.get(name));
            }
            for call_node in item.get("tool_calls").elements() {
                let mut call = call_node.object();
                let func = call.get("function").object();
                if func.exists() {
                    call = func;
                }
                self.reborrow(Category::ToolCallsResults)
                    .tool_text(&call.get("name"));
                self.reborrow(Category::ToolCallsResults)
                    .tool_text(&call.get("arguments"));
            }
        }
    }

    fn reasoning(&mut self, item: &Obj) {
        for elem in item.get("summary").elements() {
            self.tool_text(&elem.object().get("text"));
        }
        self.input.approx = true;
    }

    fn message(&mut self, item: &Obj) {
        self.input.messages += 1;
        if let Some(role) = role_of(&item.get("role")) {
            self.input.roles.push(role);
        }
        if item.get("name").text().is_some() {
            self.input.names += 1;
        }
    }

    fn instructions(&mut self, n: &Node) {
        if let Some(t) = n.text()
            && !t.is_empty()
        {
            self.input.add_text(&t, self.category);
            self.input.messages += 1;
            self.input.roles.push("system".to_owned());
        }
    }

    fn content(&mut self, n: &Node) {
        if self.text(n) {
            return;
        }
        for elem in n.elements() {
            let part = elem.object();
            if !part.exists() {
                self.text(&elem);
                continue;
            }
            match part.get("type").text().as_deref() {
                Some("image_url" | "input_image") => self.input.add_media(IMAGE_TOKENS),
                Some("input_audio" | "input_file" | "file") => self.input.add_media(MEDIA_TOKENS),
                _ => {
                    self.text(&part.get("text"));
                    self.text(&part.get("refusal"));
                }
            }
        }
    }

    fn tools(&mut self, n: &Node) {
        for elem in n.elements() {
            let mut tool = elem.object();
            let func = tool.get("function").object();
            if func.exists() {
                tool = func;
            }
            self.tool_text(&tool.get("name"));
            self.tool_text(&tool.get("description"));
            self.schema(&tool.get("parameters"));
        }
    }

    pub(crate) fn schema(&mut self, n: &Node) {
        if let Some(raw) = n.compact_document_raw() {
            if !raw.is_empty() {
                self.input.add_text(raw, self.category);
                self.input.approx = true;
            }
            return;
        }
        let text = schema_text(n.source());
        if !text.is_empty() {
            self.input.add_text(&text, self.category);
            self.input.approx = true;
        }
    }

    pub(crate) fn embedding(&mut self, n: &Node) {
        if self.text(n) {
            return;
        }
        for item in n.elements() {
            if serde_json::from_str::<u32>(item.source()).is_ok() {
                self.input.add_flat(1, self.category);
            } else {
                self.embedding(&item);
            }
        }
    }
}

pub(crate) fn role_of(n: &Node) -> Option<String> {
    match n.source() {
        "\"user\"" => Some("user".to_owned()),
        "\"assistant\"" => Some("assistant".to_owned()),
        "\"system\"" => Some("system".to_owned()),
        "\"tool\"" => Some("tool".to_owned()),
        "\"developer\"" => Some("developer".to_owned()),
        _ => n.text(),
    }
}

fn item_category(item: &Obj) -> Category {
    match role_of(&item.get("role")).as_deref() {
        Some("system" | "developer") => return Category::Instructions,
        Some("tool" | "function") => return Category::ToolCallsResults,
        _ => {}
    }
    if matches!(
        item.get("type").text().as_deref(),
        Some("function_call" | "function_call_output")
    ) {
        return Category::ToolCallsResults;
    }
    Category::Conversation
}
