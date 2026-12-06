use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::attribution;
use olp_domain::guardrail::{Evidence as GuardrailEvidence, validate_evidence};
use serde::{Deserialize, Serialize};

use super::validate::{valid_budget_boundary, valid_operation, validate_delegation};
use super::wire_attempt::{
    WireAttempt, optional_decimal, optional_ms, optional_uuid, required_field, required_label,
    required_ms, required_uuid,
};
use super::{
    Attempt, AttemptUsage, CacheLookupReason, Event, EventError, Origin, UsageEvidence,
    UsageQuantities, WIRE_VERSION,
};

const KNOWN_SURFACES: &[&str] = &[
    "openai",
    "anthropic",
    "gemini",
    "bedrock",
    "native",
    "unknown",
];

#[derive(Deserialize)]
struct VersionProbe {
    version: Option<u64>,
}

pub fn decode(payload: &[u8]) -> Result<Event, EventError> {
    let probe: VersionProbe =
        serde_json::from_slice(payload).map_err(|err| EventError::Decode(err.to_string()))?;
    let Some(version) = probe.version else {
        return Err(EventError::Decode(
            "request metadata version is missing".to_owned(),
        ));
    };
    if version != WIRE_VERSION {
        return Err(EventError::UnsupportedVersion(version));
    }
    let wired: WireEvent =
        serde_json::from_slice(payload).map_err(|err| EventError::Decode(err.to_string()))?;
    wired.decode()
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct WireUsage {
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
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub deferred: bool,
    pub observed: Option<bool>,
    pub complete: Option<bool>,
    pub billing_uncertain: Option<bool>,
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

impl WireUsage {
    pub fn from_attempt(usage: &AttemptUsage, complete: bool) -> Self {
        Self {
            invocation_count: usage.quantities.invocation_count,
            training_tokens: usage.quantities.training_tokens,
            storage_byte_seconds: usage.quantities.storage_byte_seconds.clone(),
            cache_token_seconds: usage.quantities.cache_token_seconds.clone(),
            container_sessions: usage.quantities.container_sessions.clone(),
            deferred: usage.deferred,
            observed: Some(usage.evidence.observed()),
            complete: Some(complete),
            billing_uncertain: Some(usage.evidence.uncertain()),
            input_tokens: usage.quantities.input_tokens,
            output_tokens: usage.quantities.output_tokens,
            cached_input_tokens: usage.quantities.cached_input_tokens,
            cache_write_input_tokens: usage.quantities.cache_write_input_tokens,
            cache_write_5m_input_tokens: usage.quantities.cache_write_5m_input_tokens,
            cache_write_1h_input_tokens: usage.quantities.cache_write_1h_input_tokens,
            audio_input_tokens: usage.quantities.audio_input_tokens,
            cached_audio_input_tokens: usage.quantities.cached_audio_input_tokens,
            audio_output_tokens: usage.quantities.audio_output_tokens,
            image_input_tokens: usage.quantities.image_input_tokens,
            cached_image_input_tokens: usage.quantities.cached_image_input_tokens,
            image_output_tokens: usage.quantities.image_output_tokens,
            media_units: usage.quantities.media_units.clone(),
            tool_calls: usage.quantities.tool_calls.clone(),
            batch: usage.quantities.batch,
        }
    }

    pub fn into_attempt_usage_lenient(self) -> AttemptUsage {
        let evidence = UsageEvidence::from_flags(
            self.observed.unwrap_or(false),
            self.complete.unwrap_or(false),
            self.billing_uncertain.unwrap_or(false),
        );
        AttemptUsage {
            deferred: self.deferred,
            evidence,
            quantities: self.into_quantities(),
        }
    }

    fn into_quantities(self) -> UsageQuantities {
        UsageQuantities {
            invocation_count: self.invocation_count,
            training_tokens: self.training_tokens,
            storage_byte_seconds: self.storage_byte_seconds,
            cache_token_seconds: self.cache_token_seconds,
            container_sessions: self.container_sessions,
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
            media_units: self.media_units,
            tool_calls: self.tool_calls,
            batch: self.batch,
        }
    }

    pub(crate) fn decode(self) -> Result<AttemptUsage, EventError> {
        let observed = required_field("usage.observed", self.observed)?;
        let complete = required_field("usage.complete", self.complete)?;
        let uncertain = required_field("usage.billing_uncertain", self.billing_uncertain)?;
        let evidence = UsageEvidence::from_flags(observed, complete, uncertain);
        let deferred = self.deferred;
        let mut quantities = self.into_quantities();
        quantities.media_units = optional_decimal("usage.media_units", quantities.media_units)?;
        Ok(AttemptUsage {
            quantities,
            evidence,
            deferred,
        })
    }
}

#[derive(Deserialize)]
struct WireEvent {
    #[serde(default)]
    training_tokens: Option<i64>,
    #[serde(default)]
    storage_byte_seconds: Option<String>,
    #[serde(default)]
    cache_token_seconds: Option<String>,
    #[serde(default)]
    container_sessions: Option<BTreeMap<String, i64>>,
    #[serde(default)]
    trace_id: String,
    #[serde(default)]
    cache_lookup_reason: Option<String>,
    #[serde(default)]
    cache_result: String,
    #[serde(default)]
    evaluator_guardrail_id: Option<String>,
    #[serde(default)]
    http_outcome_pending: bool,
    #[serde(default)]
    payload_captured: bool,
    #[serde(default)]
    budget_boundary: String,
    event_id: Option<String>,
    request_id: Option<String>,
    runtime_generation_id: Option<String>,
    #[serde(default)]
    end_user_digest: Option<String>,
    api_key_id: Option<String>,
    #[serde(default)]
    agent_principal_id: Option<String>,
    #[serde(default)]
    member_principal_id: Option<String>,
    #[serde(default)]
    delegation_pair_digest: Option<String>,
    #[serde(default)]
    attribution: Option<BTreeMap<String, String>>,
    #[serde(default)]
    origin: Option<String>,
    #[serde(default)]
    parent_request_id: Option<String>,
    #[serde(default)]
    guardrail_decisions: Vec<GuardrailEvidence>,
    #[serde(default)]
    budget_group_id: Option<String>,
    #[serde(default)]
    provider_id: Option<String>,
    route_slug: Option<String>,
    #[serde(default)]
    upstream_model: Option<String>,
    operation: Option<String>,
    surface: Option<String>,
    request_started_at: Option<DateTime<Utc>>,
    request_completed_at: Option<DateTime<Utc>>,
    observed_at: Option<DateTime<Utc>>,
    #[serde(default)]
    status_code: Option<u16>,
    #[serde(default)]
    error_class: Option<String>,
    committed: Option<bool>,
    latency_ms: Option<u64>,
    #[serde(default)]
    first_byte_ms: Option<u64>,
    #[serde(default)]
    input_tokens: Option<i64>,
    #[serde(default)]
    output_tokens: Option<i64>,
    #[serde(default)]
    cached_input_tokens: Option<i64>,
    #[serde(default)]
    cache_write_input_tokens: Option<i64>,
    #[serde(default)]
    cache_write_5m_input_tokens: Option<i64>,
    #[serde(default)]
    cache_write_1h_input_tokens: Option<i64>,
    #[serde(default)]
    audio_input_tokens: Option<i64>,
    #[serde(default)]
    cached_audio_input_tokens: Option<i64>,
    #[serde(default)]
    audio_output_tokens: Option<i64>,
    #[serde(default)]
    image_input_tokens: Option<i64>,
    #[serde(default)]
    cached_image_input_tokens: Option<i64>,
    #[serde(default)]
    image_output_tokens: Option<i64>,
    #[serde(default)]
    media_units: Option<String>,
    #[serde(default)]
    tool_calls: Option<BTreeMap<String, i64>>,
    #[serde(default)]
    batch: Option<bool>,
    usage_complete: Option<bool>,
    unpriced: Option<bool>,
    attempts: Option<Vec<WireAttempt>>,
}

impl WireEvent {
    fn decode(self) -> Result<Event, EventError> {
        let cache_lookup_reason = decode_cache_meta(&self)?;
        let authority = decode_authority(&self)?;
        let operation = decode_operation(self.operation)?;
        let surface = required_label("surface", self.surface, KNOWN_SURFACES)?;
        if !valid_budget_boundary(&self.budget_boundary, self.error_class.as_deref()) {
            return Err(EventError::Decode("invalid budget boundary".to_owned()));
        }
        let attempts = decode_attempts(required_field("attempts", self.attempts)?)?;
        Ok(Event {
            training_tokens: self.training_tokens,
            storage_byte_seconds: self.storage_byte_seconds,
            cache_token_seconds: self.cache_token_seconds,
            container_sessions: self.container_sessions.unwrap_or_default(),
            trace_id: self.trace_id,
            cache_lookup_reason,
            cache_result: self.cache_result,
            evaluator_guardrail_id: authority.evaluator_guardrail_id,
            budget_boundary: self.budget_boundary,
            version: WIRE_VERSION,
            event_id: authority.event_id,
            request_id: authority.request_id,
            runtime_generation_id: authority.runtime_generation_id,
            end_user_digest: authority.end_user_digest,
            api_key_id: authority.api_key_id,
            agent_principal_id: authority.agent_principal_id,
            member_principal_id: authority.member_principal_id,
            delegation_pair_digest: authority.delegation_pair_digest,
            attribution: authority.attribution,
            origin: authority.origin,
            parent_request_id: authority.parent_request_id,
            guardrail_decisions: self.guardrail_decisions,
            budget_group_id: optional_uuid("budget_group_id", self.budget_group_id)?,
            provider_id: optional_uuid("provider_id", self.provider_id)?,
            route_slug: required_field("route_slug", self.route_slug)?,
            upstream_model: self.upstream_model,
            operation,
            surface,
            request_started_at: required_field("request_started_at", self.request_started_at)?,
            request_completed_at: required_field(
                "request_completed_at",
                self.request_completed_at,
            )?,
            http_outcome_pending: self.http_outcome_pending,
            observed_at: required_field("observed_at", self.observed_at)?,
            status_code: self.status_code.map(i32::from),
            error_class: self.error_class,
            committed: required_field("committed", self.committed)?,
            latency_ms: required_ms("latency_ms", self.latency_ms)?,
            first_byte_ms: optional_ms("first_byte_ms", self.first_byte_ms)?,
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
            media_units: optional_decimal("media_units", self.media_units)?,
            tool_calls: self.tool_calls.unwrap_or_default(),
            batch: self.batch.unwrap_or(false),
            usage_complete: required_field("usage_complete", self.usage_complete)?,
            unpriced: required_field("unpriced", self.unpriced)?,
            payload_captured: self.payload_captured,
            attempts,
        })
    }
}

fn decode_cache_meta(w: &WireEvent) -> Result<Option<CacheLookupReason>, EventError> {
    if !matches!(
        w.cache_result.as_str(),
        "" | "hit" | "semantic-hit" | "miss" | "bypass"
    ) {
        return Err(EventError::Decode("invalid cache result".to_owned()));
    }
    match w.cache_lookup_reason.as_deref() {
        None | Some("") => Ok(None),
        Some(raw) => CacheLookupReason::parse(raw)
            .map(Some)
            .ok_or_else(|| EventError::Decode("invalid cache lookup reason".to_owned())),
    }
}

fn decode_operation(raw: Option<String>) -> Result<String, EventError> {
    let operation = required_field("operation", raw)?;
    if operation != "file" && operation != "guardrail" && !valid_operation(&operation) {
        return Err(EventError::Decode(
            "request metadata field operation has unknown value".to_owned(),
        ));
    }
    Ok(operation)
}

fn decode_attempts(raw: Vec<WireAttempt>) -> Result<Vec<Attempt>, EventError> {
    raw.into_iter()
        .enumerate()
        .map(|(idx, wired)| {
            wired
                .decode()
                .map_err(|err| EventError::Decode(format!("attempt {idx}: {err}")))
        })
        .collect()
}

struct DecodedAuthority {
    event_id: String,
    request_id: String,
    runtime_generation_id: String,
    origin: Origin,
    api_key_id: String,
    agent_principal_id: String,
    member_principal_id: String,
    delegation_pair_digest: String,
    parent_request_id: Option<String>,
    evaluator_guardrail_id: Option<String>,
    end_user_digest: String,
    attribution: BTreeMap<String, String>,
}

fn decode_authority(w: &WireEvent) -> Result<DecodedAuthority, EventError> {
    let event_id = required_uuid("event_id", w.event_id.as_deref())?;
    let request_id = required_uuid("request_id", w.request_id.as_deref())?;
    let runtime_generation_id =
        required_uuid("runtime_generation_id", w.runtime_generation_id.as_deref())?;
    let origin = match w.origin.as_deref() {
        None | Some("" | "caller") => Origin::Caller,
        Some(raw) => Origin::parse(raw).ok_or_else(|| {
            EventError::Decode("request metadata field origin is not supported".to_owned())
        })?,
    };
    let api_key_id = if origin.keyless() {
        if w.api_key_id.as_deref().is_some_and(|s| !s.is_empty()) {
            return Err(EventError::Decode(format!(
                "request metadata field api_key_id must be empty for {} requests",
                origin.as_str()
            )));
        }
        String::new()
    } else {
        required_uuid("api_key_id", w.api_key_id.as_deref())?
    };
    let agent_principal_id = w.agent_principal_id.clone().unwrap_or_default();
    let member_principal_id = w.member_principal_id.clone().unwrap_or_default();
    let delegation_pair_digest = w.delegation_pair_digest.clone().unwrap_or_default();
    validate_delegation(
        &agent_principal_id,
        &member_principal_id,
        &delegation_pair_digest,
        origin,
        &api_key_id,
    )
    .map_err(EventError::Decode)?;
    let parent_request_id = optional_uuid("parent_request_id", w.parent_request_id.clone())?;
    let evaluator_guardrail_id =
        optional_uuid("evaluator_guardrail_id", w.evaluator_guardrail_id.clone())?;
    if parent_request_id.is_some()
        != (origin.derives_from_parent() || evaluator_guardrail_id.is_some())
    {
        return Err(EventError::Decode(
            "request metadata field parent_request_id belongs to child work requests".to_owned(),
        ));
    }
    let end_user_digest = w.end_user_digest.clone().unwrap_or_default();
    if !end_user_digest.is_empty()
        && (!attribution::valid_end_user_digest(&end_user_digest) || origin.keyless())
    {
        return Err(EventError::Decode(
            "request metadata field end_user_digest is invalid".to_owned(),
        ));
    }
    let attr = w.attribution.clone().unwrap_or_default();
    if !attr.is_empty() {
        attribution::validate(&attr).map_err(|err| {
            EventError::Decode(format!(
                "request metadata field attribution is invalid: {err}"
            ))
        })?;
    }
    validate_evidence(&w.guardrail_decisions).map_err(|err| EventError::Decode(err.to_string()))?;
    Ok(DecodedAuthority {
        event_id,
        request_id,
        runtime_generation_id,
        origin,
        api_key_id,
        agent_principal_id,
        member_principal_id,
        delegation_pair_digest,
        parent_request_id,
        evaluator_guardrail_id,
        end_user_digest,
        attribution: attr,
    })
}
