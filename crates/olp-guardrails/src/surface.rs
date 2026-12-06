use std::sync::Arc;

use olp_domain::oif::{self, Change, Document, Kind, Origin, Value};

use crate::types::{GuardrailError, Role, Segment, SegmentKind};
use crate::verdict::validate_segments;

#[derive(Debug, Clone)]
struct SurfaceSlot {
    pointer: String,
    raw_json: bool,
}

#[derive(Debug, Clone)]
pub struct Surface {
    pub segments: Vec<Segment>,
    unavailable: bool,
    slots: Vec<SurfaceSlot>,
    document: Document,
}

#[derive(Debug, Clone)]
pub struct JsonSurface {
    document: Document,
    slots: Vec<SurfaceSlot>,
    name: String,
    output: bool,
}

pub fn tool_json_surface(
    document: Document,
    name: impl Into<String>,
    output: bool,
) -> Arc<JsonSurface> {
    let mut slots = Vec::new();
    collect_json_slots(&document.root(), "", &mut slots);
    Arc::new(JsonSurface {
        document,
        slots,
        name: name.into(),
        output,
    })
}

fn collect_json_slots(value: &Value, pointer: &str, out: &mut Vec<SurfaceSlot>) {
    let elements = value.elements();
    if !elements.is_empty() {
        for (idx, item) in elements.iter().enumerate() {
            let next = oif::pointer(pointer, &idx.to_string());
            collect_json_slots(item, &next, out);
        }
        return;
    }
    let members = value.members();
    if !members.is_empty() {
        for member in &members {
            let next = oif::pointer(pointer, &member.name);
            collect_json_slots(&member.value, &next, out);
        }
        return;
    }
    out.push(SurfaceSlot {
        pointer: pointer.to_owned(),
        raw_json: value.kind() != Kind::String,
    });
}

impl JsonSurface {
    pub fn segments(self: &Arc<Self>) -> Vec<Segment> {
        self.slots
            .iter()
            .enumerate()
            .map(|(index, slot)| {
                let text = self
                    .document
                    .lookup(&slot.pointer)
                    .map(|val| val.text().unwrap_or_else(|| val.raw().to_owned()))
                    .unwrap_or_default();
                self.make_segment(index, text)
            })
            .collect()
    }

    fn make_segment(self: &Arc<Self>, index: usize, text: String) -> Segment {
        let id = format!("json{index}");
        if self.output {
            Segment {
                id,
                text,
                kind: SegmentKind::ToolResult,
                tool_name: self.name.clone(),
                untrusted: true,
                tool_json: Some(Arc::clone(self)),
                ..Segment::default()
            }
        } else {
            Segment {
                id,
                text,
                kind: SegmentKind::ToolCall,
                tool_name: self.name.clone(),
                tool_json: Some(Arc::clone(self)),
                ..Segment::default()
            }
        }
    }

    pub fn apply(self: &Arc<Self>, segments: &[Segment]) -> Result<Document, GuardrailError> {
        let surface = Surface {
            segments: self.segments(),
            unavailable: false,
            slots: self.slots.clone(),
            document: self.document.clone(),
        };
        let projected: Vec<Segment> = segments
            .iter()
            .filter(|segment| {
                segment
                    .tool_json
                    .as_ref()
                    .is_some_and(|surf| Arc::ptr_eq(surf, self))
            })
            .cloned()
            .collect();
        surface.apply(&projected)
    }
}

pub(crate) fn json_tool_segments(segments: &[Segment]) -> Result<Vec<Segment>, GuardrailError> {
    if !segments.iter().any(|s| s.tool_json.is_some()) {
        return Ok(segments.to_vec());
    }
    let mut out = Vec::with_capacity(segments.len());
    for segment in segments {
        let Some(ref tool_json) = segment.tool_json else {
            out.push(segment.clone());
            continue;
        };
        if segment.id != "json0" {
            continue;
        }
        let document = tool_json.apply(segments)?;
        out.push(segment.with_text(document.raw()));
    }
    Ok(out)
}

const INPUT_FIELDS: &[&str] = &[
    "messages",
    "input",
    "inputs",
    "prompt",
    "contents",
    "system",
    "systemInstruction",
    "instructions",
    "tools",
    "functions",
    "toolConfig",
    "tool_choice",
    "response_format",
    "generationConfig",
    "inferenceConfig",
    "text",
    "query",
    "documents",
    "instances",
    "inputText",
    "generateContentRequest",
];

