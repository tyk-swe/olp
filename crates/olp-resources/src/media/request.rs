use std::collections::{BTreeMap, BTreeSet};

use olp_domain::media::MediaOperation;
use olp_domain::oif::OifDocument;
use olp_platform::staging::Handle;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::media::spool::{FormField, StagedPart};
use crate::media::supports_streaming;

const UNPARAMETERIZED: &[&str] = &["model", "stream", "stream_format", "image", "file"];

#[derive(Debug, Clone, Deserialize, Serialize)]
pub struct ImageGeneration {
    pub prompt: String,
    #[serde(rename = "n", default)]
    pub count: Option<i64>,
    #[serde(default)]
    pub size: Option<String>,
    #[serde(default)]
    pub stream: bool,
    #[serde(default)]
    pub quality: Option<String>,
    #[serde(rename = "response_format", default)]
    pub format: Option<String>,
    #[serde(default)]
    pub style: Option<String>,
    #[serde(default)]
    pub user: Option<String>,
    #[serde(default)]
    pub background: Option<String>,
    #[serde(default)]
    pub moderation: Option<String>,
    #[serde(default)]
    pub output_compression: Option<i64>,
    #[serde(default)]
    pub output_format: Option<String>,
    #[serde(default)]
    pub partial_images: Option<i64>,
}

#[derive(Debug, Clone)]
pub struct ImageEdit {
    pub images: Vec<StagedPart>,
    pub mask: Option<StagedPart>,
    pub prompt: String,
    pub count: Option<i64>,
    pub size: Option<String>,
    pub stream: bool,
    pub quality: Option<String>,
    pub format: Option<String>,
    pub user: Option<String>,
    pub background: Option<String>,
    pub input_fidelity: Option<String>,
    pub output_compression: Option<i64>,
    pub output_format: Option<String>,
    pub partial_images: Option<i64>,
}

#[derive(Debug, Clone)]
pub struct ImageVariation {
    pub image: StagedPart,
    pub count: Option<i64>,
    pub size: Option<String>,
    pub format: Option<String>,
    pub user: Option<String>,
}

#[derive(Debug, Clone, Deserialize, Serialize)]
pub struct Speech {
    pub input: String,
    pub voice: String,
    #[serde(rename = "response_format", default)]
    pub format: Option<String>,
    #[serde(default)]
    pub instructions: Option<String>,
    #[serde(default)]
    pub speed: Option<f64>,
    #[serde(default)]
    pub stream_format: Option<String>,
}

#[derive(Debug, Clone)]
pub struct Transcription {
    pub file: StagedPart,
    pub format: Option<String>,
    pub language: Option<String>,
    pub prompt: Option<String>,
    pub temperature: Option<f64>,
    pub include: Vec<String>,
    pub timestamp_granularities: Vec<String>,
    pub chunking_strategy: String,
    pub known_speaker_names: Vec<String>,
    pub known_speaker_references: Vec<String>,
    pub stream: bool,
}

#[derive(Debug, Clone)]
pub struct Translation {
    pub file: StagedPart,
    pub format: Option<String>,
    pub prompt: Option<String>,
    pub temperature: Option<f64>,
}

#[derive(Debug, Clone)]
pub struct VideoCreate {
    pub prompt: String,
    pub seconds: Option<String>,
    pub size: Option<String>,
    pub input_ref: Option<StagedPart>,
}

impl VideoCreate {
    pub fn duration(&self) -> &str {
        self.seconds.as_deref().unwrap_or("4")
    }
}

#[derive(Debug, Clone)]
pub enum MediaParams {
    ImageGeneration(ImageGeneration),
    ImageEdit(ImageEdit),
    ImageVariation(ImageVariation),
    Speech(Speech),
    Transcription(Transcription),
    Translation(Translation),
    VideoCreate(VideoCreate),
}

