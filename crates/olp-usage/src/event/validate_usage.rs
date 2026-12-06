use std::collections::BTreeMap;

use olp_domain::{ids, pricing, retained};
use olp_platform::upstream::Acceptance;
use uuid::Uuid;

use super::validate::{PRICE_OPERATIONS, validate_usage_dimensions};
use super::{
    AttemptUsage, CacheEvidence, CacheLookupReason, ClientState, ExecutionReference, InputEstimate,
    InteractionEvidence, MAX_TOOL_CALLS, Origin, PromptReference, Routing, UsageEvidence,
};

pub fn consistent_usage(usage: &AttemptUsage) -> bool {
    if validate_retained_usage(usage).is_err() {
        return false;
    }
    if usage
        .quantities
        .token_counts()
        .into_iter()
        .flatten()
        .any(|t| t < 0)
    {
        return false;
    }
    validate_usage_dimensions(&usage.quantities).is_ok()
        && validate_tool_calls(&usage.quantities.tool_calls).is_ok()
}

pub fn retained_values(usage: &AttemptUsage) -> bool {
    usage.quantities.invocation_count.is_some()
        || usage.quantities.training_tokens.is_some()
        || usage.quantities.storage_byte_seconds.is_some()
        || usage.quantities.cache_token_seconds.is_some()
        || !usage.quantities.container_sessions.is_empty()
}

pub fn validate_retained_usage(usage: &AttemptUsage) -> Result<(), &'static str> {
    if usage.quantities.invocation_count.is_some_and(|v| v < 0) {
        return Err("negative invocation count");
    }
    if usage.quantities.training_tokens.is_some_and(|v| v < 0) {
        return Err("negative training tokens");
    }
    for quantity in [
        usage.quantities.storage_byte_seconds.as_deref(),
        usage.quantities.cache_token_seconds.as_deref(),
    ]
    .into_iter()
    .flatten()
    {
        if quantity.len() > 128 {
            return Err("retained quantity too large");
        }
        if !valid_retained_quantity(quantity) {
            return Err("invalid retained quantity");
        }
    }
    if usage.quantities.container_sessions.len() > pricing::MAX_CONTAINER_TIERS {
        return Err("too many memory tiers");
    }
    for (tier, &count) in &usage.quantities.container_sessions {
        if !pricing::valid_container_tier(tier) || count < 0 {
            return Err("invalid container memory tier or count");
        }
    }
    Ok(())
}

fn valid_retained_quantity(value: &str) -> bool {
    match value.split_once('.') {
        Some((int_part, frac_part)) => {
            !int_part.is_empty()
                && !frac_part.is_empty()
                && int_part.bytes().all(|b| b.is_ascii_digit())
                && frac_part.bytes().all(|b| b.is_ascii_digit())
        }
        None => !value.is_empty() && value.bytes().all(|b| b.is_ascii_digit()),
    }
}

pub fn validate_tool_calls(calls: &BTreeMap<String, i64>) -> Result<(), &'static str> {
    if calls.len() > MAX_TOOL_CALLS {
        return Err("too many tool call counters");
    }
    for (name, &count) in calls {
        if !ids::valid_metered_tool(name) {
            return Err("a tool call name is malformed");
        }
        if count < 0 {
            return Err("a tool call count is negative");
        }
    }
    Ok(())
}

pub fn valid_operation(value: &str) -> bool {
    PRICE_OPERATIONS.contains(&value)
}

pub fn valid_provider_request_id(id: &str) -> bool {
    let Some(rest) = id.strip_prefix("req_") else {
        return false;
    };
    id.len() <= 128
        && (1..=124).contains(&rest.len())
        && rest.bytes().all(|b| b.is_ascii_alphanumeric())
}

pub fn valid_status(status: Option<i32>) -> bool {
    status.is_none_or(|code| (100..=599).contains(&code))
}

pub fn narrow_ms(value: i64) -> Result<i32, &'static str> {
    if value < 0 {
        return Err("milliseconds out of range");
    }
    i32::try_from(value).map_err(|_| "milliseconds out of range")
}

pub fn narrow_optional_ms(value: Option<i64>) -> Result<Option<i32>, &'static str> {
    value.map(narrow_ms).transpose()
}

pub fn valid_budget_boundary(boundary: &str, code: Option<&str>) -> bool {
    if boundary.is_empty() {
        return true;
    }
    if code != Some("budget_exhausted") {
        return false;
    }
    matches!(
        boundary,
        "api_key"
            | "budget_group"
            | "key_route"
            | "key_end_user"
            | "project_end_user"
            | "attribution"
            | "project"
            | "organization"
            | "installation"
    )
}