const OUTPUT_FIELDS: &[&str] = &[
    "choices",
    "output",
    "content",
    "candidates",
    "output_text",
    "refusal",
    "predictions",
    "results",
    "message",
    "generation",
    "generated_text",
    "completion",
    "text",
    "response",
];

pub fn native_surface(document: &Document, output: bool) -> Result<Surface, GuardrailError> {
    let mut surface = Surface {
        segments: Vec::new(),
        unavailable: false,
        slots: Vec::new(),
        document: document.clone(),
    };
    let fields = if output { OUTPUT_FIELDS } else { INPUT_FIELDS };
    let root = document.root();
    let mut recognized = false;
    for &field in fields {
        if let Some(value) = root.lookup(field) {
            if !output && field == "prompt" && value.kind() != Kind::String {
                if value.kind() != Kind::Array {
                    return Err(GuardrailError::SurfaceUnavailable);
                }
                if value
                    .elements()
                    .iter()
                    .any(|item| item.kind() != Kind::String)
                {
                    return Err(GuardrailError::SurfaceUnavailable);
                }
            }
            recognized = true;
            let ptr = oif::pointer("", field);
            surface.walk(&value, &ptr, &Role::Empty, &SegmentKind::Text, "", "");
        }
    }
    if !recognized || surface.unavailable {
        return Err(GuardrailError::SurfaceUnavailable);
    }
    validate_segments(&surface.segments)?;
    Ok(surface)
}

impl Surface {
    fn add(
        &mut self,
        value: &Value,
        pointer: &str,
        role: &Role,
        kind: &SegmentKind,
        name: &str,
        call_id: &str,
    ) {
        let (raw, is_text) = match value.text() {
            Some(text) => (text, true),
            None => (value.raw().to_owned(), false),
        };
        let text = if !is_text || *kind == SegmentKind::ToolCall {
            unescape_json(&raw)
        } else {
            raw
        };
        let id = format!("s{}", self.segments.len());
        self.segments.push(Segment {
            id,
            role: role.clone(),
            text,
            kind: kind.clone(),
            tool_name: name.to_owned(),
            tool_call_id: call_id.to_owned(),
            untrusted: *kind == SegmentKind::ToolResult && name.is_empty(),
            tool_json: None,
        });
        self.slots.push(SurfaceSlot {
            pointer: pointer.to_owned(),
            raw_json: !is_text,
        });
    }

    fn walk(
        &mut self,
        value: &Value,
        pointer: &str,
        role: &Role,
        kind: &SegmentKind,
        name: &str,
        call_id: &str,
    ) {
        match value.kind() {
            Kind::String => self.add(value, pointer, role, kind, name, call_id),
            Kind::Array => {
                for (idx, item) in value.elements().iter().enumerate() {
                    let next = oif::pointer(pointer, &idx.to_string());
                    self.walk(item, &next, role, kind, name, call_id);
                }
            }
            Kind::Object => {
                let object_role = Role::from_raw(&member_text(value, "role", role.as_str()));
                let object_kind = segment_kind_of(value, &object_role, kind);
                let object_name = member_text(value, "name", name);
                let object_call_id = tool_result_call_id(value, &object_kind, call_id);
                self.walk_object(
                    value,
                    pointer,
                    &object_role,
                    &object_kind,
                    &object_name,
                    &object_call_id,
                );
            }
            Kind::Absent | Kind::Null | Kind::Boolean | Kind::Number => {}
        }
    }

