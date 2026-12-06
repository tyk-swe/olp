use std::collections::HashSet;
use std::sync::Arc;

use olp_domain::guardrail::{Action, OnError, Phase, Scope};
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::engine::Masking;
use crate::surface::JsonSurface;

pub const MAX_SEGMENTS: usize = 2048;
pub const MAX_CONTENT_BYTES: usize = 8 << 20;
pub const MAX_FINDINGS: usize = 4096;
pub const DEFAULT_WINDOW_BYTES: usize = 64 << 10;
pub const MAX_WINDOW_BYTES: usize = 1 << 20;
pub const INSTALLATION_PROJECT: &str = "installation";

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum GuardrailError {
    #[error("guardrail_blocked")]
    Blocked,
    #[error("guardrail_surface_unavailable")]
    SurfaceUnavailable,
    #[error("guardrail evaluation failed")]
    EvaluationFailed,
    #[error("{0}")]
    InvalidConfig(String),
    #[error("guardrail vendor unavailable")]
    VendorUnavailable,
}

impl GuardrailError {
    pub fn invalid_config(message: impl Into<String>) -> Self {
        Self::InvalidConfig(message.into())
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Hash)]
pub enum Role {
    #[default]
    Empty,
    System,
    User,
    Assistant,
    Tool,
    Developer,
    Custom(String),
}

impl Role {
    pub fn as_str(&self) -> &str {
        match self {
            Self::Empty => "",
            Self::System => "system",
            Self::User => "user",
            Self::Assistant => "assistant",
            Self::Tool => "tool",
            Self::Developer => "developer",
            Self::Custom(other) => other,
        }
    }

    pub fn from_raw(raw: &str) -> Self {
        match raw {
            "" => Self::Empty,
            "system" => Self::System,
            "user" => Self::User,
            "assistant" => Self::Assistant,
            "tool" => Self::Tool,
            "developer" => Self::Developer,
            other => Self::Custom(other.to_owned()),
        }
    }

    pub fn is_empty(&self) -> bool {
        self.as_str().is_empty()
    }
}

impl From<&str> for Role {
    fn from(value: &str) -> Self {
        Self::from_raw(value)
    }
}

impl Serialize for Role {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(self.as_str())
    }
}

impl<'de> Deserialize<'de> for Role {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let raw = String::deserialize(deserializer)?;
        Ok(Self::from_raw(&raw))
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Hash)]
pub enum SegmentKind {
    #[default]
    Text,
    ToolCall,
    ToolResult,
    ToolDefinition,
    Custom(String),
}

impl SegmentKind {
    pub fn as_str(&self) -> &str {
        match self {
            Self::Text => "",
            Self::ToolCall => "tool_call",
            Self::ToolResult => "tool_result",
            Self::ToolDefinition => "tool_definition",
            Self::Custom(other) => other,
        }
    }

    pub fn from_raw(raw: &str) -> Self {
        match raw {
            "" => Self::Text,
            "tool_call" => Self::ToolCall,
            "tool_result" => Self::ToolResult,
            "tool_definition" => Self::ToolDefinition,
            other => Self::Custom(other.to_owned()),
        }
    }

    pub fn is_empty(&self) -> bool {
        self.as_str().is_empty()
    }
}

impl From<&str> for SegmentKind {
    fn from(value: &str) -> Self {
        Self::from_raw(value)
    }
}

impl Serialize for SegmentKind {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(self.as_str())
    }
}

