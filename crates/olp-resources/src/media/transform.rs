use std::collections::BTreeMap;

use olp_domain::media::MediaOperation;
use olp_platform::staging::Handle;
use serde_json::{Map, Value};

use crate::media::MediaError;
use crate::media::spool::FormField;

pub use crate::media::encode::{encode_job, encode_request};
pub use crate::media::wire_audio::{decode_transcription_json, encode_transcription_json};
pub use crate::media::wire_images::{
    decode_bedrock_images, decode_image_response, decode_vertex_images, encode_image_response,
};
pub use crate::media::wire_video::{
    decode_video_delete_response, decode_video_object, encode_strict_video_object,
    encode_video_delete_response, encode_video_list_response, encode_video_object,
    valid_strict_video_job_source,
};

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CallEndpoint {
    Path {
        path: String,
        query: BTreeMap<String, String>,
    },
    Absolute {
        url: String,
        signing_service: String,
    },
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CallBody {
    None,
    Json(Vec<u8>),
    NativeJson(Vec<u8>),
    Form(Vec<FormField>),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ReplyKind {
    Image,
    VertexImage { expected: i64 },
    BedrockImage { expected: i64 },
    Audio,
    Transcript { format: String },
    Events,
    VideoJob,
    VideoDeleted,
    VideoContent,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UpstreamCall {
    pub method: &'static str,
    pub endpoint: CallEndpoint,
    pub accept: &'static str,
    pub body: CallBody,
    pub reply: ReplyKind,
    pub ambiguous: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum JobCall {
    VideoGet { id: String },
    VideoContent { id: String, variant: String },
    VideoDelete { id: String },
}

impl JobCall {
    pub const fn operation(&self) -> MediaOperation {
        match self {
            Self::VideoGet { .. } => MediaOperation::VideoGet,
            Self::VideoContent { .. } => MediaOperation::VideoContent,
            Self::VideoDelete { .. } => MediaOperation::VideoDelete,
        }
    }

    pub fn upstream(&self) -> &str {
        match self {
            Self::VideoGet { id } | Self::VideoContent { id, .. } | Self::VideoDelete { id } => id,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImageUsage {
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub total_tokens: i64,
    pub image_input_tokens: Option<i64>,
    pub image_output_tokens: Option<i64>,
    pub audio_input_tokens: Option<i64>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImageArtifact {
    pub url: Option<String>,
    pub handle: Option<Handle>,
    pub revised_prompt: Option<String>,
}

#[derive(Debug, Clone)]
pub struct ImageResult {
    pub created_at: i64,
    pub images: Vec<ImageArtifact>,
    pub usage: Option<ImageUsage>,
    pub extra: Map<String, Value>,
    pub data_extra: Vec<Map<String, Value>>,
    pub usage_extra: Map<String, Value>,
}

#[derive(Debug, Clone)]
pub struct AudioResult {
    pub audio: Vec<u8>,
    pub content_type: String,
    pub tokens: Option<ImageUsage>,
}

#[derive(Debug, Clone)]
pub struct TranscriptionSegment {
    pub id: Option<Value>,
    pub start: f64,
    pub end: f64,
    pub text: String,
    pub speaker: Option<String>,
    pub extra: Map<String, Value>,
}

#[derive(Debug, Clone)]
pub struct TranscriptionResult {
    pub text_only: bool,
    pub tokens: Option<ImageUsage>,
    pub text: String,
    pub language: Option<String>,
    pub duration_seconds: Option<f64>,
    pub segments: Option<Vec<TranscriptionSegment>>,
    pub extra: Map<String, Value>,
}

#[derive(Debug, Clone)]
pub struct VideoJobResult {
    pub id: String,
    pub route: String,
    pub status: String,
    pub progress: Option<f32>,
    pub created_at: Option<i64>,
    pub completed_at: Option<i64>,
    pub expires_at: Option<i64>,
    pub prompt: Option<String>,
    pub seconds: Option<String>,
    pub size: Option<String>,
    pub error_code: Option<String>,
    pub error_message: Option<String>,
    pub extra: Map<String, Value>,
}

#[derive(Debug, Clone)]
pub struct VideoListResult {
    pub jobs: Vec<VideoJobResult>,
    pub first_id: Option<String>,
    pub last_id: Option<String>,
    pub has_more: bool,
}

#[derive(Debug, Clone)]
pub struct VideoDeleteResult {
    pub id: String,
    pub deleted: bool,
    pub object: Option<String>,
    pub extra: Map<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct MediaUsage {
    pub input: Option<i64>,
    pub output: Option<i64>,
    pub cached: Option<i64>,
    pub audio_input: Option<i64>,
    pub audio_output: Option<i64>,
    pub image_input: Option<i64>,
    pub image_output: Option<i64>,
}

pub fn observe_media_usage(data: &str, op: MediaOperation) -> Option<MediaUsage> {
    let frame: Value = serde_json::from_str(data).ok()?;
    let usage = frame.get("usage")?.as_object()?;
    let input = usage
        .get("input_tokens")
        .or_else(|| usage.get("prompt_tokens"))
        .and_then(Value::as_i64);
    let output = usage
        .get("output_tokens")
        .or_else(|| usage.get("completion_tokens"))
        .and_then(Value::as_i64);
    let cached = usage
        .get("input_tokens_details")
        .or_else(|| usage.get("prompt_tokens_details"))
        .and_then(|d| d.get("cached_tokens"))
        .and_then(Value::as_i64);
    let mut out = MediaUsage {
        input,
        output,
        cached,
        ..MediaUsage::default()
    };
    match op {
        MediaOperation::Speech => out.audio_output = out.output,
        MediaOperation::Transcription => {
            out.audio_input = usage
                .get("input_tokens_details")
                .or_else(|| usage.get("input_token_details"))
                .and_then(|d| d.get("audio_tokens"))
                .and_then(Value::as_i64);
        }
        MediaOperation::ImageGeneration
        | MediaOperation::ImageEdit
        | MediaOperation::ImageVariation => {
            out.image_input = usage
                .get("input_tokens_details")
                .or_else(|| usage.get("input_token_details"))
                .and_then(|d| d.get("image_tokens"))
                .and_then(Value::as_i64);
            out.image_output = usage
                .get("output_tokens_details")
                .and_then(|d| d.get("image_tokens"))
                .and_then(Value::as_i64)
                .or(out.output);
        }
        _ => {}
    }
    Some(out)
}

pub fn is_media_terminal(event: &str) -> bool {
    event.ends_with(".completed")
        || matches!(
            event,
            "transcript.text.done" | "speech.audio.done" | "error" | "done"
        )
}

pub(crate) fn parse_json_object(body: &[u8], msg: &str) -> Result<Map<String, Value>, MediaError> {
    serde_json::from_slice::<Value>(body)
        .ok()
        .and_then(|v| v.as_object().cloned())
        .ok_or_else(|| MediaError::protocol(msg))
}

pub(crate) fn diff_map(obj: &Map<String, Value>, known: &[&str]) -> Map<String, Value> {
    obj.iter()
        .filter(|(k, _)| !known.contains(&k.as_str()))
        .map(|(k, v)| (k.clone(), v.clone()))
        .collect()
}
