use chrono::{DateTime, Utc};
use olp_platform::upstream::Acceptance;
use uuid::Uuid;

use crate::util::bigint::BigRat;
use crate::util::sha256::sha256;

pub use super::cursor::{Cursor, MalformedCursor, decode_cursor, encode_cursor};
use super::validate::{
    Validated, narrow_ms, narrow_optional_ms, valid_budget_boundary, valid_status, validate,
};
use super::wire::decode;
use super::{AttemptUsage, ClientState, Event, EventError, InvalidAccountingEvent, encode};

#[derive(Debug, Clone)]
pub struct AccountingEvent {
    event: Event,
    validated: Validated,
    payload: Vec<u8>,
    digest: [u8; 32],
}

impl AccountingEvent {
    pub fn event(&self) -> &Event {
        &self.event
    }

    pub fn validated(&self) -> &Validated {
        &self.validated
    }

    pub fn payload(&self) -> &[u8] {
        &self.payload
    }

    pub const fn digest(&self) -> &[u8; 32] {
        &self.digest
    }

    pub fn decode(payload: &[u8]) -> Result<Self, DecodeAccountingError> {
        let owned = payload.to_vec();
        let event = decode(&owned).map_err(|err| match err {
            EventError::UnsupportedVersion(v) => DecodeAccountingError::UnsupportedVersion(v),
            other => DecodeAccountingError::Malformed(other.to_string()),
        })?;
        let validated = validate(&event).map_err(|err| {
            DecodeAccountingError::Invalid(InvalidAccountingEvent {
                event_id: event.event_id.clone(),
                reason: err.to_string(),
            })
        })?;
        let digest = sha256(&owned);
        Ok(Self {
            event,
            validated,
            payload: owned,
            digest,
        })
    }

    pub fn new(event: &Event) -> Result<Self, EventError> {
        let normalized = accounting_request(event);
        let payload = encode(&normalized)?;
        Self::decode(&payload).map_err(|err| match err {
            DecodeAccountingError::UnsupportedVersion(v) => EventError::UnsupportedVersion(v),
            DecodeAccountingError::Invalid(inv) => EventError::Invalid(inv.reason),
            DecodeAccountingError::Malformed(msg) => EventError::Decode(msg),
        })
    }
}

