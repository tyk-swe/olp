mod attempt;
mod cursor;
pub mod lifecycle;
pub mod validate;
mod validate_usage;
pub mod wire;
mod wire_attempt;

pub use attempt::{
    Attempt, Baseline, CacheEvidence, ClientState, ExecutionReference, InteractionEvidence, LegVia,
    PromptReference, RouteLeg, Routing,
};

use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::guardrail::Evidence as GuardrailEvidence;
use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const WIRE_VERSION: u64 = 1;
pub const STREAM_SUFFIX: &str = "request-metadata";
pub const REPLAY_HORIZON_DAYS: i64 = 7;
pub const FUTURE_SKEW_MINUTES: i64 = 5;
pub const MAX_TOOL_CALLS: usize = 16;
pub const MAX_ATTEMPT_BUDGETS: usize = 3;

pub fn stream_name(prefix: &str) -> String {
    format!("{prefix}{STREAM_SUFFIX}")
}

#[derive(Debug, Error)]
pub enum EventError {
    #[error("unsupported request metadata version: {0}")]
    UnsupportedVersion(u64),
    #[error("invalid request metadata event: {0}")]
    Invalid(String),
    #[error("decode request metadata event: {0}")]
    Decode(String),
    #[error("encode request metadata event: {0}")]
    Encode(String),
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("invalid accounting event {event_id}: {reason}")]
pub struct InvalidAccountingEvent {
    pub event_id: String,
    pub reason: String,
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Origin {
    #[default]
    Caller,
    Shadow,
    Classifier,
    CacheEmbedding,
    Probe,
    Playground,
    BatchSettlement,
    RetainedSettlement,
}

impl Origin {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Caller => "caller",
            Self::Shadow => "shadow",
            Self::Classifier => "classifier",
            Self::CacheEmbedding => "cache_embedding",
            Self::Probe => "probe",
            Self::Playground => "playground",
            Self::BatchSettlement => "batch_settlement",
            Self::RetainedSettlement => "retained_settlement",
        }
    }

    pub const fn keyless(self) -> bool {
        matches!(self, Self::Shadow | Self::Probe | Self::Playground)
    }

    pub const fn derives_from_parent(self) -> bool {
        matches!(
            self,
            Self::Shadow
                | Self::Classifier
                | Self::CacheEmbedding
                | Self::BatchSettlement
                | Self::RetainedSettlement
        )
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "caller" => Some(Self::Caller),
            "shadow" => Some(Self::Shadow),
            "classifier" => Some(Self::Classifier),
            "cache_embedding" => Some(Self::CacheEmbedding),
            "probe" => Some(Self::Probe),
            "playground" => Some(Self::Playground),
            "batch_settlement" => Some(Self::BatchSettlement),
            "retained_settlement" => Some(Self::RetainedSettlement),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CacheLookupReason {
    NoStore,
    Refresh,
    MultipleChoices,
    #[serde(rename = "backend_unavailable")]
    Unavailable,
}

impl CacheLookupReason {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::NoStore => "no_store",
            Self::Refresh => "refresh",
            Self::MultipleChoices => "multiple_choices",
            Self::Unavailable => "backend_unavailable",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "no_store" => Some(Self::NoStore),
            "refresh" => Some(Self::Refresh),
            "multiple_choices" => Some(Self::MultipleChoices),
            "backend_unavailable" => Some(Self::Unavailable),
            _ => None,
        }
    }
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq, Hash)]
pub enum UsageEvidence {
    #[default]
    Unset,
    UnobservedComplete,
    UnobservedUncertain,
    ObservedIncomplete,
    ObservedIncompleteUncertain,
    ObservedComplete,
}

impl UsageEvidence {
    pub const fn from_flags(observed: bool, complete: bool, uncertain: bool) -> Self {
        match (observed, complete, uncertain) {
            (false, true, false) => Self::UnobservedComplete,
            (false, false, true) => Self::UnobservedUncertain,
            (true, false, false) => Self::ObservedIncomplete,
            (true, false, true) => Self::ObservedIncompleteUncertain,
            (true, true, false) => Self::ObservedComplete,
            _ => Self::Unset,
        }
    }

    pub const fn valid(self) -> bool {
        !matches!(self, Self::Unset)
    }

    pub const fn observed(self) -> bool {
        matches!(
            self,
            Self::ObservedIncomplete | Self::ObservedIncompleteUncertain | Self::ObservedComplete
        )
    }

    pub const fn complete(self) -> bool {
        matches!(self, Self::UnobservedComplete | Self::ObservedComplete)
    }

    pub const fn uncertain(self) -> bool {
        matches!(
            self,
            Self::UnobservedUncertain | Self::ObservedIncompleteUncertain
        )
    }

