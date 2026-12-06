use olp_domain::oif::{Change, Document, Kind, Limits, Origin, apply, parse_json};
use olp_protocols::operations::OperationError;
use olp_protocols::operations::value::error;

use crate::config::ConnectorConfig;
use crate::kind::ConnectorKind;

pub const XAI_REALTIME: &str = "xai-realtime";
pub const VERTEX_REALTIME: &str = "vertex-realtime";
pub const BEDROCK_REALTIME: &str = "bedrock-realtime";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DuplexTransport {
    WebSocket,
    BedrockBidi,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct DuplexProfile {
    pub dialect: &'static str,
    pub profile_id: &'static str,
    pub kind: ConnectorKind,
    pub hosting: &'static str,
    pub transcription_only: bool,
    pub transport: DuplexTransport,
}

pub const DUPLEX_PROFILES: &[DuplexProfile] = &[
    DuplexProfile {
        dialect: XAI_REALTIME,
        profile_id: "xai-realtime",
        kind: ConnectorKind::OpenAiCompatible,
        hosting: "xai-realtime",
        transcription_only: false,
        transport: DuplexTransport::WebSocket,
    },
    DuplexProfile {
        dialect: VERTEX_REALTIME,
        profile_id: "vertex-realtime",
        kind: ConnectorKind::VertexAi,
        hosting: "vertex-live",
        transcription_only: false,
        transport: DuplexTransport::WebSocket,
    },
    DuplexProfile {
        dialect: BEDROCK_REALTIME,
        profile_id: "bedrock-realtime",
        kind: ConnectorKind::Bedrock,
        hosting: "bedrock-nova-sonic",
        transcription_only: false,
        transport: DuplexTransport::BedrockBidi,
    },
];

pub fn lookup_duplex(dialect: &str) -> Option<DuplexProfile> {
    DUPLEX_PROFILES
        .iter()
        .copied()
        .find(|p| p.dialect == dialect)
}

pub fn is_duplex_profile(profile_id: &str) -> bool {
    DUPLEX_PROFILES.iter().any(|p| p.profile_id == profile_id)
}

#[derive(Debug, Clone)]
pub struct DuplexConfig {
    pub provider: ConnectorConfig,
    pub model: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DuplexSetup {
    pub model: String,
    pub transcription_only: bool,
}

pub struct DuplexTemplate {
    profile: DuplexProfile,
    model: String,
}

impl DuplexTemplate {
    pub fn compile(config: &DuplexConfig) -> Result<Self, OperationError> {
        let profile = config.provider.validate_profile().map_err(|_| {
            error(
                "target_capability",
                "/profile",
                "explicit_profile",
                "Native duplex requires a registered versioned provider profile.",
            )
        })?;
        let Some(desc) = lookup_duplex(&profile.dialect) else {
            return Err(error(
                "target_capability",
                "/profile",
                "native_duplex_contract",
                "This provider profile has no native duplex contract.",
            ));
        };
        if desc.profile_id != profile.id
            || desc.kind != profile.kind
            || desc.hosting != profile.hosting
            || !profile.serves_operation("realtime")
            || !config.provider.supports("realtime", "native", "realtime")
        {
            return Err(error(
                "target_capability",
                "/profile",
                "native_duplex_contract",
                "This provider profile has no native duplex contract.",
            ));
        }
        if !config.provider.semantic_headers.is_empty()
            || !config.provider.query_settings.is_empty()
        {
            return Err(error(
                "target_capability",
                "/provider",
                "unchanged_duplex_handshake",
                "Native duplex has no qualified provider handshake overrides or implicit defaults.",
            ));
        }
        if config.provider.operation_defaults.contains_key("realtime") {
            return Err(error(
                "target_capability",
                "/operation_defaults/realtime",
                "native_duplex_defaults",
                "Realtime defaults cannot be applied to opaque duplex events.",
            ));
        }
        let upstream_model = config.provider.model(&config.model);
        if !config.provider.valid_model(&upstream_model) {
            return Err(error(
                "resource_affinity",
                "/model",
                "duplex_address",
                "This target cannot address its native duplex model.",
            ));
        }
        Ok(Self {
            profile: desc,
            model: upstream_model,
        })
    }

    pub const fn dialect(&self) -> &'static str {
        self.profile.dialect
    }

    pub fn model(&self) -> &str {
        &self.model
    }

    pub const fn transport(&self) -> DuplexTransport {
        self.profile.transport
    }

    pub const fn setup_ack(&self) -> bool {
        matches!(self.profile.dialect.as_bytes(), b"vertex-realtime")
    }

    pub fn inspect_setup(
        &self,
        frame: &[u8],
        max_bytes: usize,
    ) -> Result<DuplexSetup, OperationError> {
        let doc = parse_frame_object(frame, max_bytes)?;
        match self.profile.dialect {
            VERTEX_REALTIME => {
                let Some(setup) = doc.root().lookup("setup") else {
                    return Err(error(
                        "invalid_duplex_setup",
                        "/setup",
                        "vertex_setup",
                        "Vertex Live requires a setup frame first.",
                    ));
                };
                let model = setup
                    .lookup("model")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                Ok(DuplexSetup {
                    model,
                    transcription_only: false,
                })
            }
            XAI_REALTIME | BEDROCK_REALTIME => {
                let model = doc
                    .root()
                    .lookup("model")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                Ok(DuplexSetup {
                    model,
                    transcription_only: false,
                })
            }
            _ => Err(error(
                "target_capability",
                "/profile",
                "native_duplex_contract",
                "This duplex profile has no setup inspector.",
            )),
        }
    }

    pub fn admit_setup(&self, setup: &DuplexSetup) -> Result<(), OperationError> {
        if setup.transcription_only && !self.profile.transcription_only {
            return Err(error(
                "transcription_unsupported",
                "/setup",
                "declared_transcription",
                "This duplex profile does not declare transcription-only sessions.",
            ));
        }
        Ok(())
    }

    pub fn bind_setup(&self, frame: &[u8], bound_model: &str) -> Result<Vec<u8>, OperationError> {
        if self.profile.dialect != VERTEX_REALTIME {
            return Ok(frame.to_vec());
        }
        let doc = parse_frame_object(frame, frame.len() + bound_model.len() + 2048)?;
        let encoded = serde_json::to_string(bound_model).map_err(|_| {
            error(
                "invalid_duplex_setup",
                "/setup/model",
                "model_bind",
                "invalid model",
            )
        })?;
        let patched = apply(
            &doc,
            &[Change::set(
                "/setup/model",
                encoded,
                Origin::IdentityBinding,
                "bound vertex duplex model",
            )],
        )?;
        Ok(patched.bytes().to_vec())
    }
}

fn parse_frame_object(frame: &[u8], max_bytes: usize) -> Result<Document, OperationError> {
    if max_bytes == 0 || frame.len() > max_bytes {
        return Err(error(
            "invalid_duplex_frame",
            "/frame",
            "bounded_frame",
            "The duplex frame exceeds its byte limit.",
        ));
    }
    let doc = parse_json(
        frame,
        Limits {
            max_bytes,
            ..Limits::default()
        },
    )
    .map_err(|_| {
        error(
            "invalid_duplex_frame",
            "/frame",
            "json_object_frame",
            "Native duplex frames must be bounded JSON objects.",
        )
    })?;
    if doc.root().kind() != Kind::Object {
        return Err(error(
            "invalid_duplex_frame",
            "/frame",
            "json_object_frame",
            "Native duplex frames must be bounded JSON objects.",
        ));
    }
    Ok(doc)
}