pub fn valid_cache_lookup_reason(reason: Option<CacheLookupReason>, result: &str) -> bool {
    match reason {
        None => true,
        Some(CacheLookupReason::Refresh) => result == "miss",
        Some(
            CacheLookupReason::NoStore
            | CacheLookupReason::MultipleChoices
            | CacheLookupReason::Unavailable,
        ) => result == "bypass",
    }
}

pub fn parse_wire_decimal(value: &str) -> Result<bool, &'static str> {
    let (negative, digits) = if let Some(rest) = value.strip_prefix('-') {
        (true, rest)
    } else if let Some(rest) = value.strip_prefix('+') {
        (false, rest)
    } else {
        (false, value)
    };
    let (integer, fraction) = if let Some((int_part, frac_part)) = digits.split_once('.') {
        if int_part.is_empty() || frac_part.is_empty() {
            return Err("empty decimal");
        }
        (int_part, frac_part)
    } else {
        if digits.is_empty() {
            return Err("empty decimal");
        }
        (digits, "")
    };
    if integer.len() > 18 || fraction.len() > 6 {
        return Err("decimal is out of range");
    }
    let mut non_zero = false;
    for part in [integer, fraction] {
        for b in part.bytes() {
            if !b.is_ascii_digit() {
                return Err("decimal has a non-digit");
            }
            if b != b'0' {
                non_zero = true;
            }
        }
    }
    Ok(negative && non_zero)
}

pub(crate) fn validate_delegation(
    agent_principal_id: &str,
    member_principal_id: &str,
    delegation_pair_digest: &str,
    origin: Origin,
    api_key_id: &str,
) -> Result<(), String> {
    if agent_principal_id.is_empty()
        && member_principal_id.is_empty()
        && delegation_pair_digest.is_empty()
    {
        return Ok(());
    }
    let valid_digest = delegation_pair_digest.len() == 64
        && delegation_pair_digest
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'));
    if Uuid::parse_str(agent_principal_id).is_err()
        || !valid_digest
        || origin.keyless()
        || api_key_id.is_empty()
    {
        return Err("request metadata delegation attribution is invalid".to_owned());
    }
    if !member_principal_id.is_empty() && Uuid::parse_str(member_principal_id).is_err() {
        return Err("request metadata delegation member is invalid".to_owned());
    }
    Ok(())
}

pub fn valid_estimate(estimate: Option<&InputEstimate>, family: &str) -> bool {
    check_estimate(estimate, family).is_ok()
}

pub(crate) fn check_estimate(
    estimate: Option<&InputEstimate>,
    family: &str,
) -> Result<(), &'static str> {
    if let Some(est) = estimate
        && est.tokens < 0
    {
        return Err("input estimate is negative");
    }
    if !family.is_empty() && !valid_model_family(family) {
        return Err("model family is malformed");
    }
    Ok(())
}

fn valid_model_family(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && bytes[0].is_ascii_lowercase()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'_' | b'-'))
}

pub(crate) fn validate_execution_ref(reference: Option<&ExecutionReference>) -> Result<(), String> {
    let Some(r) = reference else {
        return Ok(());
    };
    if Uuid::parse_str(&r.dispatch_id).is_err() {
        return Err("request metadata field execution.dispatch_id is not a uuid".to_owned());
    }
    if r.run_id.is_empty() != r.step_id.is_empty() {
        return Err("execution run and step must be paired".to_owned());
    }
    for value in [&r.run_id, &r.step_id, &r.target_id, &r.route_revision_id] {
        if !value.is_empty() && Uuid::parse_str(value).is_err() {
            return Err("request metadata field execution.reference is not a uuid".to_owned());
        }
    }
    Ok(())
}

pub(crate) fn validate_prompt_ref(prompt: Option<&PromptReference>) -> Result<(), String> {
    let Some(p) = prompt else {
        return Ok(());
    };
    if Uuid::parse_str(&p.id).is_err() {
        return Err("routing.prompt.id is invalid".to_owned());
    }
    if Uuid::parse_str(&p.revision_id).is_err() {
        return Err("routing.prompt.revision_id is invalid".to_owned());
    }
    Ok(())
}

pub(crate) fn validate_credential_source(routing: &Routing) -> Result<(), String> {
    if routing.budget_exempt
        && (routing.credential_source != "caller" || !routing.budgets.is_empty())
    {
        return Err("caller-paid attempts cannot claim operator budget owners".to_owned());
    }
    if !matches!(
        routing.credential_source.as_str(),
        "" | "operator" | "caller"
    ) {
        return Err("routing.credential_source is invalid".to_owned());
    }
    if routing.credential_source == "caller" && routing.credential_version_id.is_some() {
        return Err("caller routing cannot claim a stored credential".to_owned());
    }
    Ok(())
}