    fn walk_object(
        &mut self,
        value: &Value,
        pointer: &str,
        role: &Role,
        kind: &SegmentKind,
        name: &str,
        call_id: &str,
    ) {
        for member in value.members() {
            let next = oif::pointer(pointer, &member.name);
            match member.name.as_str() {
                "role" | "type" | "id" | "call_id" | "tool_call_id" | "tool_use_id" | "status"
                | "index" | "finish_reason" | "stop_reason" | "signature" | "thoughtSignature"
                | "encrypted_content" => {}
                "image_url" | "inlineData" | "inline_data" | "fileData" | "input_audio"
                | "redacted_thinking" => {
                    self.unavailable = true;
                }
                "function" => {
                    let fn_kind = function_kind(&member.value);
                    self.walk(&member.value, &next, role, &fn_kind, name, call_id);
                }
                "function_call" | "functionCall" | "toolUse" => {
                    self.walk(
                        &member.value,
                        &next,
                        role,
                        &SegmentKind::ToolCall,
                        name,
                        call_id,
                    );
                }
                "functionResponse" | "toolResult" => {
                    self.walk(
                        &member.value,
                        &next,
                        role,
                        &SegmentKind::ToolResult,
                        name,
                        call_id,
                    );
                }
                "arguments" | "args" => {
                    self.add(
                        &member.value,
                        &next,
                        role,
                        &SegmentKind::ToolCall,
                        name,
                        call_id,
                    );
                }
                "input" => {
                    if *kind == SegmentKind::ToolCall {
                        self.add(&member.value, &next, role, kind, name, call_id);
                    } else {
                        self.walk(&member.value, &next, role, kind, name, call_id);
                    }
                }
                "parameters" | "input_schema" | "inputSchema" | "parametersJsonSchema" => {
                    self.add(
                        &member.value,
                        &next,
                        role,
                        &SegmentKind::ToolDefinition,
                        name,
                        call_id,
                    );
                }
                "name" => {
                    if matches!(kind, SegmentKind::Text | SegmentKind::ToolDefinition) {
                        self.add(
                            &member.value,
                            &next,
                            role,
                            &SegmentKind::ToolDefinition,
                            name,
                            call_id,
                        );
                    }
                }
                _ => self.walk(&member.value, &next, role, kind, name, call_id),
            }
        }
    }

    pub fn apply(&self, segments: &[Segment]) -> Result<Document, GuardrailError> {
        if segments.len() != self.segments.len() {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        let mut changes = Vec::new();
        for (idx, segment) in segments.iter().enumerate() {
            if segment.id != self.segments[idx].id {
                return Err(GuardrailError::SurfaceUnavailable);
            }
            if segment.text == self.segments[idx].text {
                continue;
            }
            let encoded = if self.slots[idx].raw_json {
                if serde_json::from_str::<serde_json::Value>(&segment.text).is_err() {
                    return Err(GuardrailError::SurfaceUnavailable);
                }
                segment.text.clone()
            } else {
                serde_json::to_string(&segment.text)
                    .map_err(|_| GuardrailError::SurfaceUnavailable)?
            };
            changes.push(Change::set(
                self.slots[idx].pointer.clone(),
                encoded,
                Origin::ExplicitTransform,
                "guardrail transformation",
            ));
        }
        if changes.is_empty() {
            return Ok(self.document.clone());
        }
        oif::apply(&self.document, &changes).map_err(|_| GuardrailError::SurfaceUnavailable)
    }

    pub fn replacement(&self, index: usize, text: &str) -> String {
        if self.slots.get(index).is_some_and(|slot| slot.raw_json) {
            serde_json::to_string(text).unwrap_or_else(|_| text.to_owned())
        } else {
            text.to_owned()
        }
    }

    pub fn text_at(&self, pointer: &str) -> Vec<String> {
        let prefix = format!("{pointer}/");
        self.slots
            .iter()
            .enumerate()
            .filter(|(_, slot)| slot.pointer == pointer || slot.pointer.starts_with(&prefix))
            .map(|(idx, _)| self.segments[idx].text.clone())
            .collect()
    }
}

fn unescape_json(text: &str) -> String {
    let Ok(val) = serde_json::from_str::<serde_json::Value>(text) else {
        return text.to_owned();
    };
    serde_json::to_string(&val).unwrap_or_else(|_| text.to_owned())
}

fn member_text(value: &Value, field: &str, inherited: &str) -> String {
    value
        .lookup(field)
        .map_or_else(|| inherited.to_owned(), |m| m.text().unwrap_or_default())
}

fn segment_kind_of(value: &Value, role: &Role, inherited: &SegmentKind) -> SegmentKind {
    match member_text(value, "type", "").as_str() {
        "tool_use" | "function_call" => SegmentKind::ToolCall,
        "tool_result" | "function_call_output" => SegmentKind::ToolResult,
        _ if *role == Role::Tool => SegmentKind::ToolResult,
        _ => inherited.clone(),
    }
}

fn function_kind(value: &Value) -> SegmentKind {
    if value.lookup("arguments").is_some() {
        SegmentKind::ToolCall
    } else {
        SegmentKind::ToolDefinition
    }
}

fn tool_result_call_id(value: &Value, kind: &SegmentKind, inherited: &str) -> String {
    if *kind != SegmentKind::ToolResult {
        return inherited.to_owned();
    }
    for field in ["tool_call_id", "tool_use_id", "call_id", "id"] {
        let id = member_text(value, field, "");
        if !id.is_empty() {
            return id;
        }
    }
    inherited.to_owned()
}