impl<'de> Deserialize<'de> for SegmentKind {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let raw = String::deserialize(deserializer)?;
        Ok(Self::from_raw(&raw))
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Revision {
    #[serde(default, skip_serializing_if = "is_zero_i64")]
    pub revision: i64,
    pub id: String,
    pub guardrail_id: String,
    #[serde(default)]
    pub project_id: String,
    #[serde(default)]
    pub name: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub configuration: serde_json::Value,
    pub timeout_ms: i64,
    pub on_error: OnError,
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if passes field by reference"
)]
const fn is_zero_i64(value: &i64) -> bool {
    *value == 0
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if passes field by reference"
)]
const fn is_false(value: &bool) -> bool {
    !*value
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Entry {
    pub guardrail_id: String,
    pub revision_id: String,
    pub phase: Phase,
    pub action: Action,
    #[serde(default, skip_serializing_if = "is_false")]
    pub monitor: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub mandatory: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct PolicyRevision {
    pub id: String,
    pub policy_id: String,
    pub project_id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub revision: i64,
    #[serde(default)]
    pub entries: Vec<Entry>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Attachment {
    pub id: String,
    pub scope: Scope,
    pub scope_id: String,
    pub policy_revision_id: String,
    #[serde(default)]
    pub order: i32,
}

impl Attachment {
    pub(crate) fn same_slot(&self, other: &Self) -> bool {
        self.scope == other.scope && self.scope_id == other.scope_id && self.order == other.order
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Boundary {
    pub project_id: String,
    pub route_id: String,
    pub toolset_id: String,
    pub key_id: String,
}

pub fn project_pointer(project: &str) -> Option<&str> {
    if project.is_empty() || project == INSTALLATION_PROJECT {
        None
    } else {
        Some(project)
    }
}

pub fn project_of(project: Option<&str>) -> &str {
    project.unwrap_or(INSTALLATION_PROJECT)
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Segment {
    pub id: String,
    #[serde(default, skip_serializing_if = "Role::is_empty")]
    pub role: Role,
    pub text: String,
    #[serde(default, skip_serializing_if = "SegmentKind::is_empty")]
    pub kind: SegmentKind,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tool_name: String,
    #[serde(skip)]
    pub tool_call_id: String,
    #[serde(default, skip_serializing_if = "is_false")]
    pub untrusted: bool,
    #[serde(skip)]
    pub(crate) tool_json: Option<Arc<JsonSurface>>,
}

impl PartialEq for Segment {
    fn eq(&self, other: &Self) -> bool {
        self.id == other.id
            && self.role == other.role
            && self.text == other.text
            && self.kind == other.kind
            && self.tool_name == other.tool_name
            && self.tool_call_id == other.tool_call_id
            && self.untrusted == other.untrusted
    }
}

impl Eq for Segment {}

impl Segment {
    pub fn text(id: impl Into<String>, text: impl Into<String>) -> Self {
        Self {
            id: id.into(),
            text: text.into(),
            ..Self::default()
        }
    }

    pub fn tool_call(
        id: impl Into<String>,
        tool_name: impl Into<String>,
        text: impl Into<String>,
    ) -> Self {
        Self {
            id: id.into(),
            text: text.into(),
            kind: SegmentKind::ToolCall,
            tool_name: tool_name.into(),
            ..Self::default()
        }
    }

    pub fn tool_result(
        id: impl Into<String>,
        tool_name: impl Into<String>,
        text: impl Into<String>,
    ) -> Self {
        Self {
            id: id.into(),
            text: text.into(),
            kind: SegmentKind::ToolResult,
            tool_name: tool_name.into(),
            ..Self::default()
        }
    }

    pub fn with_role(mut self, role: Role) -> Self {
        self.role = role;
        self
    }

    pub fn with_kind(mut self, kind: SegmentKind) -> Self {
        self.kind = kind;
        self
    }

    pub fn with_tool_name(mut self, tool_name: impl Into<String>) -> Self {
        self.tool_name = tool_name.into();
        self
    }

    pub fn with_tool_call_id(mut self, tool_call_id: impl Into<String>) -> Self {
        self.tool_call_id = tool_call_id.into();
        self
    }

    pub const fn with_untrusted(mut self, untrusted: bool) -> Self {
        self.untrusted = untrusted;
        self
    }

    pub fn restore(&self, masks: Option<&Masking>) -> Self {
        let restored = masks.map_or_else(|| self.text.clone(), |m| m.restore(&self.text));
        self.with_text(restored)
    }

    pub fn with_text(&self, text: impl Into<String>) -> Self {
        Self {
            id: self.id.clone(),
            role: self.role.clone(),
            text: text.into(),
            kind: self.kind.clone(),
            tool_name: self.tool_name.clone(),
            tool_call_id: self.tool_call_id.clone(),
            untrusted: self.untrusted,
            tool_json: self.tool_json.clone(),
        }
    }
}

pub fn input_provenance(input: &[Segment]) -> Vec<Segment> {
    input
        .iter()
        .filter(|segment| segment.kind == SegmentKind::ToolResult)
        .map(|segment| Segment {
            id: format!("input_{}", segment.id),
            role: segment.role.clone(),
            text: segment.text.clone(),
            kind: segment.kind.clone(),
            tool_name: segment.tool_name.clone(),
            tool_call_id: segment.tool_call_id.clone(),
            untrusted: segment.untrusted,
            tool_json: segment.tool_json.clone(),
        })
        .collect()
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Evaluation {
    #[serde(default)]
    pub request_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub route: String,
    pub phase: Phase,
    #[serde(default)]
    pub segments: Vec<Segment>,
    #[serde(skip)]
    pub compression_exempt_ids: Vec<String>,
    #[serde(skip)]
    pub workflow_recovery: bool,
    #[serde(skip)]
    pub internal_model: bool,
    #[serde(skip)]
    pub partial: bool,
    #[serde(skip)]
    pub(crate) complete_segments: HashSet<String>,
}

impl Evaluation {
    pub fn new(phase: Phase, segments: Vec<Segment>) -> Self {
        Self {
            request_id: String::new(),
            route: String::new(),
            phase,
            segments,
            compression_exempt_ids: Vec::new(),
            workflow_recovery: false,
            internal_model: false,
            partial: false,
            complete_segments: HashSet::new(),
        }
    }
}
