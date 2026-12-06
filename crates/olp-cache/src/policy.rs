use olp_domain::cache::{Controls, Policy, parse_controls};
use olp_domain::oif::{Document, Kind, Limits, Value, parse_json};
use serde_json::{Map, Value as JsonValue};
use sha2::{Digest, Sha256};

use crate::encode::encode_document;
use crate::remote::CacheError;

const STATEFUL_TOP_LEVEL_FIELDS: &[&str] = &[
    "previous_response_id",
    "conversation",
    "file_id",
    "file_ids",
    "batch_id",
];

const CANDIDATE_COUNT_POINTERS: &[&str] = &[
    "/n",
    "/candidate_count",
    "/candidateCount",
    "/generationConfig/candidateCount",
];

const REFERENCE_TYPE_VALUES: &[&str] = &[
    r#""image""#,
    r#""image_url""#,
    r#""input_image""#,
    r#""audio""#,
    r#""input_audio""#,
    r#""video""#,
    r#""document""#,
    r#""file""#,
    r#""input_file""#,
    r#""item_reference""#,
];

const REFERENCE_FIELD_NAMES: &[&str] = &[
    "file_id",
    "vector_store_ids",
    "cachedContent",
    "file_uri",
    "file_data",
    "image_url",
    "input_audio",
    "inlineData",
    "fileData",
    "image",
    "audio",
    "video",
    "document",
];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CacheResult {
    Hit,
    SemanticHit,
    Miss,
    Bypass,
}

