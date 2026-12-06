use std::fmt;
use std::str::FromStr;

use olp_domain::oif::{Descriptor, Execution, Identity};
use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const OPERATION_GENERATION: &str = "generation";

pub const TRANSLATION_RESPONSE_FORMATS: [&str; 5] = ["json", "text", "srt", "vtt", "verbose_json"];

pub fn valid_translation_response_format(format: &str) -> bool {
    TRANSLATION_RESPONSE_FORMATS.contains(&format)
}

pub fn valid_transcription_response_format(format: &str) -> bool {
    format == "diarized_json" || valid_translation_response_format(format)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum WireFormat {
    Chat,
    Completions,
    Decisions,
    GeminiDecisions,
    #[serde(rename = "systemone")]
    SystemOne,
    Responses,
    InputTokens,
    Embeddings,
    Moderation,
    Anthropic,
    AnthropicCount,
    Gemini,
    GeminiStream,
    GeminiCount,
    GeminiInteractions,
    GeminiLive,
    GeminiEmbeddings,
    GeminiEmbeddingsBatch,
    VertexEmbeddings,
    BedrockEmbeddings,
    Rerank,
    Ocr,
    #[serde(rename = "documentai_process")]
    DocumentAiProcess,
    Search,
    BedrockRerank,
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
    File,
    Batch,
    AnthropicFile,
    AnthropicBatch,
    GeminiFile,
    GeminiBatch,
    CloudBatch,
    Realtime,
    NativeDuplex,
    Bedrock,
    BedrockInvoke,
    BedrockCount,
    #[serde(rename = "mistral_fim")]
    MistralFim,
    CohereChat,
    Passthrough,
}

impl WireFormat {
    pub const ALL: &'static [Self] = &[
        Self::Chat,
        Self::Completions,
        Self::Decisions,
        Self::GeminiDecisions,
        Self::SystemOne,
        Self::Responses,
        Self::InputTokens,
        Self::Embeddings,
        Self::Moderation,
        Self::Anthropic,
        Self::AnthropicCount,
        Self::Gemini,
        Self::GeminiStream,
        Self::GeminiCount,
        Self::GeminiInteractions,
        Self::GeminiLive,
        Self::GeminiEmbeddings,
        Self::GeminiEmbeddingsBatch,
        Self::VertexEmbeddings,
        Self::BedrockEmbeddings,
        Self::Rerank,
        Self::Ocr,
        Self::DocumentAiProcess,
        Self::Search,
        Self::BedrockRerank,
        Self::ImageGeneration,
        Self::ImageEdit,
        Self::ImageVariation,
        Self::Speech,
        Self::Transcription,
        Self::Translation,
        Self::VideoCreate,
        Self::VideoList,
        Self::VideoGet,
        Self::VideoContent,
        Self::VideoDelete,
        Self::File,
        Self::Batch,
        Self::AnthropicFile,
        Self::AnthropicBatch,
        Self::GeminiFile,
        Self::GeminiBatch,
        Self::CloudBatch,
        Self::Realtime,
        Self::NativeDuplex,
        Self::Bedrock,
        Self::BedrockInvoke,
        Self::BedrockCount,
        Self::MistralFim,
        Self::CohereChat,
        Self::Passthrough,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Chat => "chat",
            Self::Completions => "completions",
            Self::Decisions => "decisions",
            Self::GeminiDecisions => "gemini_decisions",
            Self::SystemOne => "systemone",
            Self::Responses => "responses",
            Self::InputTokens => "input_tokens",
            Self::Embeddings => "embeddings",
            Self::Moderation => "moderation",
            Self::Anthropic => "anthropic",
            Self::AnthropicCount => "anthropic_count",
            Self::Gemini => "gemini",
            Self::GeminiStream => "gemini_stream",
            Self::GeminiCount => "gemini_count",
            Self::GeminiInteractions => "gemini_interactions",
            Self::GeminiLive => "gemini_live",
            Self::GeminiEmbeddings => "gemini_embeddings",
            Self::GeminiEmbeddingsBatch => "gemini_embeddings_batch",
            Self::VertexEmbeddings => "vertex_embeddings",
            Self::BedrockEmbeddings => "bedrock_embeddings",
            Self::Rerank => "rerank",
            Self::Ocr => "ocr",
            Self::DocumentAiProcess => "documentai_process",
            Self::Search => "search",
            Self::BedrockRerank => "bedrock_rerank",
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
            Self::File => "file",
            Self::Batch => "batch",
            Self::AnthropicFile => "anthropic_file",
            Self::AnthropicBatch => "anthropic_batch",
            Self::GeminiFile => "gemini_file",
            Self::GeminiBatch => "gemini_batch",
            Self::CloudBatch => "cloud_batch",
            Self::Realtime => "realtime",
            Self::NativeDuplex => "native_duplex",
            Self::Bedrock => "bedrock",
            Self::BedrockInvoke => "bedrock_invoke",
            Self::BedrockCount => "bedrock_count",
            Self::MistralFim => "mistral_fim",
            Self::CohereChat => "cohere_chat",
            Self::Passthrough => "passthrough",
        }
    }

    pub const fn operation(self) -> &'static str {
        match self {
            Self::Decisions | Self::GeminiDecisions | Self::SystemOne => "decision",
            Self::InputTokens | Self::AnthropicCount | Self::GeminiCount | Self::BedrockCount => {
                "token_count"
            }
            Self::Embeddings
            | Self::GeminiEmbeddings
            | Self::GeminiEmbeddingsBatch
            | Self::VertexEmbeddings
            | Self::BedrockEmbeddings => "embeddings",
            Self::Moderation => "moderation",
            Self::Rerank | Self::BedrockRerank => "rerank",
            Self::Ocr | Self::DocumentAiProcess => "ocr",
            Self::File | Self::AnthropicFile | Self::GeminiFile => "file",
            Self::Batch | Self::AnthropicBatch | Self::GeminiBatch | Self::CloudBatch => "batch",
            Self::Realtime | Self::GeminiLive | Self::NativeDuplex => "realtime",
            Self::ImageGeneration
            | Self::ImageEdit
            | Self::ImageVariation
            | Self::Speech
            | Self::Transcription
            | Self::Translation
            | Self::VideoCreate
            | Self::VideoList
            | Self::VideoGet
            | Self::VideoContent
            | Self::VideoDelete
            | Self::BedrockInvoke
            | Self::Search
            | Self::Passthrough => self.as_str(),
            Self::Chat
            | Self::Completions
            | Self::Responses
            | Self::Anthropic
            | Self::Gemini
            | Self::GeminiStream
            | Self::GeminiInteractions
            | Self::Bedrock
            | Self::MistralFim
            | Self::CohereChat => OPERATION_GENERATION,
        }
    }

    pub const fn surface(self) -> &'static str {
        match self {
            Self::Anthropic | Self::AnthropicCount | Self::AnthropicFile | Self::AnthropicBatch => {
                "anthropic"
            }
            Self::Gemini
            | Self::GeminiStream
            | Self::GeminiCount
            | Self::GeminiInteractions
            | Self::GeminiLive
            | Self::GeminiDecisions
            | Self::GeminiFile
            | Self::GeminiBatch => "gemini",
            Self::Bedrock | Self::BedrockInvoke => "bedrock",
            Self::MistralFim
            | Self::CohereChat
            | Self::CloudBatch
            | Self::NativeDuplex
            | Self::Passthrough => "native",
            _ => "openai",
        }
    }

    pub const fn dialect(self) -> &'static str {
        match self {
            Self::Completions => "openai-completions",
            Self::Chat => "openai-chat",
            Self::Responses => "openai-responses",
            Self::InputTokens => "openai-input-tokens",
            Self::Anthropic => "anthropic-messages",
            Self::AnthropicCount => "anthropic-count-tokens",
            Self::Gemini | Self::GeminiStream => "gemini-generate-content",
            Self::GeminiCount => "gemini-count-tokens",
            Self::GeminiInteractions => "gemini-interactions",
            Self::GeminiDecisions => "gemini-decisions",
            Self::Embeddings => "openai-embeddings",
            Self::Moderation => "openai-moderation",
            Self::Rerank => "rerank",
            Self::BedrockRerank => "bedrock-rerank",
            Self::GeminiEmbeddings => "gemini-embeddings",
            Self::GeminiEmbeddingsBatch => "gemini-embeddings-batch",
            Self::VertexEmbeddings => "vertex-embeddings",
            Self::BedrockEmbeddings => "bedrock-embeddings",
            Self::Bedrock => "bedrock-converse",
            Self::BedrockCount => "bedrock-count-tokens",
            Self::MistralFim => "mistral-fim",
            Self::CohereChat => "cohere-chat-v2",
            _ => self.as_str(),
        }
    }

    pub const fn can_rewrite_guardrail_stream_text(self) -> bool {
        matches!(
            self,
            Self::Completions
                | Self::Chat
                | Self::Responses
                | Self::Gemini
                | Self::GeminiStream
                | Self::Anthropic
        )
    }

    pub const fn workflow_transcript_field(self) -> &'static str {
        if matches!(self, Self::Responses) {
            return "input";
        }
        if matches!(
            self,
            Self::Gemini
                | Self::GeminiStream
                | Self::GeminiCount
                | Self::GeminiInteractions
                | Self::GeminiLive
                | Self::GeminiDecisions
                | Self::GeminiFile
                | Self::GeminiBatch
        ) {
            return "contents";
        }
        "messages"
    }

    pub fn descriptor(self, stream: bool) -> Descriptor {
        Descriptor {
            operation: Identity::new(self.operation(), "1"),
            dialect: Identity::new(self.dialect(), "wire-v1"),
            profile: Identity::new("transformed", "1"),
            client: Identity::default(),
            execution: Execution {
                delivery: if stream { "incremental" } else { "unary" }.to_owned(),
                lifetime: "request".to_owned(),
                submission: "immediate".to_owned(),
                effects: vec!["inference".to_owned()],
            },
            resources: Vec::new(),
        }
    }

    pub fn detect_from_path(path: &str) -> Option<Self> {
        let trimmed = path.split('?').next().unwrap_or(path);
        match trimmed {
            "/v1/chat/completions" | "/chat/completions" => Some(Self::Chat),
            "/v1/completions" | "/completions" => Some(Self::Completions),
            "/v1/responses" | "/responses" => Some(Self::Responses),
            "/v1/responses/input_tokens" => Some(Self::InputTokens),
            "/v1/embeddings" | "/embeddings" => Some(Self::Embeddings),
            "/v1/moderations" => Some(Self::Moderation),
            "/v1/rerank" => Some(Self::Rerank),
            "/v1/ocr" => Some(Self::Ocr),
            "/v1/search" => Some(Self::Search),
            "/v1/decisions" => Some(Self::Decisions),
            "/v1/systemone" => Some(Self::SystemOne),
            "/v1/images/generations" => Some(Self::ImageGeneration),
            "/v1/images/edits" => Some(Self::ImageEdit),
            "/v1/images/variations" => Some(Self::ImageVariation),
            "/v1/audio/speech" => Some(Self::Speech),
            "/v1/audio/transcriptions" => Some(Self::Transcription),
            "/v1/audio/translations" => Some(Self::Translation),
            "/v1/realtime" => Some(Self::Realtime),
            "/anthropic/v1/messages" | "/v1/messages" => Some(Self::Anthropic),
            "/anthropic/v1/messages/count_tokens" | "/v1/messages/count_tokens" => {
                Some(Self::AnthropicCount)
            }
            _ => detect_prefixed_path(trimmed),
        }
    }
}

