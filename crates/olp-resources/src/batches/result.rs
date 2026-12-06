use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_platform::secrets::{AuthKey, DigestPurpose};
use olp_usage::{Attempt, AttemptUsage, Event, WIRE_VERSION, validate};
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::batches::{BatchError, BatchState, clamp_error_class};
use crate::util::{UUID_NAMESPACE_URL, sha256, uuid_v5};

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ResultKind {
    Succeeded,
    Errored,
    Cancelled,
    Expired,
    Aggregate,
    Gap,
}

impl ResultKind {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Succeeded => "succeeded",
            Self::Errored => "errored",
            Self::Cancelled => "cancelled",
            Self::Expired => "expired",
            Self::Aggregate => "aggregate",
            Self::Gap => "gap",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "succeeded" => Some(Self::Succeeded),
            "errored" => Some(Self::Errored),
            "cancelled" => Some(Self::Cancelled),
            "expired" => Some(Self::Expired),
            "aggregate" => Some(Self::Aggregate),
            "gap" => Some(Self::Gap),
            _ => None,
        }
    }

    pub const fn is_successful(self) -> bool {
        matches!(self, Self::Succeeded | Self::Aggregate)
    }

    pub const fn is_observed(self) -> bool {
        !matches!(self, Self::Gap)
    }
}

