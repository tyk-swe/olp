use olp_domain::{retained, vendors};
use olp_protocols::operations::registry;

use crate::config::{ConnectorConfig, generation_family};
use crate::hosting::default_endpoint;
use crate::kind::ConnectorKind;
use crate::profile::{BEDROCK_BATCH_PROFILE, Profile, VERTEX_BATCH_PROFILE};

impl ConnectorConfig {
    pub fn supports(&self, operation: &str, surface: &str, mode: &str) -> bool {
        if !self.retrieval_backend().is_empty() {
            return operation == "retrieval" && surface == "openai" && mode == "unary";
        }
        if operation == "retrieval"
            && matches!(
                self.kind,
                ConnectorKind::Bedrock | ConnectorKind::VertexAi | ConnectorKind::AzureAiSearch
            )
        {
            return false;
        }
        if operation == "agent_resource" {
            return self.profile_id == "gemini-agents"
                && retained::supports(self.kind.as_str(), operation, surface, mode);
        }
        if retained::is_operation(operation) {
            let blocked = matches!(
                self.profile_id.as_str(),
                "gemini-live"
                    | "gemini-interactions"
                    | VERTEX_BATCH_PROFILE
                    | BEDROCK_BATCH_PROFILE
                    | "mistral-fim"
                    | "xai-realtime"
                    | "vertex-realtime"
                    | "bedrock-realtime"
            );
            return !blocked && retained::supports(self.kind.as_str(), operation, surface, mode);
        }
        if operation == "batch" {
            return mode == "unary" && self.serves_batches(surface);
        }
        let Ok(profile) = self.profile() else {
            return false;
        };
        if !profile.serves_operation(operation) {
            return false;
        }
        if self.kind == ConnectorKind::Plugin {
            return supports(self.kind, &self.vendor_id, operation, surface, mode);
        }
        self.serves_through(&profile, operation, surface, mode)
    }

    fn serves_batches(&self, surface: &str) -> bool {
        match surface {
            "native" => {
                (self.kind == ConnectorKind::VertexAi && self.profile_id == VERTEX_BATCH_PROFILE)
                    || (self.kind == ConnectorKind::Bedrock
                        && self.profile_id == BEDROCK_BATCH_PROFILE)
            }
            "openai" => match self.kind {
                ConnectorKind::AzureOpenAi => true,
                ConnectorKind::OpenAi => {
                    let ep = self.endpoint.trim_end_matches('/');
                    ep.is_empty() || ep == default_endpoint(ConnectorKind::OpenAi, "", "")
                }
                ConnectorKind::OpenAiCompatible => {
                    vendors::batch_api_for(&self.vendor_id).is_some()
                }
                ConnectorKind::Gemini => self.profile_id == "gemini-generation",
                _ => false,
            },
            "anthropic" => {
                self.kind == ConnectorKind::Anthropic && self.profile_id == "anthropic-messages"
            }
            "gemini" => {
                self.kind == ConnectorKind::Gemini && self.profile_id == "gemini-generation"
            }
            _ => false,
        }
    }

    fn serves_through(
        &self,
        profile: &Profile,
        operation: &str,
        surface: &str,
        mode: &str,
    ) -> bool {
        if operation == "generation"
            && let Some(family) = generation_family(&profile.operation_dialect("generation"))
            && family.surface() == "native"
        {
            return surface == "native"
                && matches!(mode, "unary" | "streaming")
                && vendors::serves(&self.vendor_id, operation);
        }
        match profile.dialect.as_str() {
            "gemini-interactions" => {
                return operation == "generation"
                    && surface == "gemini"
                    && matches!(mode, "unary" | "streaming");
            }
            "gemini-live" => {
                return operation == "realtime" && surface == "gemini" && mode == "realtime";
            }
            "xai-realtime" | "vertex-realtime" | "bedrock-realtime" => {
                return operation == "realtime" && surface == "native" && mode == "realtime";
            }
            _ => {}
        }
        if let Some(codec) = registry::lookup(&profile.operation_dialect(operation))
            && codec.operation.id == operation
        {
            let dedicated = registry::lookup(&profile.dialect).is_some();
            if registry::catalog().supports_target(&codec.identity, surface, mode) {
                return dedicated || vendors::serves(&self.vendor_id, operation);
            }
            if dedicated {
                return false;
            }
        }
        supports(self.kind, &self.vendor_id, operation, surface, mode)
    }
}

