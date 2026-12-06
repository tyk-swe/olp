use std::collections::BTreeMap;

use olp_domain::oif::{
    Change, OifDocument, OifError, OifResult, Origin, Request as OifRequest, pointer,
};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use thiserror::Error;

use super::format::WireFormat;

pub fn is_responses_item_reference(kind: &str, has_id: bool) -> bool {
    kind == "item_reference" || (kind.is_empty() && has_id)
}

pub fn is_response_lifecycle_event(kind: &str) -> bool {
    matches!(
        kind,
        "response.created"
            | "response.queued"
            | "response.in_progress"
            | "response.completed"
            | "response.incomplete"
            | "response.failed"
    )
}

pub fn response_status_finished(status: &str) -> bool {
    matches!(status, "completed" | "incomplete" | "failed" | "cancelled")
}

pub fn valid_response_status(status: &str) -> bool {
    matches!(status, "queued" | "in_progress" | "cancelling") || response_status_finished(status)
}

pub fn is_terminal_response_event(kind: &str) -> bool {
    is_response_lifecycle_event(kind)
        && kind
            .strip_prefix("response.")
            .is_some_and(response_status_finished)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum BatchStage {
    Unknown,
    Validating,
    InProgress,
    Finalizing,
    Cancelling,
    Terminal,
}

impl BatchStage {
    pub fn of(status: &str) -> Self {
        match status {
            "validating" => Self::Validating,
            "in_progress" => Self::InProgress,
            "finalizing" => Self::Finalizing,
            "cancelling" => Self::Cancelling,
            "completed" | "failed" | "expired" | "cancelled" => Self::Terminal,
            _ => Self::Unknown,
        }
    }
}

pub fn batch_endpoint(endpoint: &str) -> &str {
    match endpoint {
        "/chat/completions" => "/v1/chat/completions",
        "/responses" => "/v1/responses",
        "/completions" => "/v1/completions",
        "/embeddings" => "/v1/embeddings",
        _ => endpoint,
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum LineOperation {
    Generation,
    Embeddings,
}

pub fn batch_line_operation(endpoint: &str) -> Option<LineOperation> {
    match batch_endpoint(endpoint) {
        "/v1/embeddings" => Some(LineOperation::Embeddings),
        "/v1/chat/completions" | "/v1/responses" | "/v1/completions" => {
            Some(LineOperation::Generation)
        }
        _ => None,
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum VideoJobState {
    Queued,
    Running,
    Succeeded,
    Failed,
}

impl VideoJobState {
    pub fn of(status: &str) -> Option<Self> {
        match status {
            "queued" => Some(Self::Queued),
            "in_progress" => Some(Self::Running),
            "completed" => Some(Self::Succeeded),
            "failed" => Some(Self::Failed),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct Usage {
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub total_tokens: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cached_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cache_write_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cache_write_5m_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cache_write_1h_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub audio_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cached_audio_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub audio_output_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub image_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cached_image_input_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub image_output_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub tool_calls: BTreeMap<String, i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub reasoning_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub media_units: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct ToolCall {
    pub id: String,
    pub name: String,
    pub arguments: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("upstream protocol violation: {detail}")]
pub struct ProtocolError {
    pub detail: String,
    pub truncated: bool,
}

impl ProtocolError {
    pub fn new(detail: impl Into<String>) -> Self {
        Self {
            detail: detail.into(),
            truncated: false,
        }
    }

    pub fn truncated(detail: impl Into<String>) -> Self {
        Self {
            detail: detail.into(),
            truncated: true,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("upstream error: {message}")]
pub struct UpstreamError {
    pub kind: String,
    pub code: String,
    pub message: String,
}

impl UpstreamError {
    pub fn redacted<F>(&self, redact: F) -> Self
    where
        F: Fn(&str) -> String,
    {
        Self {
            kind: redact(&self.kind),
            code: redact(&self.code),
            message: redact(&self.message),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{message}")]
pub struct RequestError {
    pub code: String,
    pub message: String,
    pub param: String,
}

impl RequestError {
    pub fn new(
        code: impl Into<String>,
        message: impl Into<String>,
        param: impl Into<String>,
    ) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            param: param.into(),
        }
    }
}

#[derive(Debug, Error)]
pub enum WireError {
    #[error(transparent)]
    Request(#[from] RequestError),
    #[error(transparent)]
    Protocol(#[from] ProtocolError),
    #[error(transparent)]
    Upstream(#[from] UpstreamError),
    #[error("upstream event exceeds the configured size limit")]
    EventTooLarge,
    #[error("aggregated upstream stream exceeds the response size limit")]
    AggregateTooLarge,
    #[error(transparent)]
    Oif(#[from] OifError),
}

impl From<olp_domain::oif::SourceError> for WireError {
    fn from(err: olp_domain::oif::SourceError) -> Self {
        Self::Oif(OifError::Source(err))
    }
}

#[derive(Debug, Clone, Default)]
pub struct Completion {
    pub native: Option<OifResult>,
    pub body: Vec<u8>,
    pub upstream_id: String,
    pub provider_model: String,
    pub finish_reason: String,
    pub output_text: String,
    pub reasoning_text: String,
    pub refusal: String,
    pub tool_calls: Vec<ToolCall>,
    pub usage: Option<Usage>,
    pub usage_complete: bool,
    pub terminal: bool,
    pub failure: Option<UpstreamError>,
}

impl Completion {
    pub fn native_response_outcome(&self) -> (bool, Option<&UpstreamError>) {
        (self.terminal, self.failure.as_ref())
    }
}

#[derive(Debug, Clone)]
pub struct WireRequest {
    pub family: WireFormat,
    pub route: String,
    pub stream: bool,
    pub include_usage: bool,
    source: OifRequest,
    validated_raw: Option<String>,
    validated_format: Option<WireFormat>,
}

impl WireRequest {
    pub fn new(
        family: WireFormat,
        route: impl Into<String>,
        stream: bool,
        doc: OifDocument,
    ) -> Result<Self, OifError> {
        let source = OifRequest::new(family.descriptor(stream), doc)?;
        Ok(Self {
            family,
            route: route.into(),
            stream,
            include_usage: false,
            source,
            validated_raw: None,
            validated_format: None,
        })
    }

    pub fn field(&self, name: &str) -> Option<&str> {
        let found = self.source.document().root().lookup(name)?;
        let span = found.span();
        self.source.document().raw().get(span.as_range())
    }

    pub fn oif(&self) -> &OifRequest {
        &self.source
    }

    pub fn document(&self) -> &OifDocument {
        self.source.document()
    }

    pub fn fields(&self) -> BTreeMap<String, Box<RawValue>> {
        self.source.document().fields()
    }

    pub fn with_field(&self, name: &str, value: &str) -> Result<Self, OifError> {
        let change = Change::set(
            pointer("", name),
            value,
            Origin::ResourceBinding,
            "gateway resource reference",
        );
        let source = self.source.with_changes(&[change])?;
        Ok(Self {
            family: self.family,
            route: self.route.clone(),
            stream: self.stream,
            include_usage: self.include_usage,
            source,
            validated_raw: None,
            validated_format: None,
        })
    }

    pub fn with_resource_bindings(&self, changes: &[Change]) -> Result<Self, OifError> {
        let bound: Vec<Change> = changes
            .iter()
            .cloned()
            .map(|mut c| {
                c.origin = Origin::ResourceBinding;
                c
            })
            .collect();
        let source = self.source.with_changes(&bound)?;
        Ok(Self {
            family: self.family,
            route: self.route.clone(),
            stream: self.stream,
            include_usage: self.include_usage,
            source,
            validated_raw: None,
            validated_format: None,
        })
    }

    pub fn validated(&self) -> Self {
        let source = self
            .source
            .with_descriptor(self.family.descriptor(self.stream));
        let raw = source.document().raw().to_owned();
        Self {
            family: self.family,
            route: self.route.clone(),
            stream: self.stream,
            include_usage: self.include_usage,
            source,
            validated_raw: Some(raw),
            validated_format: Some(self.family),
        }
    }

    pub fn is_validated(&self) -> bool {
        self.validated_format == Some(self.family)
            && self.validated_raw.as_deref() == Some(self.source.document().raw())
    }
}
