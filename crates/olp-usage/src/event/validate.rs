use olp_domain::attribution;
use olp_domain::guardrail::validate_evidence;

pub use super::validate_usage::{
    ProviderUsage, consistent_usage, narrow_ms, narrow_optional_ms, observed_attempt_usage,
    parse_wire_decimal, retained_values, valid_budget_boundary, valid_cache_lookup_reason,
    valid_estimate, valid_operation, valid_provider_request_id, valid_status,
    validate_retained_usage, validate_tool_calls,
};
pub(crate) use super::validate_usage::{
    check_estimate, valid_trace_id, validate_cache_evidence, validate_credential_source,
    validate_delegation, validate_execution_ref, validate_interaction, validate_prompt_ref,
};
use super::{Attempt, AttemptUsage, Event, EventError, UsageQuantities};

pub(crate) const PRICE_OPERATIONS: &[&str] = &[
    "generation",
    "embeddings",
    "token_count",
    "image_generation",
    "image_edit",
    "image_variation",
    "speech",
    "transcription",
    "translation",
    "video_create",
    "video_list",
    "video_get",
    "video_content",
    "video_delete",
    "moderation",
    "model_list",
    "model_get",
    "rerank",
    "batch",
    "realtime",
    "bedrock_invoke",
    "agent_resource",
    "fine_tuning",
    "vector_store",
    "retrieval",
    "conversation",
    "container",
    "eval",
    "skill",
    "context_cache",
    "passthrough",
    "classification",
    "decision",
    "ocr",
    "search",
    "tokenization",
];

#[derive(Debug, Clone)]
pub struct Validated {
    pub has_attempts: bool,
    pub status_code: Option<i32>,
    pub latency_ms: i32,
    pub first_byte_ms: Option<i32>,
    pub attempt_count: i16,
    pub attempts: Vec<ValidatedAttempt>,
}

#[derive(Debug, Clone)]
pub struct ValidatedAttempt {
    pub attempt: Attempt,
    pub usage: AttemptUsage,
    pub ordinal: i16,
    pub status_code: Option<i32>,
    pub latency_ms: i32,
    pub first_byte_ms: Option<i32>,
}

pub fn validate(event: &Event) -> Result<Validated, EventError> {
    if !event.trace_id.is_empty() && !valid_trace_id(&event.trace_id) {
        return Err(EventError::Invalid("invalid trace id".to_owned()));
    }
    if !valid_cache_lookup_reason(event.cache_lookup_reason, &event.cache_result) {
        return Err(EventError::Invalid(
            "invalid cache lookup reason for result".to_owned(),
        ));
    }
    if !valid_budget_boundary(&event.budget_boundary, event.error_class.as_deref()) {
        return Err(EventError::Invalid("invalid budget boundary".to_owned()));
    }
    validate_event_envelope(event)?;
    if !event.end_user_digest.is_empty()
        && (!attribution::valid_end_user_digest(&event.end_user_digest) || event.origin.keyless())
    {
        return Err(EventError::Invalid("invalid end-user digest".to_owned()));
    }
    validate_delegation(
        &event.agent_principal_id,
        &event.member_principal_id,
        &event.delegation_pair_digest,
        event.origin,
        &event.api_key_id,
    )
    .map_err(EventError::Invalid)?;
    attribution::validate(&event.attribution)
        .map_err(|err| EventError::Invalid(format!("attribution {err}")))?;
    validate_evidence(&event.guardrail_decisions)
        .map_err(|err| EventError::Invalid(err.to_string()))?;
    validate_usage_dimensions(&event.token_quantities())
        .map_err(|msg| EventError::Invalid(format!("request {msg}")))?;
    validate_tool_calls(&event.tool_calls)
        .map_err(|msg| EventError::Invalid(format!("request {msg}")))?;

    let latency_ms = narrow_ms(event.latency_ms)
        .map_err(|_| EventError::Invalid("request latency is out of range".to_owned()))?;
    let first_byte_ms = narrow_optional_ms(event.first_byte_ms)
        .map_err(|_| EventError::Invalid("request first byte is out of range".to_owned()))?;
    let attempt_count = i16::try_from(event.attempts.len())
        .map_err(|_| EventError::Invalid("too many attempts".to_owned()))?;
    let mut attempts = Vec::with_capacity(event.attempts.len());
    for (idx, attempt) in event.attempts.iter().enumerate() {
        attempts.push(validate_attempt(attempt, idx)?);
    }
    Ok(Validated {
        has_attempts: !event.attempts.is_empty(),
        status_code: event.status_code,
        latency_ms,
        first_byte_ms,
        attempt_count,
        attempts,
    })
}