impl CacheResult {
    pub const fn as_header_value(self) -> &'static str {
        match self {
            Self::Hit => "hit",
            Self::SemanticHit => "semantic-hit",
            Self::Miss => "miss",
            Self::Bypass => "bypass",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CacheBypassReason {
    Workflow,
    PromptTemplate,
    UnsupportedOperation,
    Disabled,
    InternalOrigin,
    PolicyForbidden,
    TaskCapability,
    CallerCredential,
    ProviderState,
    RetainedResources,
    Continuation,
    OperationNotConfigured,
    StreamingBypass,
    NoAttempts,
    NoStore,
    CacheUnavailable,
    InputMaskGuardrail,
    GuardrailBlocked,
    InvalidDocument,
    StatefulReference,
    RetentionRequested,
    MultipleCandidates,
    ResponsesStoreNotExplicitFalse,
    MediaOrFileReference,
}

#[derive(Debug, Clone)]
#[allow(clippy::struct_excessive_bools)] // flat input descriptor mirrors gateway call eligibility predicates
pub struct CacheEligibilityInput<'a> {
    pub workflow_active: bool,
    pub prompt_template_active: bool,
    pub is_completions_family: bool,
    pub is_responses_family: bool,
    pub operation_cache_eligible: bool,
    pub operation: &'a str,
    pub streaming: bool,
    pub route_policy: Option<&'a Policy>,
    pub cache_directives: &'a str,
    pub internal_origin: bool,
    pub forbid_response_cache: bool,
    pub has_task_capability: bool,
    pub has_caller_credential: bool,
    pub provider_state_enabled: bool,
    pub allow_provider_state: bool,
    pub has_retained_resources: bool,
    pub has_continuation: bool,
    pub attempts_count: usize,
    pub cache_backend_available: bool,
    pub has_input_mask_guardrail: bool,
    pub guardrail_blocked: bool,
    pub document: Option<&'a Document>,
}

#[derive(Debug, Clone, PartialEq)]
pub enum CacheEligibility {
    NotApplicable,
    Bypass {
        controls: Controls,
        policy: Option<Policy>,
        reason: CacheBypassReason,
        multiple_choices: bool,
    },
    Eligible {
        controls: Controls,
        policy: Policy,
    },
}

pub fn evaluate_eligibility(
    input: &CacheEligibilityInput<'_>,
) -> Result<CacheEligibility, CacheError> {
    if input.workflow_active
        || input.prompt_template_active
        || input.is_completions_family
        || !input.operation_cache_eligible
    {
        return Ok(CacheEligibility::NotApplicable);
    }
    if input.route_policy.is_none() && input.cache_directives.is_empty() {
        return Ok(CacheEligibility::NotApplicable);
    }
    let controls = parse_controls(input.cache_directives)
        .map_err(|err| CacheError::InvalidControl(err.0.to_owned()))?;
    let bypass = |policy: Option<Policy>, reason: CacheBypassReason, multiple_choices: bool| {
        Ok(CacheEligibility::Bypass {
            controls,
            policy,
            reason,
            multiple_choices,
        })
    };
    let Some(route_policy) = input.route_policy else {
        return bypass(None, CacheBypassReason::Disabled, false);
    };
    if let Some(reason) = caller_bypass_reason(input) {
        return bypass(None, reason, false);
    }
    let policy = route_policy.effective();
    if let Some(reason) = policy_bypass_reason(input, &policy, controls) {
        return bypass(Some(policy), reason, false);
    }
    let Some(doc) = input.document.filter(|d| d.is_valid()) else {
        return bypass(Some(policy), CacheBypassReason::InvalidDocument, false);
    };
    if let Some((reason, multi)) = document_bypass_reason(input, doc) {
        return bypass(Some(policy), reason, multi);
    }
    Ok(CacheEligibility::Eligible { controls, policy })
}

const fn caller_bypass_reason(input: &CacheEligibilityInput<'_>) -> Option<CacheBypassReason> {
    if input.internal_origin {
        Some(CacheBypassReason::InternalOrigin)
    } else if input.forbid_response_cache {
        Some(CacheBypassReason::PolicyForbidden)
    } else if input.has_task_capability {
        Some(CacheBypassReason::TaskCapability)
    } else if input.has_caller_credential {
        Some(CacheBypassReason::CallerCredential)
    } else if input.provider_state_enabled {
        Some(CacheBypassReason::ProviderState)
    } else if input.has_retained_resources {
        Some(CacheBypassReason::RetainedResources)
    } else if input.has_continuation {
        Some(CacheBypassReason::Continuation)
    } else {
        None
    }
}

fn policy_bypass_reason(
    input: &CacheEligibilityInput<'_>,
    policy: &Policy,
    controls: Controls,
) -> Option<CacheBypassReason> {
    if !policy.operations.iter().any(|op| op == input.operation) {
        return Some(CacheBypassReason::OperationNotConfigured);
    }
    if input.streaming && policy.streaming != "replay" {
        return Some(CacheBypassReason::StreamingBypass);
    }
    if input.attempts_count == 0 {
        return Some(CacheBypassReason::NoAttempts);
    }
    if controls.no_store {
        return Some(CacheBypassReason::NoStore);
    }
    if !input.cache_backend_available {
        return Some(CacheBypassReason::CacheUnavailable);
    }
    if input.has_input_mask_guardrail {
        return Some(CacheBypassReason::InputMaskGuardrail);
    }
    if input.guardrail_blocked {
        return Some(CacheBypassReason::GuardrailBlocked);
    }
    None
}

fn document_bypass_reason(
    input: &CacheEligibilityInput<'_>,
    doc: &Document,
) -> Option<(CacheBypassReason, bool)> {
    let root = doc.root();
    for field in STATEFUL_TOP_LEVEL_FIELDS {
        if let Some(val) = root.lookup(field)
            && val.kind() != Kind::Null
        {
            return Some((CacheBypassReason::StatefulReference, false));
        }
    }
    if cache_retention_requested(doc) {
        return Some((CacheBypassReason::RetentionRequested, false));
    }
    if let Some(is_multi) = non_single_candidate(doc) {
        return Some((CacheBypassReason::MultipleCandidates, is_multi));
    }
    if input.is_responses_family && input.allow_provider_state {
        let explicit_false = root.lookup("store").is_some_and(|v| v.raw() == "false");
        if !explicit_false {
            return Some((CacheBypassReason::ResponsesStoreNotExplicitFalse, false));
        }
    }
    if contains_cache_reference(&root) {
        return Some((CacheBypassReason::MediaOrFileReference, false));
    }
    None
}

pub fn cache_retention_requested(doc: &Document) -> bool {
    let root = doc.root();
    ["store", "background"].iter().any(|field| {
        root.lookup(field)
            .is_some_and(|v| v.raw() != "false" && v.kind() != Kind::Null)
    })
}

pub fn non_single_candidate(doc: &Document) -> Option<bool> {
    for ptr in CANDIDATE_COUNT_POINTERS {
        if let Some(val) = doc.lookup(ptr)
            && val.raw() != "1"
        {
            let multiple = val.raw().parse::<i64>().is_ok_and(|n| n > 1);
            return Some(multiple);
        }
    }
    None
}

pub fn contains_cache_reference(value: &Value) -> bool {
    match value.kind() {
        Kind::Object => {
            for member in value.members() {
                if matches!(member.name.as_str(), "candidateCount" | "candidate_count")
                    && member.value.raw() != "1"
                {
                    return true;
                }
                if member.name == "type" && REFERENCE_TYPE_VALUES.contains(&member.value.raw()) {
                    return true;
                }
                if REFERENCE_FIELD_NAMES.contains(&member.name.as_str()) {
                    return true;
                }
                if contains_cache_reference(&member.value) {
                    return true;
                }
            }
            false
        }
        Kind::Array => value.elements().iter().any(contains_cache_reference),
        _ => false,
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SemanticInput {
    pub settings: Vec<u8>,
    pub query: String,
}

pub fn semantic_input(doc: &Document, allow_multiturn: bool) -> Option<SemanticInput> {
    let mut root: Map<String, JsonValue> = serde_json::from_slice(doc.bytes()).ok()?;
    if !allow_multiturn && (root.contains_key("tools") || root.contains_key("functions")) {
        return None;
    }
    let field = if root.contains_key("messages") {
        "messages"
    } else if root.contains_key("input") {
        "input"
    } else {
        "contents"
    };
    if field == "input"
        && let Some(JsonValue::String(scalar)) = root.get(field)
        && !scalar.is_empty()
    {
        let query = scalar.clone();
        root.insert(field.to_owned(), JsonValue::String(String::new()));
        let raw = serde_json::to_vec(&root).ok()?;
        let parsed = parse_json(&raw, Limits::default()).ok()?;
        return Some(SemanticInput {
            settings: encode_document(&parsed),
            query,
        });
    }
    let messages = root.get_mut(field)?.as_array_mut()?;
    if messages.is_empty() {
        return None;
    }
    let last_idx = messages.len() - 1;
    if !allow_multiturn {
        for msg in &messages[..last_idx] {
            let role = msg.as_object()?.get("role")?.as_str()?;
            if role != "system" && role != "developer" {
                return None;
            }
        }
    }
    let last = messages[last_idx].as_object_mut()?;
    if last.get("role").and_then(JsonValue::as_str) != Some("user") {
        return None;
    }
    let content_field = if field == "contents" {
        "parts"
    } else {
        "content"
    };
    let query = extract_and_clear_user_text(last.get_mut(content_field)?)?;
    if query.is_empty() {
        return None;
    }
    let raw = serde_json::to_vec(&root).ok()?;
    let parsed = parse_json(&raw, Limits::default()).ok()?;
    Some(SemanticInput {
        settings: encode_document(&parsed),
        query,
    })
}

fn extract_and_clear_user_text(content: &mut JsonValue) -> Option<String> {
    if let Some(text) = content.as_str() {
        let query = text.to_owned();
        *content = JsonValue::String(String::new());
        return Some(query);
    }
    let blocks = content.as_array_mut()?;
    if blocks.len() != 1 {
        return None;
    }
    let block = blocks[0].as_object_mut()?;
    if let Some(kind) = block.get("type") {
        let kind_str = kind.as_str()?;
        if !kind_str.is_empty() && kind_str != "text" && kind_str != "input_text" {
            return None;
        }
    }
    let text = block.get("text")?.as_str()?.to_owned();
    block.insert("text".to_owned(), JsonValue::String(String::new()));
    Some(text)
}

pub fn resolve_scope(policy_scope: &str, project_id: &str, route_id: &str, key_id: &str) -> String {
    match policy_scope {
        "project" => project_id.to_owned(),
        "route" => route_id.to_owned(),
        _ => key_id.to_owned(),
    }
}

pub fn sha256_hex(bytes: &[u8]) -> String {
    hex::encode(Sha256::digest(bytes))
}

pub fn prompt_cache_key(project: &str, key_id: &str, session: &str) -> String {
    let raw = serde_json::to_vec(&["olp-provider-prompt-cache-v1", project, key_id, session])
        .unwrap_or_default();
    sha256_hex(&raw)
}

#[derive(Debug, Clone, Copy)]
#[allow(clippy::struct_excessive_bools)] // response storability checklist from completed attempt
pub struct ResponseStorability {
    pub status: u16,
    pub is_success: bool,
    pub target_matches: bool,
    pub usage_complete: bool,
    pub has_usage: bool,
    pub is_moderation: bool,
    pub has_payload: bool,
}

pub const fn is_storable_response(check: &ResponseStorability, controls: &Controls) -> bool {
    !controls.no_store
        && check.status >= 200
        && check.status < 300
        && check.is_success
        && check.target_matches
        && check.usage_complete
        && (check.has_usage || check.is_moderation)
        && check.has_payload
}

pub const fn frame_fits_max_entry(
    accumulated_bytes: usize,
    frame_count_after: usize,
    max_entry_bytes: usize,
) -> bool {
    accumulated_bytes.saturating_add(32_usize.saturating_mul(frame_count_after)) <= max_entry_bytes
}

pub fn response_headers(
    result: CacheResult,
    admitted: bool,
    age_seconds: i64,
) -> Vec<(&'static str, String)> {
    let mut headers = Vec::with_capacity(2);
    headers.push(("X-OLP-Cache", result.as_header_value().to_owned()));
    if admitted {
        headers.push(("Age", age_seconds.max(0).to_string()));
    }
    headers
}
