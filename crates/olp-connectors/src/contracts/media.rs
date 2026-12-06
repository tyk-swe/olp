use std::collections::BTreeMap;

use olp_domain::oif::{
    BlobReference, Descriptor, Disposition, Document, Execution, Identity, Obligations, Origin,
    Receipt, Request, ServingIdentity, pointer,
};
use olp_domain::vendors;
use olp_protocols::operations::OperationError;
use olp_protocols::operations::value::error;

use crate::config::ConnectorConfig;
use crate::profile::Profile;

pub(super) const MAX_DOCUMENT_BYTES: usize = 64 << 20;

const NATIVE_MEDIA_OPS: &[&str] = &[
    "image_generation",
    "image_edit",
    "image_variation",
    "speech",
    "transcription",
    "translation",
    "video_create",
    "video_get",
    "video_content",
    "video_delete",
];

const NATIVE_MEDIA_HOSTINGS: &[&str] = &[
    "direct-openai",
    "direct-compatible",
    "azure-v1",
    "azure-deployment",
];

#[derive(Debug, Clone)]
pub struct MediaConfig {
    pub provider: ConnectorConfig,
    pub provider_id: String,
    pub revision_id: String,
    pub model: String,
    pub operation: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MediaPart {
    pub name: String,
    pub text: Option<String>,
    pub blob: BlobReference,
    pub filename: String,
    pub content_type: String,
}

#[derive(Debug, Clone)]
pub struct MediaInput {
    pub route: String,
    pub mode: String,
    pub source: Option<Document>,
    pub json: Vec<u8>,
    pub parts: Vec<MediaPart>,
    pub caller_parts: Vec<MediaPart>,
}

#[derive(Debug, Clone)]
pub struct BoundMedia {
    pub descriptor: Descriptor,
    pub source: Option<Request>,
    pub effective: Option<Request>,
    pub receipt: Receipt,
    pub parts: Vec<MediaPart>,
}

pub struct MediaTemplate {
    pub(super) op: String,
    pub(super) model: String,
    pub(super) profile: Profile,
    pub(super) defaults: BTreeMap<String, serde_json::Value>,
    pub(super) origins: BTreeMap<String, Origin>,
    pub(super) serving: ServingIdentity,
}

impl MediaTemplate {
    pub fn compile(config: MediaConfig) -> Result<Self, OperationError> {
        let profile = config.provider.validate_profile().map_err(|_| {
            error(
                "target_capability",
                "/profile",
                "explicit_profile",
                "Strict media requires a registered versioned profile.",
            )
        })?;
        if !NATIVE_MEDIA_OPS.contains(&config.operation.as_str())
            || !profile.serves_operation(&config.operation)
            || !NATIVE_MEDIA_HOSTINGS.contains(&profile.hosting.as_str())
        {
            return Err(error(
                "target_capability",
                "/operation",
                "native_media_contract",
                "This media operation and hosting combination has no strict native contract.",
            ));
        }
        if vendors::media_wire(&config.provider.vendor_id, &config.operation).is_some() {
            return Err(error(
                "target_capability",
                "/operation",
                "native_media_contract",
                "This vendor's media API is translated; it serves transformed routes only.",
            ));
        }
        if config.operation.starts_with("video_")
            && !matches!(
                profile.hosting.as_str(),
                "direct-openai" | "direct-compatible"
            )
        {
            return Err(error(
                "target_capability",
                "/profile",
                "video_hosting",
                "This video hosting has no qualified native lifecycle contract.",
            ));
        }
        let upstream_model = config.provider.model(&config.model);
        if !config.provider.valid_model(&upstream_model) {
            return Err(error(
                "resource_affinity",
                "/model",
                "serving_binding",
                "The configured media model is invalid.",
            ));
        }
        let (defaults, provenance) = config
            .provider
            .defaults_for(&config.operation, &config.model)
            .map_err(|_| {
                error(
                    "target_capability",
                    "/defaults",
                    "native_defaults",
                    "The media defaults are invalid.",
                )
            })?;
        let mut origins = BTreeMap::new();
        for item in provenance {
            for name in defaults.keys() {
                if item.pointer == pointer("", name) {
                    let origin = if item.source.starts_with("binding_default") {
                        Origin::ModelDefault
                    } else {
                        Origin::ProviderDefault
                    };
                    origins.insert(name.clone(), origin);
                    break;
                }
            }
        }
        let serving = config.provider.serving_identity(
            &config.provider_id,
            &config.revision_id,
            &config.model,
        );
        Ok(Self {
            op: config.operation,
            model: upstream_model,
            profile,
            defaults,
            origins,
            serving,
        })
    }