#[derive(Debug, thiserror::Error)]
pub enum DecodeAccountingError {
    #[error("unsupported request metadata version: {0}")]
    UnsupportedVersion(u64),
    #[error("{0}")]
    Invalid(#[from] InvalidAccountingEvent),
    #[error("malformed request metadata event: {0}")]
    Malformed(String),
}

fn accounting_request(event: &Event) -> Event {
    let mut request = event.clone();
    if let Some(final_attempt) = event.attempts.last() {
        request.provider_id = Some(final_attempt.provider_id.clone());
        request.upstream_model = Some(final_attempt.upstream_model.clone());
        request.committed = final_attempt.committed;
    }
    request
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HttpCompletion {
    pub event_id: String,
    pub request_id: String,
    pub api_key_id: String,
    pub request_started_at: DateTime<Utc>,
    pub completed_at: DateTime<Utc>,
    pub status_code: Option<i32>,
    pub error_class: Option<String>,
    pub latency_ms: i64,
    pub first_byte_ms: Option<i64>,
    pub budget_boundary: String,
    pub payload_captured: bool,
    pub attempt: HttpAttemptCompletion,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HttpAttemptCompletion {
    pub id: String,
    pub ordinal: i32,
    pub provider_id: String,
    pub upstream_model: String,
    pub started_at: DateTime<Utc>,
    pub completed_at: DateTime<Utc>,
    pub status_code: Option<i32>,
    pub error_class: Option<String>,
    pub committed: bool,
    pub latency_ms: i64,
    pub first_byte_ms: Option<i64>,
    pub client_state: Option<ClientState>,
}

impl HttpCompletion {
    pub fn validate(&self) -> Result<(), EventError> {
        for id in [
            &self.event_id,
            &self.request_id,
            &self.api_key_id,
            &self.attempt.id,
            &self.attempt.provider_id,
        ] {
            if Uuid::parse_str(id).is_err() {
                return Err(EventError::Invalid(
                    "HTTP completion identity is malformed".to_owned(),
                ));
            }
        }
        if self.completed_at < self.request_started_at
            || self.attempt.completed_at < self.attempt.started_at
            || self.attempt.ordinal < 1
            || self.attempt.upstream_model.is_empty()
        {
            return Err(EventError::Invalid(
                "HTTP completion timing or target is invalid".to_owned(),
            ));
        }
        if !valid_status(self.status_code)
            || !valid_status(self.attempt.status_code)
            || !valid_budget_boundary(&self.budget_boundary, self.error_class.as_deref())
        {
            return Err(EventError::Invalid(
                "HTTP completion status is invalid".to_owned(),
            ));
        }
        for latency in [self.latency_ms, self.attempt.latency_ms] {
            narrow_ms(latency).map_err(|_| {
                EventError::Invalid("HTTP completion latency is invalid".to_owned())
            })?;
        }
        for latency in [self.first_byte_ms, self.attempt.first_byte_ms] {
            narrow_optional_ms(latency).map_err(|_| {
                EventError::Invalid("HTTP completion first byte is invalid".to_owned())
            })?;
        }
        Ok(())
    }
}

fn complete_pending_http(event: &mut Event, c: &HttpCompletion) -> Result<(), EventError> {
    c.validate()?;
    let ordinal_matches = i32::try_from(event.attempts.len()).ok() == Some(c.attempt.ordinal);
    if event.event_id != c.event_id
        || event.request_id != c.request_id
        || event.api_key_id != c.api_key_id
        || event.request_started_at != c.request_started_at
        || !ordinal_matches
    {
        return Err(EventError::Invalid(
            "HTTP completion does not own this generation".to_owned(),
        ));
    }
    let Some(final_attempt) = event.attempts.last_mut() else {
        return Err(EventError::Invalid(
            "HTTP completion does not own this generation".to_owned(),
        ));
    };
    if final_attempt.id != c.attempt.id
        || final_attempt.provider_id != c.attempt.provider_id
        || final_attempt.upstream_model != c.attempt.upstream_model
        || final_attempt.started_at != c.attempt.started_at
    {
        return Err(EventError::Invalid(
            "HTTP completion does not own this attempt".to_owned(),
        ));
    }
    if !event.http_outcome_pending {
        if same_http_completion(event, c) {
            return Ok(());
        }
        return Err(EventError::Invalid(
            "HTTP completion conflicts with its first final outcome".to_owned(),
        ));
    }
    event.http_outcome_pending = false;
    event.request_completed_at = c.completed_at;
    event.status_code = c.status_code;
    event.error_class.clone_from(&c.error_class);
    event.latency_ms = c.latency_ms;
    event.first_byte_ms = c.first_byte_ms;
    event.committed = c.attempt.committed;
    event.budget_boundary.clone_from(&c.budget_boundary);
    event.payload_captured = c.payload_captured;
    let Some(final_attempt) = event.attempts.last_mut() else {
        return Err(EventError::Invalid("missing final attempt".to_owned()));
    };
    final_attempt.completed_at = c.attempt.completed_at;
    final_attempt.status_code = c.attempt.status_code;
    final_attempt.error_class.clone_from(&c.attempt.error_class);
    final_attempt.committed = c.attempt.committed;
    final_attempt.latency_ms = c.attempt.latency_ms;
    final_attempt.first_byte_ms = c.attempt.first_byte_ms;
    if let Some(client_state) = c.attempt.client_state
        && let Some(ref mut routing) = final_attempt.routing
        && let Some(ref mut interaction) = routing.interaction
    {
        interaction.client_state = client_state;
    }
    validate(event).map(|_| ())
}

fn same_http_completion(event: &Event, c: &HttpCompletion) -> bool {
    let Some(final_attempt) = event.attempts.last() else {
        return false;
    };
    let client_state_matches = c.attempt.client_state.is_none()
        || final_attempt
            .routing
            .as_ref()
            .and_then(|r| r.interaction.as_ref())
            .is_none_or(|i| Some(i.client_state) == c.attempt.client_state);
    event.request_completed_at == c.completed_at
        && event.status_code == c.status_code
        && event.error_class == c.error_class
        && event.latency_ms == c.latency_ms
        && event.first_byte_ms == c.first_byte_ms
        && event.budget_boundary == c.budget_boundary
        && event.payload_captured == c.payload_captured
        && final_attempt.completed_at == c.attempt.completed_at
        && final_attempt.status_code == c.attempt.status_code
        && final_attempt.error_class == c.attempt.error_class
        && final_attempt.committed == c.attempt.committed
        && final_attempt.latency_ms == c.attempt.latency_ms
        && final_attempt.first_byte_ms == c.attempt.first_byte_ms
        && client_state_matches
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum GenerationState {
    Pending,
    Terminal,
    Unknown,
}

#[derive(Debug, Clone)]
pub struct PendingGeneration {
    event: Event,
}

impl PendingGeneration {
    pub fn decode(raw: &[u8]) -> Result<Self, EventError> {
        let event = decode(raw)?;
        let _ = validate(&event)?;
        if event.attempts.is_empty() {
            return Err(EventError::Invalid("missing attempts".to_owned()));
        }
        Ok(Self { event })
    }

    pub fn observe(
        &self,
        evidence: AttemptUsage,
        state: GenerationState,
    ) -> Result<Self, EventError> {
        let mut next = self.event.clone();
        observe_pending_usage(&mut next, evidence, state == GenerationState::Terminal)?;
        Ok(Self { event: next })
    }

    pub fn complete_http(&self, completion: &HttpCompletion) -> Result<Self, EventError> {
        let mut next = self.event.clone();
        complete_pending_http(&mut next, completion)?;
        Ok(Self { event: next })
    }

    pub fn encode(&self) -> Result<Vec<u8>, EventError> {
        encode(&self.event)
    }

    pub fn accounting_event(
        &self,
        now: DateTime<Utc>,
        state: GenerationState,
    ) -> Result<AccountingEvent, EventError> {
        let mut next = self.event.clone();
        next.observed_at = now;
        if let Some(final_attempt) = next.attempts.last_mut()
            && let Some(ref mut routing) = final_attempt.routing
            && let Some(ref mut interaction) = routing.interaction
        {
            interaction.upstream_state = if state == GenerationState::Terminal {
                Acceptance::Terminal
            } else {
                Acceptance::Unknown
            };
        }
        AccountingEvent::new(&next)
    }
}

fn observe_pending_usage(
    event: &mut Event,
    mut evidence: AttemptUsage,
    terminal: bool,
) -> Result<(), EventError> {
    if event.attempts.is_empty() {
        return Err(EventError::Invalid("missing attempts".to_owned()));
    }
    if !terminal {
        evidence.evidence = evidence.evidence.unsettled();
    }
    let mut candidate = event.clone();
    set_pending_usage(&mut candidate, evidence.clone());
    let _ = validate(&candidate)?;

    if !terminal
        || !evidence.evidence.observed()
        || !evidence.evidence.complete()
        || evidence.evidence.uncertain()
    {
        if let Some(previous) = event.attempts.last().and_then(|a| a.usage.as_ref())
            && previous.evidence.observed()
            && (!evidence.evidence.observed() || !usage_snapshot_dominates(&evidence, previous))
        {
            evidence = previous.clone();
        }
        evidence.evidence = evidence.evidence.unsettled();
    }
    set_pending_usage(event, evidence);
    Ok(())
}

pub(crate) fn set_pending_usage(event: &mut Event, evidence: AttemptUsage) {
    let q = &evidence.quantities;
    event.input_tokens = q.input_tokens;
    event.output_tokens = q.output_tokens;
    event.cached_input_tokens = q.cached_input_tokens;
    event.cache_write_input_tokens = q.cache_write_input_tokens;
    event.cache_write_5m_input_tokens = q.cache_write_5m_input_tokens;
    event.cache_write_1h_input_tokens = q.cache_write_1h_input_tokens;
    event.audio_input_tokens = q.audio_input_tokens;
    event.cached_audio_input_tokens = q.cached_audio_input_tokens;
    event.audio_output_tokens = q.audio_output_tokens;
    event.image_input_tokens = q.image_input_tokens;
    event.cached_image_input_tokens = q.cached_image_input_tokens;
    event.image_output_tokens = q.image_output_tokens;
    event.tool_calls.clone_from(&q.tool_calls);
    event.batch = q.batch;
    event.training_tokens = q.training_tokens;
    event
        .storage_byte_seconds
        .clone_from(&q.storage_byte_seconds);
    event.cache_token_seconds.clone_from(&q.cache_token_seconds);
    event.container_sessions.clone_from(&q.container_sessions);
    event.media_units.clone_from(&q.media_units);
    event.usage_complete = evidence.evidence.complete();
    if let Some(last) = event.attempts.last_mut() {
        last.usage = Some(evidence);
    }
}

fn usage_snapshot_dominates(next: &AttemptUsage, previous: &AttemptUsage) -> bool {
    let next_counts = next.quantities.token_counts();
    for (before, after) in previous
        .quantities
        .token_counts()
        .into_iter()
        .zip(next_counts)
    {
        if let Some(prev_val) = before
            && after.is_none_or(|next_val| next_val < prev_val)
        {
            return false;
        }
    }
    for (tool, &count) in &previous.quantities.tool_calls {
        if next.quantities.tool_calls.get(tool).copied().unwrap_or(0) < count {
            return false;
        }
    }
    if let Some(ref prev_media) = previous.quantities.media_units {
        let Some(ref next_media) = next.quantities.media_units else {
            return false;
        };
        let (Some(before), Some(after)) = (
            BigRat::parse_non_negative_decimal(prev_media),
            BigRat::parse_non_negative_decimal(next_media),
        ) else {
            return false;
        };
        if after < before {
            return false;
        }
    }
    let next_partitions = usage_partitions(next);
    let prev_partitions = usage_partitions(previous);
    for (prev_row, next_row) in prev_partitions.iter().zip(next_partitions.iter()) {
        let Some(mut before) = prev_row[0] else {
            continue;
        };
        let Some(mut after) = next_row[0] else {
            return false;
        };
        for share_idx in 1..prev_row.len() {
            let Some(prev_share) = prev_row[share_idx] else {
                continue;
            };
            let Some(next_share) = next_row[share_idx] else {
                return false;
            };
            before -= prev_share;
            after -= next_share;
        }
        if after < before {
            return false;
        }
    }
    true
}

fn usage_partitions(u: &AttemptUsage) -> [[Option<i64>; 5]; 7] {
    let q = &u.quantities;
    let noncached = |total: Option<i64>, cached: Option<i64>| match (total, cached) {
        (Some(t), Some(c)) => Some(t - c),
        _ => None,
    };
    [
        [
            q.input_tokens,
            q.cached_input_tokens,
            q.cache_write_input_tokens,
            noncached(q.audio_input_tokens, q.cached_audio_input_tokens),
            noncached(q.image_input_tokens, q.cached_image_input_tokens),
        ],
        [
            q.input_tokens,
            q.audio_input_tokens,
            q.image_input_tokens,
            None,
            None,
        ],
        [
            q.cached_input_tokens,
            q.cached_audio_input_tokens,
            q.cached_image_input_tokens,
            None,
            None,
        ],
        [
            q.output_tokens,
            q.audio_output_tokens,
            q.image_output_tokens,
            None,
            None,
        ],
        [
            q.audio_input_tokens,
            q.cached_audio_input_tokens,
            None,
            None,
            None,
        ],
        [
            q.image_input_tokens,
            q.cached_image_input_tokens,
            None,
            None,
            None,
        ],
        [
            q.cache_write_input_tokens,
            q.cache_write_5m_input_tokens,
            q.cache_write_1h_input_tokens,
            None,
            None,
        ],
    ]
}
