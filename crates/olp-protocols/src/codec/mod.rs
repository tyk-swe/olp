pub mod anthropic;
pub mod bedrock;
pub mod gemini;
mod gemini_usage;
pub mod openai;
pub mod reasoning;

use std::collections::BTreeMap;

use olp_domain::oif::{Limits, OifDocument, parse_json};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value as JsonValue};

use crate::wire::{
    Completion, ProtocolError, RequestError, ToolCall, UpstreamError, Usage, WireError, WireFormat,
    WireRequest,
};

pub use reasoning::{ReasoningControls, reasoning_visibility, supports_reasoning_level};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum PartKind {
    Text,
    Image,
    Audio,
    Document,
    Video,
}

impl PartKind {
    pub fn from_mime(mime: &str) -> Option<Self> {
        let major = mime.split('/').next().unwrap_or("").to_ascii_lowercase();
        match major.as_str() {
            "" => None,
            "image" => Some(Self::Image),
            "audio" => Some(Self::Audio),
            "video" => Some(Self::Video),
            _ => Some(Self::Document),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct CanonicalPart {
    pub kind: Option<PartKind>,
    pub text: String,
    pub data: String,
    pub url: String,
    pub mime: String,
    pub detail: String,
    pub filename: String,
    pub provider_file: bool,
}

impl CanonicalPart {
    pub fn text(text: impl Into<String>) -> Self {
        Self {
            kind: Some(PartKind::Text),
            text: text.into(),
            ..Self::default()
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct CanonicalMessage {
    pub role: String,
    pub name: String,
    pub tool_id: String,
    pub tool_error: bool,
    pub parts: Vec<CanonicalPart>,
    pub calls: Vec<ToolCall>,
}

impl CanonicalMessage {
    pub fn joined_text(&self) -> String {
        let mut out = String::new();
        for p in &self.parts {
            out.push_str(&p.text);
        }
        out
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
pub struct CanonicalTool {
    pub name: String,
    pub description: String,
    pub schema: JsonValue,
}

#[derive(Debug, Clone, Default)]
pub struct CanonicalRequest {
    pub messages: Vec<CanonicalMessage>,
    pub tools: Vec<CanonicalTool>,
    pub parameters: BTreeMap<String, JsonValue>,
    pub extensions: Vec<String>,
    pub reasoning: ReasoningControls,
    pub stream: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum StreamChunk {
    Start {
        id: String,
        model: String,
    },
    TextDelta(String),
    ReasoningDelta(String),
    RefusalDelta(String),
    ToolCallDelta {
        index: usize,
        id: String,
        name: String,
        arguments: String,
    },
    Finish {
        reason: String,
    },
    Usage(Usage),
    Done,
}

pub trait SurfaceCodec: Send + Sync {
    fn format(&self) -> WireFormat;

    fn parse_request(&self, body: &[u8], route: &str) -> Result<WireRequest, WireError> {
        let doc = parse_json(body, Limits::default())?;
        if doc.root().kind() != olp_domain::oif::Kind::Object {
            return Err(RequestError::new(
                "invalid_request",
                "request body must be a JSON object",
                "",
            )
            .into());
        }
        let stream = doc
            .root()
            .lookup("stream")
            .and_then(|v| v.as_bool())
            .unwrap_or(matches!(self.format(), WireFormat::GeminiStream));
        let mut req = WireRequest::new(self.format(), route, stream, doc)?;
        if let Some(opts) = req.document().root().lookup("stream_options")
            && opts.lookup("include_usage").and_then(|v| v.as_bool()) == Some(true)
        {
            req.include_usage = true;
        }
        Ok(req.validated())
    }

    fn decode_canonical(&self, req: &WireRequest) -> Result<CanonicalRequest, WireError>;

    fn encode_canonical(
        &self,
        req: &CanonicalRequest,
        model: &str,
    ) -> Result<Map<String, JsonValue>, WireError>;

    fn decode_response(
        &self,
        body: &[u8],
        route: &str,
        target: WireFormat,
    ) -> Result<Completion, WireError>;

    fn render_response(
        &self,
        completion: &Completion,
        route: &str,
        show_reasoning: bool,
    ) -> Vec<u8>;
}

pub fn codec_for(format: WireFormat) -> Option<&'static dyn SurfaceCodec> {
    static CHAT: openai::OpenAiChatCodec = openai::OpenAiChatCodec;
    static RESPONSES: openai::OpenAiResponsesCodec = openai::OpenAiResponsesCodec;
    static COMPLETIONS: openai::OpenAiCompletionsCodec = openai::OpenAiCompletionsCodec;
    static ANTHROPIC: anthropic::AnthropicCodec = anthropic::AnthropicCodec;
    static GEMINI: gemini::GeminiCodec = gemini::GeminiCodec { stream: false };
    static GEMINI_STREAM: gemini::GeminiCodec = gemini::GeminiCodec { stream: true };
    static BEDROCK: bedrock::BedrockCodec = bedrock::BedrockCodec;

    match format {
        WireFormat::Chat => Some(&CHAT),
        WireFormat::Responses => Some(&RESPONSES),
        WireFormat::Completions => Some(&COMPLETIONS),
        WireFormat::Anthropic => Some(&ANTHROPIC),
        WireFormat::Gemini => Some(&GEMINI),
        WireFormat::GeminiStream => Some(&GEMINI_STREAM),
        WireFormat::Bedrock => Some(&BEDROCK),
        _ => None,
    }
}

pub fn parse_request(
    format: WireFormat,
    body: &[u8],
    route: &str,
) -> Result<WireRequest, WireError> {
    let codec = codec_for(format).ok_or_else(|| {
        RequestError::new(
            "unsupported_format",
            format!("no generation codec for format {}", format.as_str()),
            "format",
        )
    })?;
    codec.parse_request(body, route)
}

pub fn translate_request(
    source: &WireRequest,
    target: WireFormat,
    model: &str,
) -> Result<OifDocument, WireError> {
    let src_codec = codec_for(source.family).ok_or_else(|| {
        RequestError::new("unsupported_format", "unsupported source format", "format")
    })?;
    let dst_codec = codec_for(target).ok_or_else(|| {
        RequestError::new("unsupported_format", "unsupported target format", "format")
    })?;
    let mut canonical = src_codec.decode_canonical(source)?;
    canonical.stream = source.stream;
    let mut encoded = dst_codec.encode_canonical(&canonical, model)?;
    canonical.reasoning.write_to(&mut encoded, target)?;
    let bytes = serde_json::to_vec(&JsonValue::Object(encoded))
        .map_err(|e| ProtocolError::new(e.to_string()))?;
    Ok(parse_json(&bytes, Limits::default())?)
}

pub fn decode_response(
    source: WireFormat,
    body: &[u8],
    route: &str,
    target: WireFormat,
) -> Result<Completion, WireError> {
    let codec = codec_for(source)
        .ok_or_else(|| ProtocolError::new(format!("unsupported response format {source}")))?;
    codec.decode_response(body, route, target)
}

pub fn render_response(
    target: WireFormat,
    completion: &Completion,
    route: &str,
    show_reasoning: bool,
) -> Vec<u8> {
    if let Some(codec) = codec_for(target) {
        return codec.render_response(completion, route, show_reasoning);
    }
    openai::OpenAiChatCodec.render_response(completion, route, show_reasoning)
}

pub fn translate_response(
    source: WireFormat,
    target: WireFormat,
    body: &[u8],
    route: &str,
    caller: Option<&WireRequest>,
) -> Result<Completion, WireError> {
    let mut completion = decode_response(source, body, route, target)?;
    let native =
        source == target || (source == WireFormat::Gemini && target == WireFormat::GeminiStream);
    if !native || completion.body.is_empty() {
        let show = reasoning_visibility(target, caller);
        completion.body = render_response(target, &completion, route, show);
    }
    Ok(completion)
}

pub fn parse_error_body(body: &[u8]) -> Option<UpstreamError> {
    openai::parse_error_body(body)
}

pub(crate) fn json_str<'a>(obj: &'a Map<String, JsonValue>, key: &str) -> &'a str {
    obj.get(key).and_then(JsonValue::as_str).unwrap_or("")
}

pub(crate) fn parse_json_object(body: &[u8]) -> Result<Map<String, JsonValue>, WireError> {
    match serde_json::from_slice::<JsonValue>(body) {
        Ok(JsonValue::Object(map)) => Ok(map),
        Ok(_) => Err(ProtocolError::new("expected JSON object").into()),
        Err(err) => Err(ProtocolError::new(format!("invalid JSON: {err}")).into()),
    }
}

pub(crate) fn parse_base64_data_url(value: &str) -> Option<(&str, &str)> {
    let (header, data) = value.split_once(',')?;
    let mime = header.strip_prefix("data:")?.strip_suffix(";base64")?;
    if mime.is_empty() {
        return None;
    }
    Some((mime, data))
}

pub(crate) fn splice_model_body(
    doc: &OifDocument,
    field: &str,
    route: &str,
    set_if_absent: bool,
) -> Vec<u8> {
    let quoted = serde_json::to_string(route).unwrap_or_else(|_| format!(r#""{route}""#));
    crate::jsonshape::sorted_object(
        doc.raw(),
        &doc.root(),
        if field.is_empty() { None } else { Some(field) },
        &quoted,
        set_if_absent,
        None,
    )
}
