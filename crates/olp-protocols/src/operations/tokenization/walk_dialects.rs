use std::collections::BTreeMap;

use serde_json::value::RawValue;

use crate::wire::{WireFormat, WireRequest};

use super::breakdown::Category;
use super::estimate::{IMAGE_TOKENS, MEDIA_TOKENS, multiply_bounded};
use super::node::{Node, Obj, integer_value, json_object};
use super::walk::{RESPONSE_SCHEMAS, Walker, role_of};

impl Walker<'_> {
    pub(crate) fn walk_non_openai<F>(&mut self, family: WireFormat, field: &F)
    where
        F: Fn(&str) -> Node,
    {
        self.reborrow(Category::Conversation)
            .dialect_messages(&field("messages"));
        self.reborrow(Category::Instructions)
            .dialect_system(&field("system"));
        self.reborrow(Category::Conversation)
            .dialect_messages(&field("contents"));
        self.reborrow(Category::Instructions)
            .dialect_system(&field("systemInstruction"));
        self.reborrow(Category::Conversation)
            .dialect_request(&field("generateContentRequest"));
        match family {
            WireFormat::MistralFim => {
                self.reborrow(Category::Conversation).text(&field("prompt"));
                self.reborrow(Category::Conversation).text(&field("suffix"));
            }
            WireFormat::CohereChat => self.schema(&field("documents")),
            _ => {}
        }
        self.reborrow(Category::ToolSchemas).schema(&field("tools"));
        if family.surface() == "bedrock" {
            self.reborrow(Category::ToolSchemas)
                .schema(&field("toolConfig"));
        }
        self.structured(family, field);
    }

    pub(crate) fn structured<F>(&mut self, family: WireFormat, field: &F)
    where
        F: Fn(&str) -> Node,
    {
        match family {
            WireFormat::Chat => {
                let s = field("response_format")
                    .object()
                    .get("json_schema")
                    .object()
                    .get("schema");
                self.schema(&s);
            }
            WireFormat::Responses | WireFormat::InputTokens => {
                let s = field("text").object().get("format").object().get("schema");
                self.schema(&s);
            }
            _ => {}
        }
        match family.surface() {
            "anthropic" => {
                let s1 = field("output_config")
                    .object()
                    .get("format")
                    .object()
                    .get("schema");
                self.schema(&s1);
                let s2 = field("output_format").object().get("schema");
                self.schema(&s2);
            }
            "gemini" => self.generation_config(&field("generationConfig")),
            "bedrock" => {
                let s = field("outputConfig")
                    .object()
                    .get("textFormat")
                    .object()
                    .get("structure")
                    .object()
                    .get("jsonSchema")
                    .object()
                    .get("schema");
                if !self.tool_text(&s) {
                    self.schema(&s);
                }
            }
            _ => {}
        }
    }

    fn generation_config(&mut self, n: &Node) {
        let cfg = n.object();
        for name in RESPONSE_SCHEMAS {
            self.schema(&cfg.get(name));
        }
    }

    fn dialect_messages(&mut self, n: &Node) {
        self.dialect(n);
        for elem in n.elements() {
            let item = elem.object();
            if item.exists() {
                self.input.messages += 1;
                if let Some(role) = role_of(&item.get("role")) {
                    self.input.roles.push(role);
                }
            }
        }
    }

    fn dialect_system(&mut self, n: &Node) {
        self.dialect(n);
        if n.present() && !n.is_null() {
            self.input.messages += 1;
            self.input.roles.push("system".to_owned());
        }
    }

    fn dialect_request(&mut self, n: &Node) {
        self.dialect(n);
        let inner = n.object();
        self.reborrow(Category::ToolSchemas)
            .schema(&inner.get("tools"));
        self.reborrow(Category::Unclassified)
            .generation_config(&inner.get("generationConfig"));
        for elem in inner.get("contents").elements() {
            let item = elem.object();
            if item.exists() {
                self.input.messages += 1;
                if let Some(role) = role_of(&item.get("role")) {
                    self.input.roles.push(role);
                }
            }
        }
        let sys = inner.get("systemInstruction");
        if sys.present() && !sys.is_null() {
            self.input.messages += 1;
            self.input.roles.push("system".to_owned());
        }
    }

    fn dialect(&mut self, n: &Node) {
        if !n.present() || self.text(n) {
            return;
        }
        if let Some(items) = n.array() {
            for item in items {
                self.dialect(&item);
            }
            return;
        }
        let f = n.object();
        if !f.exists() {
            return;
        }
        if f.get("inlineData").present()
            || f.get("fileData").present()
            || f.get("type").source() == "\"image\""
        {
            self.input.add_media(IMAGE_TOKENS);
            return;
        }
        match f.get("type").source() {
            "\"thinking\"" => {
                self.reborrow(Category::Unclassified)
                    .tool_text(&f.get("thinking"));
                self.input.approx = true;
                return;
            }
            "\"redacted_thinking\"" => {
                self.input.approx = true;
                return;
            }
            "\"document\"" => {
                self.document(&f);
                return;
            }
            _ => {}
        }
        let part = dialect_category(self.category, &f);
        if is_native_tool_block(&f) {
            self.input.approx = true;
        }
        for key in [
            "text",
            "content",
            "parts",
            "contents",
            "systemInstruction",
            "functionResponse",
            "functionCall",
            "input",
            "output",
        ] {
            let val = f.get(key);
            if val.present() {
                match key {
                    "functionResponse" | "functionCall" | "input" | "output" => {
                        self.input.approx = true;
                        self.reborrow(Category::ToolCallsResults).dialect(&val);
                    }
                    "systemInstruction" => {
                        self.reborrow(Category::Instructions).dialect(&val);
                    }
                    _ => self.reborrow(part).dialect(&val),
                }
            }
        }
    }

    fn document(&mut self, block: &Obj) {
        let source = block.get("source").object();
        match source.get("type").source() {
            "\"text\"" => {
                self.tool_text(&source.get("data"));
            }
            "\"content\"" => {
                self.dialect(&source.get("content"));
            }
            _ => {
                self.input.add_media(MEDIA_TOKENS);
                return;
            }
        }
        self.input.approx = true;
    }
}

