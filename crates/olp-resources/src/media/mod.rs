pub mod decode;
pub mod encode;
pub mod encode_native;
pub mod job_queries;
pub mod job_service;
pub mod job_store;
pub mod jobs;
pub mod request;
pub mod spool;
pub mod transform;
pub mod wire_audio;
pub mod wire_images;
pub mod wire_video;

use std::collections::BTreeMap;

use olp_domain::media::MediaOperation;
use serde::{Deserialize, Serialize};
use thiserror::Error;
use uuid::Uuid;

pub use decode::{
    decode_image_edit, decode_image_generation, decode_image_variation, decode_speech,
    decode_transcription, decode_translation, decode_video_create,
};
pub use jobs::{
    ClaimedJob, Fence, JobError, JobErrorKind, JobLifecycle, JobPage, JobPosition, JobQuery,
    JobRecord, JobScope, JobState, JobSummary, JobUpdate, MediaJobService, MediaJobStore,
    MediaJobTransport, POLL_GATE_SECONDS, POLL_INTERVAL_SECS, RETENTION_SECS, Reservation,
    can_transition_lifecycle, can_transition_state, job_retired, next_terminal,
    observe_video_result, refreshable, schedule_next,
};
pub use request::{
    ImageEdit, ImageGeneration, ImageVariation, MediaParams, MediaRequest, MediaSource, Speech,
    Transcription, Translation, VideoCreate,
};
pub use spool::{FormField, FormFieldValue, MediaSpool, StagedForm, StagedPart, write_multipart};
pub use transform::{
    AudioResult, CallBody, CallEndpoint, ImageArtifact, ImageResult, ImageUsage, JobCall,
    MediaUsage, ReplyKind, TranscriptionResult, TranscriptionSegment, UpstreamCall,
    VideoDeleteResult, VideoJobResult, VideoListResult, decode_bedrock_images,
    decode_image_response, decode_transcription_json, decode_vertex_images,
    decode_video_delete_response, decode_video_object, encode_image_response, encode_job,
    encode_request, encode_strict_video_object, encode_transcription_json,
    encode_video_delete_response, encode_video_list_response, encode_video_object,
    is_media_terminal, observe_media_usage, valid_strict_video_job_source,
};

pub const DEFAULT_IMAGE_UPLOAD_LIMIT: u64 = 50 * 1024 * 1024;
pub const DEFAULT_AUDIO_UPLOAD_LIMIT: u64 = 25 * 1024 * 1024;
pub const DEFAULT_VIDEO_REFERENCE_LIMIT: u64 = 20 * 1024 * 1024;
pub const DEFAULT_FILE_UPLOAD_LIMIT: u64 = 512 * 1024 * 1024;
pub const MAX_VIDEO_PROMPT_LENGTH: usize = 32_000;
pub const MAX_NATIVE_VIDEO_SOURCE_BYTES: usize = 1 << 20;

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{code}: {message}")]
pub struct MediaError {
    pub status: u16,
    pub code: String,
    pub message: String,
}

