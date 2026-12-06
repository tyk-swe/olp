use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum MediaOperation {
    ImageGeneration,
    ImageEdit,
    ImageVariation,
    Speech,
    Transcription,
    Translation,
    VideoCreate,
    VideoList,
    VideoGet,
    VideoContent,
    VideoDelete,
}

impl MediaOperation {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::ImageGeneration => "image_generation",
            Self::ImageEdit => "image_edit",
            Self::ImageVariation => "image_variation",
            Self::Speech => "speech",
            Self::Transcription => "transcription",
            Self::Translation => "translation",
            Self::VideoCreate => "video_create",
            Self::VideoList => "video_list",
            Self::VideoGet => "video_get",
            Self::VideoContent => "video_content",
            Self::VideoDelete => "video_delete",
        }
    }

    pub const fn is_video(self) -> bool {
        matches!(
            self,
            Self::VideoCreate
                | Self::VideoList
                | Self::VideoGet
                | Self::VideoContent
                | Self::VideoDelete
        )
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum MediaVariant {
    Video,
    Thumbnail,
    Spritesheet,
}

impl MediaVariant {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Video => "video",
            Self::Thumbnail => "thumbnail",
            Self::Spritesheet => "spritesheet",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum MediaJobStatus {
    Queued,
    InProgress,
    Completed,
    Failed,
    Deleted,
}

impl MediaJobStatus {
    pub const fn is_terminal(self) -> bool {
        matches!(self, Self::Completed | Self::Failed | Self::Deleted)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct BlobReference {
    pub digest: String,
    pub size_bytes: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub content_type: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct MediaPart {
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub blob: Option<BlobReference>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub filename: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub content_type: String,
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::vendors;

    #[test]
    fn media_operations_align_with_vendor_media_list() {
        assert!(vendors::is_media_operation(
            MediaOperation::VideoCreate.as_str()
        ));
        assert!(MediaOperation::VideoDelete.is_video());
        assert!(!MediaOperation::Speech.is_video());
        assert!(MediaJobStatus::Completed.is_terminal());
        assert!(!MediaJobStatus::InProgress.is_terminal());
    }
}