fn is_native_tool_block(block: &Obj) -> bool {
    matches!(
        block.get("type").source(),
        "\"tool_use\"" | "\"tool_result\""
    )
}

fn dialect_category(fallback: Category, block: &Obj) -> Category {
    if is_native_tool_block(block) {
        return Category::ToolCallsResults;
    }
    match role_of(&block.get("role")).as_deref() {
        Some("system" | "developer") => Category::Instructions,
        Some("tool" | "function") => Category::ToolCallsResults,
        _ => fallback,
    }
}

pub(crate) fn field_of<'a>(
    request: Option<&'a WireRequest>,
    defaults: &'a BTreeMap<String, String>,
    name: &str,
) -> Option<&'a str> {
    if let Some(req) = request {
        if let Some(raw) = req.field(name)
            && !raw.is_empty()
        {
            return Some(raw);
        }
        if req.family == WireFormat::Chat
            && ((name == "max_tokens" && req.field("max_completion_tokens").is_some())
                || (name == "max_completion_tokens" && req.field("max_tokens").is_some()))
        {
            return None;
        }
    }
    defaults.get(name).map(String::as_str)
}

pub fn output_bounds(
    request: Option<&WireRequest>,
    defaults: &BTreeMap<String, String>,
) -> (Option<i64>, i64) {
    let field = |name: &str| field_of(request, defaults, name);
    let mut output = None;
    let mut candidates = 1i64;
    let output_fields: &[&str] = match request.map(|r| r.family) {
        Some(WireFormat::Completions) => &["max_tokens"],
        Some(WireFormat::Responses) => &["max_output_tokens"],
        _ => &["max_completion_tokens", "max_tokens"],
    };
    for name in output_fields {
        if let Some(v) = integer_value(field(name)) {
            output = Some(v);
            break;
        }
    }
    if let Some(req) = request {
        if req.family == WireFormat::Bedrock
            && let Some(raw) = field("inferenceConfig")
            && let Some(obj) = json_object(raw)
            && let Some(v) = integer_value(obj.get("maxTokens").map(String::as_str))
        {
            output = Some(v);
        }
        if req.family.surface() == "gemini"
            && let Some(raw) = field("generationConfig")
            && let Some(obj) = json_object(raw)
        {
            if let Some(v) = integer_value(obj.get("maxOutputTokens").map(String::as_str)) {
                output = Some(v);
            }
            if let Some(v) = integer_value(obj.get("candidateCount").map(String::as_str)) {
                candidates = v;
            }
        }
    }
    if request.is_none_or(|r| matches!(r.family, WireFormat::Chat | WireFormat::Completions))
        && let Some(v) = integer_value(field("n"))
    {
        candidates = v;
    }
    if let Some(req) = request
        && req.family == WireFormat::Completions
    {
        if let Some(best) = integer_value(field("best_of")) {
            candidates = candidates.max(best);
        }
        if let Some(raw) = field("prompt")
            && let Ok(prompts) = serde_json::from_str::<Vec<Box<RawValue>>>(raw)
            && let Some(first) = prompts.first()
            && matches!(first.get().as_bytes().first(), Some(b'"' | b'['))
        {
            candidates =
                multiply_bounded(candidates, i64::try_from(prompts.len()).unwrap_or(i64::MAX));
        }
    }
    (output, candidates)
}