#[derive(Debug, Clone)]
pub struct BatchResult {
    pub custom_id: String,
    pub kind: ResultKind,
    pub status_code: Option<i32>,
    pub usage: AttemptUsage,
    pub error_class: String,
    pub evidence: Vec<u8>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ResultCounts(pub BTreeMap<ResultKind, i64>);

impl ResultCounts {
    pub fn observed(&self) -> i64 {
        self.0
            .iter()
            .filter(|(kind, _)| kind.is_observed())
            .map(|(_, &count)| count)
            .sum()
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CloseDecision {
    pub state: BatchState,
    pub gap: i64,
}

#[derive(Debug, Clone)]
pub struct PageResult {
    pub custom_id_digest: Vec<u8>,
    pub result: BatchResult,
}

#[derive(Debug, Clone)]
pub struct Closing {
    pub decision: CloseDecision,
    pub gap_digest: Vec<u8>,
    pub error_class: String,
}

pub fn compute_gap(expected: Option<i64>, counts: &ResultCounts) -> i64 {
    match expected {
        None => 1,
        Some(exp) => (exp - counts.observed()).max(1),
    }
}

pub fn close_decision(
    expected: Option<i64>,
    counts: &ResultCounts,
    conflict: bool,
    terminal: bool,
    now: DateTime<Utc>,
    close_after: DateTime<Utc>,
) -> CloseDecision {
    let expired = now >= close_after;
    if conflict && expired {
        return CloseDecision {
            state: BatchState::Uncertain,
            gap: compute_gap(expected, counts),
        };
    }
    if conflict {
        return CloseDecision {
            state: BatchState::Conflict,
            gap: 0,
        };
    }
    if let Some(exp) = expected
        && counts.observed() >= exp
        && (terminal || exp > 0)
    {
        return CloseDecision {
            state: BatchState::Settled,
            gap: 0,
        };
    }
    if terminal || expired {
        return CloseDecision {
            state: BatchState::Uncertain,
            gap: compute_gap(expected, counts),
        };
    }
    CloseDecision {
        state: BatchState::Active,
        gap: 0,
    }
}

pub fn custom_id_digest(auth: &AuthKey, custom_id: &str) -> [u8; 32] {
    auth.digest(DigestPurpose::BatchLine, custom_id)
}

pub fn evidence_digest(evidence: &[u8]) -> [u8; 32] {
    sha256(evidence)
}

pub fn build_result_event(
    template: &Event,
    resource_id: Uuid,
    custom_id_digest: &[u8],
    result: &BatchResult,
    now: DateTime<Utc>,
) -> Result<Event, BatchError> {
    if template.attempts.len() != 1 || resource_id.is_nil() || custom_id_digest.is_empty() {
        return Err(BatchError::Invalid(
            "batch result identity is incomplete".to_owned(),
        ));
    }
    let evidence = resolve_result_usage(&template.attempts[0], result)?;
    let status_code = result
        .status_code
        .or_else(|| result.kind.is_successful().then_some(200));
    let error_class = if result.kind.is_successful() {
        None
    } else if result.error_class.is_empty() {
        Some(clamp_error_class(&format!(
            "batch_{}",
            result.kind.as_str()
        )))
    } else {
        Some(clamp_error_class(&result.error_class))
    };

    let ns = uuid_v5(
        UUID_NAMESPACE_URL,
        b"https://github.com/tyk-swe/olp/batch-settlement/v1",
    );
    let mut name = Vec::with_capacity(16 + custom_id_digest.len() + result.kind.as_str().len());
    name.extend_from_slice(resource_id.as_bytes());
    name.extend_from_slice(custom_id_digest);
    name.extend_from_slice(result.kind.as_str().as_bytes());
    let event_id = uuid_v5(ns, &name).to_string();
    let mut attempt_name = name;
    attempt_name.extend_from_slice(b"attempt");
    let attempt_id = uuid_v5(ns, &attempt_name).to_string();

    let mut attempt = template.attempts[0].clone();
    attempt.id = attempt_id;
    attempt.started_at = now;
    attempt.completed_at = now;
    attempt.status_code = status_code;
    attempt.error_class.clone_from(&error_class);
    attempt.committed = true;
    attempt.latency_ms = 0;
    attempt.first_byte_ms = None;
    attempt.usage = Some(evidence.clone());

    let mut event = template.clone();
    event.event_id.clone_from(&event_id);
    event.request_id = event_id;
    event.version = WIRE_VERSION;
    event.request_started_at = now;
    event.request_completed_at = now;
    event.observed_at = now;
    event.status_code = status_code;
    event.error_class = error_class;
    event.committed = true;
    event.latency_ms = 0;
    event.first_byte_ms = None;
    event.attempts = vec![attempt];
    event.usage_complete = evidence.evidence.complete();
    event.input_tokens = evidence.quantities.input_tokens;
    event.output_tokens = evidence.quantities.output_tokens;
    event.cached_input_tokens = evidence.quantities.cached_input_tokens;
    event.cache_write_input_tokens = evidence.quantities.cache_write_input_tokens;
    event.cache_write_5m_input_tokens = evidence.quantities.cache_write_5m_input_tokens;
    event.cache_write_1h_input_tokens = evidence.quantities.cache_write_1h_input_tokens;
    event.audio_input_tokens = evidence.quantities.audio_input_tokens;
    event.cached_audio_input_tokens = evidence.quantities.cached_audio_input_tokens;
    event.audio_output_tokens = evidence.quantities.audio_output_tokens;
    event.image_input_tokens = evidence.quantities.image_input_tokens;
    event.cached_image_input_tokens = evidence.quantities.cached_image_input_tokens;
    event.image_output_tokens = evidence.quantities.image_output_tokens;
    event.media_units = evidence.quantities.media_units;
    event.tool_calls = evidence.quantities.tool_calls;
    event.batch = true;

    let _ = validate(&event).map_err(|e| BatchError::Usage(e.to_string()))?;
    Ok(event)
}

fn resolve_result_usage(
    attempt: &Attempt,
    result: &BatchResult,
) -> Result<AttemptUsage, BatchError> {
    let mut evidence = result.usage.clone();
    evidence.quantities.batch = true;
    if result.kind != ResultKind::Aggregate {
        return Ok(evidence);
    }
    let uncertain = aggregate_pricing_uncertain(attempt)?;
    if uncertain {
        evidence.evidence = evidence.evidence.unsettled();
    }
    Ok(evidence)
}

fn aggregate_pricing_uncertain(attempt: &Attempt) -> Result<bool, BatchError> {
    let Some(policy) = attempt.routing.as_ref().and_then(|r| r.policy.as_ref()) else {
        return Ok(true);
    };
    let val: serde_json::Value = serde_json::from_str(policy.get()).map_err(|_| {
        BatchError::Invalid("batch aggregate pricing provenance is malformed".to_owned())
    })?;
    let Some(obj) = val.as_object() else {
        return Err(BatchError::Invalid(
            "batch aggregate pricing provenance is malformed".to_owned(),
        ));
    };
    Ok(obj
        .get("batch_aggregate_pricing_uncertain")
        .and_then(serde_json::Value::as_bool)
        .unwrap_or(true))
}