pub fn supports(
    kind: ConnectorKind,
    vendor: &str,
    operation: &str,
    surface: &str,
    mode: &str,
) -> bool {
    if retained::is_operation(operation) {
        let ok_agent = operation != "agent_resource"
            || vendor == vendors::default_for(ConnectorKind::Gemini.as_str());
        return ok_agent && retained::supports(kind.as_str(), operation, surface, mode);
    }
    if !matches!(
        surface,
        "openai" | "anthropic" | "gemini" | "bedrock" | "native"
    ) {
        return false;
    }
    let generates = operation == "generation" && matches!(mode, "unary" | "streaming");
    if surface == "native" {
        let native_cloud = matches!(kind, ConnectorKind::VertexAi | ConnectorKind::Bedrock)
            && vendors::default_for(kind.as_str()) == vendor;
        match operation {
            "batch" => return mode == "unary" && native_cloud,
            "realtime" => {
                let native_host =
                    (kind == ConnectorKind::OpenAiCompatible && vendor == "xai") || native_cloud;
                return mode == "realtime" && native_host && vendors::serves(vendor, operation);
            }
            "generation" => {
                let native_gen = kind == ConnectorKind::Plugin
                    || (kind == ConnectorKind::OpenAiCompatible
                        && (vendors::speaks(vendor, "mistral-fim")
                            || vendors::speaks(vendor, "cohere-chat-v2")));
                return generates && native_gen;
            }
            _ => {}
        }
    }
    if !matches!(
        mode,
        "unary" | "streaming" | "async" | "realtime" | "webrtc"
    ) {
        return false;
    }
    match kind {
        ConnectorKind::Plugin => return generates && surface != "bedrock",
        ConnectorKind::SageMaker => {
            return generates && surface == "openai" && vendors::serves(vendor, operation);
        }
        ConnectorKind::Watsonx => {
            return generates && surface != "bedrock" && vendors::serves(vendor, operation);
        }
        _ => {}
    }
    if !kind.is_reviewed()
        || (surface == "bedrock" && kind != ConnectorKind::Bedrock)
        || !vendors::serves(vendor, operation)
    {
        return false;
    }
    if vendors::media_wire(vendor, operation).is_some() {
        let creates = operation == "video_create" && mode == "async";
        return vendors::kind(vendor) == Some(kind.as_str())
            && surface == "openai"
            && (mode == "unary" || creates);
    }
    supports_operation_offer(kind, vendor, operation, surface, mode)
}

fn supports_operation_offer(
    kind: ConnectorKind,
    vendor: &str,
    operation: &str,
    surface: &str,
    mode: &str,
) -> bool {
    let openai_kind = matches!(
        kind,
        ConnectorKind::OpenAi | ConnectorKind::AzureOpenAi | ConnectorKind::OpenAiCompatible
    );
    match operation {
        "generation" => matches!(mode, "unary" | "streaming"),
        "token_count" => mode == "unary",
        "bedrock_invoke" => {
            surface == "bedrock"
                && matches!(mode, "unary" | "streaming")
                && kind == ConnectorKind::Bedrock
        }
        "embeddings" => {
            surface == "openai"
                && mode == "unary"
                && (openai_kind
                    || matches!(
                        kind,
                        ConnectorKind::Gemini | ConnectorKind::VertexAi | ConnectorKind::Bedrock
                    ))
        }
        "rerank" => {
            surface == "openai"
                && mode == "unary"
                && matches!(
                    kind,
                    ConnectorKind::OpenAiCompatible | ConnectorKind::Bedrock
                )
                && vendors::kind(vendor) == Some(kind.as_str())
        }
        "ocr" | "search" => {
            surface == "openai" && mode == "unary" && vendors::kind(vendor) == Some(kind.as_str())
        }
        "moderation" | "image_variation" | "translation" | "video_list" | "video_get"
        | "video_content" | "video_delete" => surface == "openai" && mode == "unary" && openai_kind,
        "image_generation" => {
            surface == "openai"
                && ((matches!(mode, "unary" | "streaming") && openai_kind)
                    || (mode == "unary"
                        && matches!(kind, ConnectorKind::VertexAi | ConnectorKind::Bedrock)))
        }
        "image_edit" | "speech" | "transcription" => {
            surface == "openai" && matches!(mode, "unary" | "streaming") && openai_kind
        }
        "video_create" => surface == "openai" && mode == "async" && openai_kind,
        "realtime" => {
            surface == "openai"
                && ((mode == "webrtc" && kind == ConnectorKind::OpenAi)
                    || (mode == "realtime"
                        && matches!(kind, ConnectorKind::OpenAi | ConnectorKind::AzureOpenAi)))
        }
        "batch" => {
            mode == "unary"
                && match surface {
                    "anthropic" => kind == ConnectorKind::Anthropic,
                    "gemini" => kind == ConnectorKind::Gemini,
                    "openai" => {
                        matches!(kind, ConnectorKind::OpenAi | ConnectorKind::AzureOpenAi)
                            || (kind == ConnectorKind::Gemini
                                && vendor == vendors::default_for(ConnectorKind::Gemini.as_str()))
                            || (kind == ConnectorKind::OpenAiCompatible
                                && vendors::batch_api_for(vendor).is_some())
                    }
                    _ => false,
                }
        }
        _ => false,
    }
}