impl MediaError {
    pub fn fail(status: u16, code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            status,
            code: code.into(),
            message: message.into(),
        }
    }

    pub fn invalid(message: impl Into<String>) -> Self {
        Self::fail(400, "invalid_request", message)
    }

    pub fn protocol(message: impl Into<String>) -> Self {
        Self::fail(502, "provider_protocol_error", message)
    }

    pub fn too_large(maximum: u64) -> Self {
        Self::fail(
            413,
            "media_too_large",
            format!("The media upload exceeds the limit of {maximum} bytes."),
        )
    }

    pub fn unsupported_media_type(message: impl Into<String>) -> Self {
        Self::fail(415, "unsupported_media_type", message)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Order {
    #[default]
    Descending,
    Ascending,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ListQuery {
    pub after: Option<Uuid>,
    pub order: Order,
    pub limit: usize,
}

pub const fn supports_streaming(op: MediaOperation) -> bool {
    matches!(
        op,
        MediaOperation::ImageGeneration
            | MediaOperation::ImageEdit
            | MediaOperation::Speech
            | MediaOperation::Transcription
    )
}

pub const fn operation_upload_limit(op: MediaOperation) -> u64 {
    match op {
        MediaOperation::ImageEdit | MediaOperation::ImageVariation => DEFAULT_IMAGE_UPLOAD_LIMIT,
        MediaOperation::Transcription | MediaOperation::Translation => DEFAULT_AUDIO_UPLOAD_LIMIT,
        MediaOperation::VideoCreate => DEFAULT_VIDEO_REFERENCE_LIMIT,
        _ => DEFAULT_FILE_UPLOAD_LIMIT,
    }
}

pub fn validate_upload_size(size_bytes: u64, limit: u64) -> Result<(), MediaError> {
    if limit == 0 {
        return Err(MediaError::invalid("Media uploads require a size bound."));
    }
    if size_bytes > limit {
        return Err(MediaError::too_large(limit));
    }
    Ok(())
}

pub fn validate_upload_content_type(
    op: MediaOperation,
    content_type: &str,
) -> Result<(), MediaError> {
    let media_type = content_type
        .split(';')
        .next()
        .unwrap_or("")
        .trim()
        .to_ascii_lowercase();
    if media_type.is_empty() {
        return Ok(());
    }
    match op {
        MediaOperation::ImageEdit
        | MediaOperation::ImageVariation
        | MediaOperation::VideoCreate => {
            if !media_type.starts_with("image/") {
                return Err(MediaError::unsupported_media_type(
                    "The uploaded reference must be an image content type.",
                ));
            }
        }
        MediaOperation::Transcription | MediaOperation::Translation => {
            let allowed = media_type.starts_with("audio/")
                || media_type == "video/mp4"
                || media_type == "video/webm"
                || media_type == "application/octet-stream";
            if !allowed {
                return Err(MediaError::unsupported_media_type(
                    "The uploaded file must be an audio content type.",
                ));
            }
        }
        _ => {}
    }
    Ok(())
}

pub fn validate_video_list_query(
    query: &BTreeMap<String, Vec<String>>,
) -> Result<ListQuery, MediaError> {
    for (name, values) in query {
        if !matches!(name.as_str(), "after" | "limit" | "order") || values.len() != 1 {
            return Err(MediaError::invalid(
                "Video list contains unsupported query parameters.",
            ));
        }
    }
    let mut out = ListQuery {
        after: None,
        order: Order::Descending,
        limit: 20,
    };
    if let Some(values) = query.get("limit") {
        let limit: usize = values[0]
            .parse()
            .map_err(|_| MediaError::invalid("Video list limit must be between 1 and 100."))?;
        if !(1..=100).contains(&limit) {
            return Err(MediaError::invalid(
                "Video list limit must be between 1 and 100.",
            ));
        }
        out.limit = limit;
    }
    if let Some(values) = query.get("order") {
        match values[0].as_str() {
            "" | "desc" => out.order = Order::Descending,
            "asc" => out.order = Order::Ascending,
            _ => {
                return Err(MediaError::invalid("Video list order must be asc or desc."));
            }
        }
    }
    if let Some(values) = query.get("after")
        && !values[0].is_empty()
    {
        let cursor = Uuid::parse_str(&values[0])
            .map_err(|_| MediaError::invalid("The video cursor is invalid."))?;
        out.after = Some(cursor);
    }
    Ok(out)
}

pub fn validate_video_content_query(
    query: &BTreeMap<String, Vec<String>>,
) -> Result<String, MediaError> {
    for (name, values) in query {
        if name != "variant" || values.len() != 1 {
            return Err(MediaError::invalid(
                "Video content contains unsupported query parameters.",
            ));
        }
    }
    let variant = query
        .get("variant")
        .and_then(|v| v.first())
        .map_or("", String::as_str);
    match variant {
        "" | "video" | "thumbnail" | "spritesheet" => Ok(variant.to_owned()),
        _ => Err(MediaError::invalid(
            "The video content variant must be video, thumbnail, or spritesheet.",
        )),
    }
}

pub fn valid_upstream_job_id(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 1024
        && value.trim() == value
        && value.bytes().all(|b| b >= 0x20 && b != 0x7f)
}

pub fn video_job_path(job_id: &str, suffix: &str) -> Result<String, MediaError> {
    if job_id.is_empty()
        || job_id.len() > 256
        || !job_id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
    {
        return Err(MediaError::invalid("The upstream video job ID is invalid."));
    }
    if suffix.is_empty() {
        Ok(format!("videos/{job_id}"))
    } else {
        Ok(format!("videos/{job_id}/{suffix}"))
    }
}