    pub const fn unsettled(self) -> Self {
        if self.observed() {
            Self::ObservedIncompleteUncertain
        } else {
            Self::UnobservedUncertain
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EstimateProvenance {
    Tokenizer,
    Calibrated,
    Heuristic,
}

impl EstimateProvenance {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Tokenizer => "tokenizer",
            Self::Calibrated => "calibrated",
            Self::Heuristic => "heuristic",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InputEstimate {
    #[serde(rename = "estimated_input_tokens")]
    pub tokens: i64,
    #[serde(rename = "estimate_provenance")]
    pub provenance: EstimateProvenance,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UsageQuantities {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub invocation_count: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub training_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub storage_byte_seconds: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_token_seconds: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub container_sessions: BTreeMap<String, i64>,
    pub input_tokens: Option<i64>,
    pub output_tokens: Option<i64>,
    pub cached_input_tokens: Option<i64>,
    pub cache_write_input_tokens: Option<i64>,
    pub cache_write_5m_input_tokens: Option<i64>,
    pub cache_write_1h_input_tokens: Option<i64>,
    pub audio_input_tokens: Option<i64>,
    pub cached_audio_input_tokens: Option<i64>,
    pub audio_output_tokens: Option<i64>,
    pub image_input_tokens: Option<i64>,
    pub cached_image_input_tokens: Option<i64>,
    pub image_output_tokens: Option<i64>,
    pub media_units: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub tool_calls: BTreeMap<String, i64>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub batch: bool,
}

impl UsageQuantities {
    pub const fn token_counts(&self) -> [Option<i64>; 12] {
        [
            self.input_tokens,
            self.output_tokens,
            self.cached_input_tokens,
            self.cache_write_input_tokens,
            self.cache_write_5m_input_tokens,
            self.cache_write_1h_input_tokens,
            self.audio_input_tokens,
            self.cached_audio_input_tokens,
            self.audio_output_tokens,
            self.image_input_tokens,
            self.cached_image_input_tokens,
            self.image_output_tokens,
        ]
    }

    pub fn has_token_counts(&self) -> bool {
        self.token_counts().iter().any(Option::is_some)
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct AttemptUsage {
    pub quantities: UsageQuantities,
    pub evidence: UsageEvidence,
    pub deferred: bool,
}

impl AttemptUsage {
    pub fn wire_with(&self, complete: bool) -> wire::WireUsage {
        wire::WireUsage::from_attempt(self, complete)
    }
}

impl Serialize for AttemptUsage {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.wire_with(self.evidence.complete())
            .serialize(serializer)
    }
}

impl<'de> Deserialize<'de> for AttemptUsage {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let wired = wire::WireUsage::deserialize(deserializer)?;
        Ok(wired.into_attempt_usage_lenient())
    }
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "Event mirrors Go usage.Event wire schema with independent accounting booleans"
)]
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Event {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub training_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub storage_byte_seconds: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_token_seconds: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub container_sessions: BTreeMap<String, i64>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub trace_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_lookup_reason: Option<CacheLookupReason>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cache_result: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub evaluator_guardrail_id: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub budget_boundary: String,
    pub version: u64,
    pub event_id: String,
    pub request_id: String,
    pub runtime_generation_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub end_user_digest: String,
    pub api_key_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub agent_principal_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub member_principal_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub delegation_pair_digest: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub attribution: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "is_caller_origin")]
    pub origin: Origin,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub parent_request_id: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub guardrail_decisions: Vec<GuardrailEvidence>,
    pub budget_group_id: Option<String>,
    pub provider_id: Option<String>,
    pub route_slug: String,
    pub upstream_model: Option<String>,
    pub operation: String,
    pub surface: String,
    pub request_started_at: DateTime<Utc>,
    pub request_completed_at: DateTime<Utc>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub http_outcome_pending: bool,
    pub observed_at: DateTime<Utc>,
    pub status_code: Option<i32>,
    pub error_class: Option<String>,
    pub committed: bool,
    pub latency_ms: i64,
    pub first_byte_ms: Option<i64>,
    pub input_tokens: Option<i64>,
    pub output_tokens: Option<i64>,
    pub cached_input_tokens: Option<i64>,
    pub cache_write_input_tokens: Option<i64>,
    pub cache_write_5m_input_tokens: Option<i64>,
    pub cache_write_1h_input_tokens: Option<i64>,
    pub audio_input_tokens: Option<i64>,
    pub cached_audio_input_tokens: Option<i64>,
    pub audio_output_tokens: Option<i64>,
    pub image_input_tokens: Option<i64>,
    pub cached_image_input_tokens: Option<i64>,
    pub image_output_tokens: Option<i64>,
    pub media_units: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub tool_calls: BTreeMap<String, i64>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub batch: bool,
    pub usage_complete: bool,
    pub unpriced: bool,
    pub payload_captured: bool,
    pub attempts: Vec<Attempt>,
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if requires &T predicate signature"
)]
fn is_caller_origin(origin: &Origin) -> bool {
    *origin == Origin::Caller
}

impl Event {
    pub fn token_quantities(&self) -> UsageQuantities {
        UsageQuantities {
            input_tokens: self.input_tokens,
            output_tokens: self.output_tokens,
            cached_input_tokens: self.cached_input_tokens,
            cache_write_input_tokens: self.cache_write_input_tokens,
            cache_write_5m_input_tokens: self.cache_write_5m_input_tokens,
            cache_write_1h_input_tokens: self.cache_write_1h_input_tokens,
            audio_input_tokens: self.audio_input_tokens,
            cached_audio_input_tokens: self.cached_audio_input_tokens,
            audio_output_tokens: self.audio_output_tokens,
            image_input_tokens: self.image_input_tokens,
            cached_image_input_tokens: self.cached_image_input_tokens,
            image_output_tokens: self.image_output_tokens,
            ..UsageQuantities::default()
        }
    }

    pub fn with_final_usage(&self, evidence: AttemptUsage) -> Self {
        let mut owned = self.clone();
        lifecycle::set_pending_usage(&mut owned, evidence);
        owned
    }
}

pub fn encode(event: &Event) -> Result<Vec<u8>, EventError> {
    let mut envelope = event.clone();
    envelope.version = WIRE_VERSION;
    serde_json::to_vec(&envelope).map_err(|err| EventError::Encode(err.to_string()))
}