fn validate_event_envelope(event: &Event) -> Result<(), EventError> {
    let has_attempts = !event.attempts.is_empty();
    if event.http_outcome_pending {
        if !has_attempts
            || event.status_code.is_some()
            || event.error_class.is_some()
            || event.committed
            || event.first_byte_ms.is_some()
            || event.payload_captured
            || !event.budget_boundary.is_empty()
        {
            return Err(EventError::Invalid(
                "pending HTTP outcome carries finalized request metadata".to_owned(),
            ));
        }
        if let Some(final_attempt) = event.attempts.last()
            && (final_attempt.committed || final_attempt.error_class.is_some())
        {
            return Err(EventError::Invalid(
                "pending HTTP outcome carries a finalized attempt".to_owned(),
            ));
        }
    }
    if let Some(final_attempt) = event.attempts.last() {
        let matches_target = event.provider_id.as_deref()
            == Some(final_attempt.provider_id.as_str())
            && event.upstream_model.as_deref() == Some(final_attempt.upstream_model.as_str())
            && final_attempt.committed == event.committed;
        if !matches_target {
            return Err(EventError::Invalid(
                "final attempt is not the reported target".to_owned(),
            ));
        }
    } else if !empty_attempt_metadata_valid(event) {
        return Err(EventError::Invalid(
            "target metadata without an attempt".to_owned(),
        ));
    }
    if event.request_completed_at < event.request_started_at {
        return Err(EventError::Invalid(
            "request completed before it started".to_owned(),
        ));
    }
    if event.route_slug.trim().is_empty() {
        return Err(EventError::Invalid("blank route".to_owned()));
    }
    if !valid_status(event.status_code) {
        return Err(EventError::Invalid(
            "request status outside the HTTP range".to_owned(),
        ));
    }
    Ok(())
}

fn empty_attempt_metadata_valid(e: &Event) -> bool {
    e.provider_id.is_none()
        && e.upstream_model.is_none()
        && !e.committed
        && e.first_byte_ms.is_none()
        && !e.token_quantities().has_token_counts()
        && e.media_units.is_none()
        && e.tool_calls.is_empty()
        && !e.batch
        && !e.usage_complete
        && e.training_tokens.is_none()
        && e.storage_byte_seconds.is_none()
        && e.cache_token_seconds.is_none()
        && e.container_sessions.is_empty()
}

fn validate_attempt(attempt: &Attempt, index: usize) -> Result<ValidatedAttempt, EventError> {
    validate_execution_ref(attempt.execution.as_ref()).map_err(EventError::Invalid)?;
    validate_evidence(&attempt.guardrail_decisions)
        .map_err(|err| EventError::Invalid(format!("attempt {index} {err}")))?;
    if let Some(ref routing) = attempt.routing {
        validate_prompt_ref(routing.prompt.as_ref())
            .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
        validate_credential_source(routing)
            .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
        validate_interaction(routing.interaction.as_ref())
            .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
    }
    if attempt.ordinal != i32::try_from(index + 1).unwrap_or(i32::MAX) {
        return Err(EventError::Invalid(format!(
            "attempt {index} has a non-contiguous ordinal"
        )));
    }
    if attempt.completed_at < attempt.started_at {
        return Err(EventError::Invalid(format!(
            "attempt {index} completed before it started"
        )));
    }
    if !valid_status(attempt.status_code) {
        return Err(EventError::Invalid(format!(
            "attempt {index} status outside the HTTP range"
        )));
    }
    if !attempt.provider_request_id.is_empty()
        && !valid_provider_request_id(&attempt.provider_request_id)
    {
        return Err(EventError::Invalid(format!(
            "attempt {index} has an invalid provider request ID"
        )));
    }
    let usage = validate_usage(attempt.usage.as_ref(), index)?;
    check_estimate(attempt.input_estimate.as_ref(), &attempt.model_family)
        .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
    let latency_ms = narrow_ms(attempt.latency_ms)
        .map_err(|_| EventError::Invalid(format!("attempt {index} latency is out of range")))?;
    let first_byte_ms = narrow_optional_ms(attempt.first_byte_ms)
        .map_err(|_| EventError::Invalid(format!("attempt {index} first byte is out of range")))?;
    let ordinal = i16::try_from(attempt.ordinal)
        .map_err(|_| EventError::Invalid(format!("attempt {index} ordinal out of range")))?;
    Ok(ValidatedAttempt {
        attempt: attempt.clone(),
        usage,
        ordinal,
        status_code: attempt.status_code,
        latency_ms,
        first_byte_ms,
    })
}