fn detect_prefixed_path(path: &str) -> Option<WireFormat> {
    if path.starts_with("/gemini/") {
        if path.ends_with(":streamGenerateContent") {
            return Some(WireFormat::GeminiStream);
        }
        if path.ends_with(":generateContent") {
            return Some(WireFormat::Gemini);
        }
        if path.ends_with(":countTokens") {
            return Some(WireFormat::GeminiCount);
        }
        if path.ends_with(":embedContent") {
            return Some(WireFormat::GeminiEmbeddings);
        }
        if path.ends_with(":batchEmbedContents") {
            return Some(WireFormat::GeminiEmbeddingsBatch);
        }
        if path.contains("/interactions") {
            return Some(WireFormat::GeminiInteractions);
        }
    }
    if path.starts_with("/bedrock/") {
        if path.ends_with("/converse") || path.ends_with("/converse-stream") {
            return Some(WireFormat::Bedrock);
        }
        if path.ends_with("/invoke") || path.ends_with("/invoke-with-response-stream") {
            return Some(WireFormat::BedrockInvoke);
        }
        if path.ends_with("/count-tokens") {
            return Some(WireFormat::BedrockCount);
        }
        if path.ends_with("/rerank") {
            return Some(WireFormat::BedrockRerank);
        }
    }
    if path.starts_with("/ws/") {
        return Some(WireFormat::GeminiLive);
    }
    if path.starts_with("/native/mistral-fim/") {
        return Some(WireFormat::MistralFim);
    }
    if path.starts_with("/native/cohere-chat/") {
        return Some(WireFormat::CohereChat);
    }
    if path.starts_with("/native/") && path.contains("/routes/") {
        return Some(WireFormat::Passthrough);
    }
    None
}

impl fmt::Display for WireFormat {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("unknown wire format: {0}")]
pub struct ParseFormatError(pub String);

impl FromStr for WireFormat {
    type Err = ParseFormatError;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        Self::ALL
            .iter()
            .copied()
            .find(|f| f.as_str() == s)
            .ok_or_else(|| ParseFormatError(s.to_owned()))
    }
}