    pub fn serving(&self) -> &ServingIdentity {
        &self.serving
    }

    pub fn descriptor(&self, mode: &str) -> Descriptor {
        let delivery = if mode == "streaming" {
            "incremental"
        } else {
            "unary"
        };
        let is_video = self.op.starts_with("video_");
        Descriptor {
            operation: Identity::new(&self.op, "1"),
            dialect: Identity::new(
                self.profile.operation_dialect(&self.op),
                &self.profile.revision,
            ),
            profile: Identity::new(&self.profile.id, &self.profile.revision),
            client: Identity::default(),
            execution: Execution {
                delivery: delivery.to_owned(),
                lifetime: if is_video { "durable" } else { "request" }.to_owned(),
                submission: if self.op == "video_create" {
                    "queued"
                } else {
                    "immediate"
                }
                .to_owned(),
                effects: if is_video {
                    vec!["inference".to_owned(), "resource_mutation".to_owned()]
                } else {
                    vec!["inference".to_owned()]
                },
            },
            resources: Vec::new(),
        }
    }

    pub fn bind(&self, input: &MediaInput) -> Result<BoundMedia, OperationError> {
        let d = self.descriptor(&input.mode);
        let valid_mode = matches!(input.mode.as_str(), "unary" | "streaming")
            || (self.op == "video_create" && input.mode == "async");
        if !valid_mode {
            return Err(error(
                "target_capability",
                "/mode",
                "media_delivery",
                "The media delivery mode has no native contract.",
            ));
        }
        if self.op == "video_create" && input.mode != "async" {
            return Err(error(
                "target_capability",
                "/mode",
                "video_submission",
                "Video creation requires an asynchronous durable job.",
            ));
        }
        if !input.json.is_empty() {
            let Some(source_doc) = &input.source else {
                return Err(error(
                    "target_capability",
                    "/request",
                    "native_media_source",
                    "The native JSON source is missing.",
                ));
            };
            if !input.parts.is_empty() || !matches!(self.op.as_str(), "image_generation" | "speech")
            {
                return Err(error(
                    "target_capability",
                    "/request",
                    "native_media_source",
                    "This operation requires multipart input.",
                ));
            }
            return self.bind_json(d, source_doc, input);
        }
        if input.source.is_some()
            || input.parts.is_empty()
            || matches!(self.op.as_str(), "image_generation" | "speech")
        {
            return Err(error(
                "target_capability",
                "/request",
                "native_media_source",
                "This media operation has no matching source representation.",
            ));
        }
        self.bind_multipart(d, input)
    }

    pub(super) fn build_receipt(&self, d: &Descriptor, dispositions: Vec<Disposition>) -> Receipt {
        let is_video = self.op.starts_with("video_");
        Receipt {
            class: if is_video {
                "qualified_translation"
            } else {
                "native_identity"
            }
            .to_owned(),
            operation: self.op.clone(),
            source_dialect: d.dialect.id.clone(),
            target_dialect: d.dialect.id.clone(),
            profile_id: self.profile.id.clone(),
            profile_revision: self.profile.revision.clone(),
            serving: self.serving.clone(),
            dispositions,
            evidence: vec![
                "media/native-openai/1".to_owned(),
                self.profile.documentation.clone(),
            ],
            obligations: Obligations {
                delivery: d.execution.delivery.clone(),
                lifetime: d.execution.lifetime.clone(),
                submission: d.execution.submission.clone(),
                continuation: "none".to_owned(),
                retry: "before_dispatch_or_definitive_rejection".to_owned(),
                effects: d.execution.effects.clone(),
                max_body_bytes: MAX_DOCUMENT_BYTES,
                max_event_bytes: 1 << 20,
                reject_ambiguous_failover: true,
                guard_results: true,
                ..Obligations::default()
            },
        }
    }
}