pub fn validate_usage(
    usage: Option<&AttemptUsage>,
    index: usize,
) -> Result<AttemptUsage, EventError> {
    let Some(usage) = usage else {
        return Err(EventError::Invalid(format!(
            "attempt {index} has no usage evidence"
        )));
    };
    if !usage.evidence.valid() {
        return Err(EventError::Invalid(format!(
            "attempt {index} usage state is inconsistent"
        )));
    }
    let has_values = usage.quantities.has_token_counts()
        || usage.quantities.media_units.is_some()
        || !usage.quantities.tool_calls.is_empty()
        || retained_values(usage);
    if !usage.evidence.observed() && has_values {
        return Err(EventError::Invalid(format!(
            "attempt {index} reports usage it never observed"
        )));
    }
    for tokens in usage.quantities.token_counts().into_iter().flatten() {
        if tokens < 0 {
            return Err(EventError::Invalid(format!(
                "attempt {index} has a negative token count"
            )));
        }
    }
    validate_usage_dimensions(&usage.quantities)
        .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
    validate_retained_usage(usage)
        .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
    validate_tool_calls(&usage.quantities.tool_calls)
        .map_err(|msg| EventError::Invalid(format!("attempt {index} {msg}")))?;
    if let Some(ref media) = usage.quantities.media_units {
        let negative = parse_wire_decimal(media).map_err(|_| {
            EventError::Invalid(format!("attempt {index} has malformed media units"))
        })?;
        if negative {
            return Err(EventError::Invalid(format!(
                "attempt {index} has negative media units"
            )));
        }
    }
    Ok(usage.clone())
}

pub fn validate_usage_dimensions(q: &UsageQuantities) -> Result<(), &'static str> {
    let count = |v: Option<i64>| v.unwrap_or(0);
    let has_input_share = q.cached_input_tokens.is_some()
        || q.cache_write_input_tokens.is_some()
        || q.cache_write_5m_input_tokens.is_some()
        || q.cache_write_1h_input_tokens.is_some()
        || q.audio_input_tokens.is_some()
        || q.cached_audio_input_tokens.is_some()
        || q.image_input_tokens.is_some()
        || q.cached_image_input_tokens.is_some();
    if has_input_share && q.input_tokens.is_none() {
        return Err("usage shares without input tokens");
    }
    if (q.audio_output_tokens.is_some() || q.image_output_tokens.is_some())
        && q.output_tokens.is_none()
    {
        return Err("usage shares without output tokens");
    }
    if (q.cache_write_5m_input_tokens.is_some() || q.cache_write_1h_input_tokens.is_some())
        && q.cache_write_input_tokens.is_none()
    {
        return Err("cache write detail without a cache write total");
    }
    if count(q.cached_audio_input_tokens) > count(q.audio_input_tokens) {
        return Err("cached audio exceeds the audio input total");
    }
    if count(q.cached_image_input_tokens) > count(q.image_input_tokens) {
        return Err("cached image exceeds the image input total");
    }
    let read = count(q.cached_input_tokens);
    let cached_audio = count(q.cached_audio_input_tokens);
    let cached_image = count(q.cached_image_input_tokens);
    if cached_audio > read || cached_image > read - cached_audio {
        return Err("cached modality tokens exceed the cached input total");
    }
    if let Some(input) = q.input_tokens {
        let mut remaining = input;
        for share in [
            read,
            count(q.cache_write_input_tokens),
            count(q.audio_input_tokens) - cached_audio,
            count(q.image_input_tokens) - cached_image,
        ] {
            if share > remaining {
                return Err("usage shares exceed the input total");
            }
            remaining -= share;
        }
    }
    let write = count(q.cache_write_input_tokens);
    let short_write = count(q.cache_write_5m_input_tokens);
    let long_write = count(q.cache_write_1h_input_tokens);
    if short_write > write || long_write > write - short_write {
        return Err("cache write detail exceeds the cache write total");
    }
    if let Some(output) = q.output_tokens {
        let audio_out = count(q.audio_output_tokens);
        let image_out = count(q.image_output_tokens);
        if audio_out > output || image_out > output - audio_out {
            return Err("modality shares exceed the output total");
        }
    }
    Ok(())
}