impl MediaParams {
    pub const fn operation(&self) -> MediaOperation {
        match self {
            Self::ImageGeneration(_) => MediaOperation::ImageGeneration,
            Self::ImageEdit(_) => MediaOperation::ImageEdit,
            Self::ImageVariation(_) => MediaOperation::ImageVariation,
            Self::Speech(_) => MediaOperation::Speech,
            Self::Transcription(_) => MediaOperation::Transcription,
            Self::Translation(_) => MediaOperation::Translation,
            Self::VideoCreate(_) => MediaOperation::VideoCreate,
        }
    }

    pub fn streaming(&self) -> bool {
        match self {
            Self::ImageGeneration(p) => p.stream,
            Self::ImageEdit(p) => p.stream,
            Self::Speech(p) => p.stream_format.as_deref() == Some("sse"),
            Self::Transcription(p) => p.stream,
            Self::ImageVariation(_) | Self::Translation(_) | Self::VideoCreate(_) => false,
        }
    }

    pub fn uploads(&self) -> Vec<StagedPart> {
        match self {
            Self::ImageEdit(p) => {
                let mut out = p.images.clone();
                if let Some(ref mask) = p.mask {
                    out.push(mask.clone());
                }
                out
            }
            Self::ImageVariation(p) => vec![p.image.clone()],
            Self::Transcription(p) => vec![p.file.clone()],
            Self::Translation(p) => vec![p.file.clone()],
            Self::VideoCreate(p) => p.input_ref.iter().cloned().collect(),
            Self::ImageGeneration(_) | Self::Speech(_) => Vec::new(),
        }
    }
}

#[derive(Debug, Clone)]
pub enum MediaSource {
    Json(OifDocument),
    Form {
        parts: Vec<FormField>,
        normalized: bool,
    },
}

#[derive(Debug, Clone)]
pub struct MediaRequest {
    pub route: String,
    pub params: MediaParams,
    pub json_extra: BTreeMap<String, Value>,
    pub form_extra: BTreeMap<String, String>,
    pub source: MediaSource,
}

impl MediaRequest {
    pub const fn operation(&self) -> MediaOperation {
        self.params.operation()
    }

    pub fn stream(&self) -> bool {
        self.params.streaming()
    }

    pub fn has_extra(&self) -> bool {
        !self.json_extra.is_empty() || !self.form_extra.is_empty()
    }

    pub fn mode(&self) -> &'static str {
        if self.operation() == MediaOperation::VideoCreate {
            "async"
        } else if supports_streaming(self.operation()) && self.stream() {
            "streaming"
        } else {
            "unary"
        }
    }

    pub fn upload_handles(&self) -> Vec<Handle> {
        self.params
            .uploads()
            .into_iter()
            .map(|p| p.handle)
            .collect()
    }

    pub fn seed_media_units(&self) -> Option<String> {
        if !self.stream() {
            return None;
        }
        match &self.params {
            MediaParams::ImageGeneration(p) => Some(p.count.unwrap_or(1).to_string()),
            MediaParams::ImageEdit(p) => Some(p.count.unwrap_or(1).to_string()),
            _ => None,
        }
    }

    pub fn transcript_format(&self) -> &str {
        match &self.params {
            MediaParams::Transcription(p) => p.format.as_deref().unwrap_or("json"),
            MediaParams::Translation(p) => p.format.as_deref().unwrap_or("json"),
            _ => "json",
        }
    }

    pub fn video_seconds(&self) -> Option<&str> {
        match &self.params {
            MediaParams::VideoCreate(p) => Some(p.duration()),
            _ => None,
        }
    }

    pub fn parameter_names(&self) -> Vec<String> {
        let mut names = BTreeSet::new();
        let mut add = |raw: &str| {
            let trimmed = raw.strip_suffix("[]").unwrap_or(raw);
            let base = trimmed.split('[').next().unwrap_or(trimmed);
            if !base.is_empty() && !UNPARAMETERIZED.contains(&base) && !base.starts_with("__olp_") {
                names.insert(base.to_owned());
            }
        };
        match &self.source {
            MediaSource::Json(doc) => {
                for (name, raw) in doc.fields() {
                    if raw.get().trim() != "null" {
                        add(&name);
                    }
                }
            }
            MediaSource::Form { parts, .. } => {
                for field in parts {
                    add(&field.name);
                }
            }
        }
        names.into_iter().collect()
    }
}