pub(crate) fn validate_interaction(
    interaction: Option<&InteractionEvidence>,
) -> Result<(), String> {
    let Some(i) = interaction else {
        return Ok(());
    };
    if i.fidelity != "strict"
        || !matches!(
            i.plan_class.as_str(),
            "native_identity" | "qualified_interaction"
        )
    {
        return Err("routing.interaction contract is invalid".to_owned());
    }
    if i.upstream_state == Acceptance::NotSent && i.client_state != ClientState::Unobserved {
        return Err("routing.interaction observes unsent work".to_owned());
    }
    Ok(())
}

pub(crate) fn validate_cache_evidence(cache: Option<&CacheEvidence>) -> Result<(), String> {
    let Some(c) = cache else {
        return Ok(());
    };
    if !matches!(c.result.as_str(), "hit" | "semantic-hit")
        || !(0..=604_800).contains(&c.age_seconds)
    {
        return Err("invalid cache evidence".to_owned());
    }
    if let Some(sim) = c.similarity
        && (sim.is_nan() || !(0.0..=1.0).contains(&sim))
    {
        return Err("invalid cache similarity".to_owned());
    }
    for amount in [&c.avoided_cost, &c.budget_cost, &c.budget_charge] {
        if !amount.is_empty() && !pricing::valid_amount(amount) {
            return Err("invalid cache amount".to_owned());
        }
    }
    Ok(())
}

pub(crate) fn valid_trace_id(hex: &str) -> bool {
    hex.len() == 32
        && hex.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
        && hex.bytes().any(|b| b != b'0')
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct ProviderUsage {
    pub input_tokens: i64,
    pub output_tokens: i64,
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
    pub tool_calls: BTreeMap<String, i64>,
}

pub fn observed_attempt_usage(
    provider: Option<&ProviderUsage>,
    complete: bool,
    operation: &str,
) -> AttemptUsage {
    let Some(u) = provider else {
        return AttemptUsage {
            evidence: UsageEvidence::UnobservedUncertain,
            ..AttemptUsage::default()
        };
    };
    let mut evidence = AttemptUsage {
        evidence: UsageEvidence::from_flags(true, complete, !complete),
        ..AttemptUsage::default()
    };
    let tokenless = u.media_units.is_none()
        && u.input_tokens == 0
        && u.output_tokens == 0
        && u.cached_input_tokens.is_none()
        && retained::is_operation(operation);
    if !tokenless
        && (u.media_units.is_none()
            || u.input_tokens != 0
            || u.output_tokens != 0
            || u.cached_input_tokens.is_some())
    {
        evidence.quantities.input_tokens = Some(u.input_tokens.max(0));
        evidence.quantities.output_tokens = Some(u.output_tokens.max(0));
    }
    evidence.quantities.cached_input_tokens = u.cached_input_tokens.map(|v| v.max(0));
    evidence.quantities.cache_write_input_tokens = u.cache_write_input_tokens;
    evidence.quantities.cache_write_5m_input_tokens = u.cache_write_5m_input_tokens;
    evidence.quantities.cache_write_1h_input_tokens = u.cache_write_1h_input_tokens;
    evidence.quantities.media_units.clone_from(&u.media_units);
    evidence.quantities.audio_input_tokens = u.audio_input_tokens;
    evidence.quantities.cached_audio_input_tokens = u.cached_audio_input_tokens;
    evidence.quantities.audio_output_tokens = u.audio_output_tokens;
    evidence.quantities.image_input_tokens = u.image_input_tokens;
    evidence.quantities.cached_image_input_tokens = u.cached_image_input_tokens;
    evidence.quantities.image_output_tokens = u.image_output_tokens;
    evidence.quantities.tool_calls.clone_from(&u.tool_calls);
    if operation == "embeddings" {
        evidence.quantities.output_tokens = None;
    }
    if !consistent_usage(&evidence) {
        evidence.quantities.cached_audio_input_tokens = None;
        evidence.quantities.audio_input_tokens = None;
        evidence.quantities.audio_output_tokens = None;
        evidence.quantities.cached_image_input_tokens = None;
        evidence.quantities.image_input_tokens = None;
        evidence.quantities.image_output_tokens = None;
        evidence.quantities.tool_calls.clear();
        if validate_usage_dimensions(&evidence.quantities).is_err() {
            evidence.quantities.cached_input_tokens = None;
            evidence.quantities.cache_write_input_tokens = None;
            evidence.quantities.cache_write_5m_input_tokens = None;
            evidence.quantities.cache_write_1h_input_tokens = None;
        }
        evidence.evidence = UsageEvidence::from_flags(true, false, !complete);
    }
    evidence
}
