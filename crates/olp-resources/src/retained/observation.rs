use std::collections::BTreeMap;

use chrono::{DateTime, SubsecRound, Utc};
use olp_domain::oif::{Kind, OifDocument, Value as OifValue};
use olp_domain::retained::Endpoint;
use olp_usage::{AttemptUsage, Event, UsageEvidence, UsageQuantities, consistent_usage};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::retained::enrichment::{observe_eval_run, observe_training, retained_evidence_context};
use crate::retained::{Resource, ResourceError};
use crate::util::sha256_hex;

pub use crate::retained::enrichment::enrich_retained;

pub const DEFAULT_RETAINED_CONTAINER_MEMORY_TIER: &str = "1g";
pub const RETAINED_SUBMISSION_MARKER_FIELD: &str = "olp_submission_id";

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetainedEvidenceLine {
    pub component: String,
    pub model: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub memory_tier: String,
    pub start: DateTime<Utc>,
    pub end: DateTime<Utc>,
    pub usage: AttemptUsage,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetainedObservation {
    #[serde(default)]
    pub lines: Vec<RetainedEvidenceLine>,
    #[serde(default)]
    pub remote_terminated: bool,
    #[serde(default)]
    pub coverage_complete: bool,
    pub observed_at: DateTime<Utc>,
}

pub fn valid_retained_container_memory_tier(tier: &str) -> bool {
    matches!(
        tier,
        DEFAULT_RETAINED_CONTAINER_MEMORY_TIER | "4g" | "16g" | "64g"
    )
}

pub const fn retained_file_metadata_fields() -> &'static [&'static str] {
    &[
        "object",
        "purpose",
        "filename",
        "bytes",
        "status",
        "status_details",
        "expires_at",
        "created_at",
    ]
}

pub fn retained_component(operation: &str) -> &'static str {
    match operation {
        "fine_tuning" => "training",
        "eval" => "generation",
        "context_cache" => "cache_storage",
        "vector_store" => "storage",
        "container" => "container",
        _ => "",
    }
}

pub fn retained_deletion_terminates(kind: &str) -> bool {
    matches!(kind, "vector_store" | "container" | "context_cache")
}

pub fn retained_terminal(kind: &str, state: &str) -> bool {
    match kind {
        "fine_tuning_job" => matches!(state, "succeeded" | "failed" | "cancelled"),
        "vertex_tuning_job" => matches!(
            state,
            "JOB_STATE_SUCCEEDED"
                | "JOB_STATE_FAILED"
                | "JOB_STATE_CANCELLED"
                | "JOB_STATE_EXPIRED"
        ),
        "eval_run" => matches!(state, "completed" | "failed" | "canceled" | "cancelled"),
        "context_cache" | "vector_store" | "container" => {
            matches!(state, "expired" | "deleted")
        }
        _ => false,
    }
}

pub fn observe_retained(
    resource: &Resource,
    endpoint: &Endpoint,
    source: &OifDocument,
    now: DateTime<Utc>,
) -> Result<RetainedObservation, ResourceError> {
    if source.root().kind() != Kind::Object {
        return Err(ResourceError::ContractUnavailable);
    }
    let mut out = RetainedObservation {
        lines: Vec::new(),
        remote_terminated: false,
        coverage_complete: false,
        observed_at: now,
    };
    let root = source.root();
    if endpoint.action == "delete" && retained_deletion_terminates(&resource.kind) {
        out.remote_terminated = true;
        return Ok(out);
    }
    let state = retained_state(&root);
    out.remote_terminated = retained_terminal(&resource.kind, &state);
    if resource.kind == "vector_store"
        && state == "expired"
        && let Some(exp) = resource.expires_at
    {
        out.observed_at = exp;
    }
    if !out.remote_terminated
        || !matches!(
            resource.kind.as_str(),
            "fine_tuning_job" | "vertex_tuning_job" | "eval_run"
        )
    {
        return Ok(out);
    }
    let ctx = retained_evidence_context(resource)?;
    out.observed_at = ctx.end;
    if resource.kind == "eval_run" {
        return observe_eval_run(resource, &root, &ctx.models, ctx.start, ctx.end, out);
    }
    observe_training(&resource.kind, &root, &ctx.model, ctx.start, ctx.end, out)
}

pub fn observe_retained_expiry(
    resource: &Resource,
    now: DateTime<Utc>,
    remote_not_found: bool,
) -> Result<RetainedObservation, ResourceError> {
    let mut out = RetainedObservation {
        lines: Vec::new(),
        remote_terminated: false,
        coverage_complete: false,
        observed_at: now,
    };
    let Some(res_expires) = resource.expires_at else {
        return Ok(out);
    };
    if resource.kind != "context_cache" || !remote_not_found || now < res_expires {
        return Ok(out);
    }
    let model = meta_str(&resource.metadata, "upstream_model")?;
    let tokens = resource
        .metadata
        .get("total_token_count")
        .and_then(Value::as_i64)
        .filter(|&v| v >= 0)
        .ok_or(ResourceError::ContractUnavailable)?;
    let start = parse_rfc3339(&meta_str(&resource.metadata, "create_time")?)?;
    let end = parse_rfc3339(&meta_str(&resource.metadata, "expires_at")?)?;
    if model.is_empty() || end.trunc_subsecs(6) != res_expires.trunc_subsecs(6) || end <= start {
        return Err(ResourceError::ContractUnavailable);
    }
    if now < end {
        return Ok(out);
    }
    let delta = end - start;
    let nanos = i128::from(delta.num_seconds()) * 1_000_000_000 + i128::from(delta.subsec_nanos());
    let token_nanos = nanos.saturating_mul(i128::from(tokens));
    let scaled = Decimal::from_i128_with_scale(token_nanos, 9).normalize();
    let quantity = scaled.to_string();
    out.lines.push(RetainedEvidenceLine {
        component: "cache_storage".to_owned(),
        model,
        memory_tier: String::new(),
        start,
        end,
        usage: AttemptUsage {
            quantities: UsageQuantities {
                cache_token_seconds: Some(quantity),
                ..UsageQuantities::default()
            },
            evidence: UsageEvidence::ObservedComplete,
            deferred: true,
        },
    });
    out.remote_terminated = true;
    out.coverage_complete = true;
    out.observed_at = end;
    Ok(out)
}

pub fn normalize_retained_evidence(
    line: &RetainedEvidenceLine,
) -> Result<RetainedEvidenceLine, ResourceError> {
    if line.model.is_empty() || line.model.len() > 512 {
        return Err(ResourceError::ContractUnavailable);
    }
    let start = line.start.trunc_subsecs(6);
    let end = line.end.trunc_subsecs(6);
    if end <= start {
        return Err(ResourceError::ContractUnavailable);
    }
    validate_evidence_component(&line.component, &line.memory_tier, &line.usage)?;
    let mut quantities = line.usage.quantities.clone();
    if let Some(ref raw) = quantities.storage_byte_seconds {
        quantities.storage_byte_seconds = Some(normalize_exact_quantity(raw)?);
    }
    if let Some(ref raw) = quantities.cache_token_seconds {
        quantities.cache_token_seconds = Some(normalize_exact_quantity(raw)?);
    }
    let usage = AttemptUsage {
        quantities,
        evidence: UsageEvidence::ObservedComplete,
        deferred: true,
    };
    if !consistent_usage(&usage) {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(RetainedEvidenceLine {
        component: line.component.clone(),
        model: line.model.clone(),
        memory_tier: line.memory_tier.clone(),
        start,
        end,
        usage,
    })
}

pub fn normalize_retained_lines(
    lines: &[RetainedEvidenceLine],
    component: &str,
    tier: &str,
    templates: &BTreeMap<String, Event>,
) -> Result<Vec<RetainedEvidenceLine>, ResourceError> {
    let mut normalized = Vec::with_capacity(lines.len());
    for line in lines {
        if line.component != component
            || (line.component == "container" && line.memory_tier != tier)
        {
            return Err(ResourceError::ContractUnavailable);
        }
        let item = normalize_retained_evidence(line)?;
        if !templates.contains_key(&item.model) {
            return Err(ResourceError::ContractUnavailable);
        }
        normalized.push(item);
    }
    normalized.sort_by(compare_evidence_lines);
    Ok(normalized)
}

pub fn retained_observation_digest(
    observation: &RetainedObservation,
) -> Result<String, ResourceError> {
    #[derive(Serialize)]
    struct Canonical<'a> {
        lines: &'a [RetainedEvidenceLine],
        remote_terminated: bool,
        coverage_complete: bool,
    }
    let mut lines: Vec<RetainedEvidenceLine> = observation
        .lines
        .iter()
        .map(|l| normalize_retained_evidence(l).unwrap_or_else(|_| l.clone()))
        .collect();
    lines.sort_by(compare_evidence_lines);
    let data = serde_json::to_vec(&Canonical {
        lines: &lines,
        remote_terminated: observation.remote_terminated,
        coverage_complete: observation.coverage_complete,
    })?;
    Ok(sha256_hex(&data))
}

pub(crate) fn lookup_path(root: OifValue, path: &[&str]) -> Option<OifValue> {
    let mut cur = root;
    for &seg in path {
        cur = cur.lookup(seg)?;
    }
    Some(cur)
}

pub(crate) fn retained_state(root: &OifValue) -> String {
    root.lookup("status")
        .and_then(|v| v.text())
        .filter(|s| !s.is_empty())
        .or_else(|| {
            root.lookup("state")
                .and_then(|v| v.text())
                .filter(|s| !s.is_empty())
        })
        .unwrap_or_default()
}

pub(crate) fn parse_oif_count_field(root: &OifValue, key: &str) -> Result<i64, ResourceError> {
    let val = root.lookup(key).ok_or(ResourceError::ContractUnavailable)?;
    parse_oif_count(&val)
}

pub(crate) fn parse_oif_count(value: &OifValue) -> Result<i64, ResourceError> {
    let text = value.text();
    let raw = text.as_deref().unwrap_or_else(|| value.raw());
    let parsed: i64 = raw
        .parse()
        .map_err(|_| ResourceError::ContractUnavailable)?;
    if parsed < 0 {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(parsed)
}

pub(crate) fn parse_oif_time(value: &OifValue) -> Result<DateTime<Utc>, ResourceError> {
    if let Some(raw) = value.text()
        && let Ok(parsed) = DateTime::parse_from_rfc3339(&raw)
    {
        return Ok(parsed.with_timezone(&Utc));
    }
    let seconds = parse_oif_count(value)?;
    if seconds == 0 {
        return Err(ResourceError::ContractUnavailable);
    }
    DateTime::from_timestamp(seconds, 0).ok_or(ResourceError::ContractUnavailable)
}

pub(crate) fn parse_rfc3339(raw: &str) -> Result<DateTime<Utc>, ResourceError> {
    DateTime::parse_from_rfc3339(raw)
        .map(|dt| dt.with_timezone(&Utc))
        .map_err(|_| ResourceError::ContractUnavailable)
}

pub(crate) fn meta_str(meta: &Value, key: &str) -> Result<String, ResourceError> {
    match meta.get(key) {
        None | Some(Value::Null) => Ok(String::new()),
        Some(Value::String(s)) => Ok(s.clone()),
        Some(_) => Err(ResourceError::ContractUnavailable),
    }
}

fn compare_evidence_lines(
    a: &RetainedEvidenceLine,
    b: &RetainedEvidenceLine,
) -> std::cmp::Ordering {
    a.component
        .cmp(&b.component)
        .then_with(|| a.model.cmp(&b.model))
        .then_with(|| a.memory_tier.cmp(&b.memory_tier))
        .then_with(|| a.start.cmp(&b.start))
        .then_with(|| a.end.cmp(&b.end))
}

fn validate_evidence_component(
    component: &str,
    tier: &str,
    usage: &AttemptUsage,
) -> Result<(), ResourceError> {
    let q = &usage.quantities;
    if q.media_units.is_some() || q.batch {
        return Err(ResourceError::ContractUnavailable);
    }
    if component != "generation" && q.invocation_count.is_some() {
        return Err(ResourceError::ContractUnavailable);
    }
    if component != "container" && !tier.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    let dims = [
        ("training", q.training_tokens.is_some()),
        ("storage", q.storage_byte_seconds.is_some()),
        ("cache_storage", q.cache_token_seconds.is_some()),
        ("container", !q.container_sessions.is_empty()),
        (
            "generation",
            q.input_tokens.is_some() || q.output_tokens.is_some() || !q.tool_calls.is_empty(),
        ),
    ];
    let mut active = "";
    for (name, present) in dims {
        if !present {
            continue;
        }
        if !active.is_empty() {
            return Err(ResourceError::ContractUnavailable);
        }
        active = name;
    }
    if active != component {
        return Err(ResourceError::ContractUnavailable);
    }
    match component {
        "training" => {
            if q.training_tokens.is_none_or(|v| v < 0) {
                return Err(ResourceError::ContractUnavailable);
            }
            Ok(())
        }
        "storage" | "cache_storage" => Ok(()),
        "container" => {
            let count = q.container_sessions.get(tier).copied();
            if tier.is_empty() || q.container_sessions.len() != 1 || count.is_none_or(|c| c < 0) {
                return Err(ResourceError::ContractUnavailable);
            }
            Ok(())
        }
        "generation" => {
            if q.input_tokens.is_none()
                || q.output_tokens.is_none()
                || q.cached_input_tokens.is_none()
                || q.invocation_count.is_none()
            {
                return Err(ResourceError::ContractUnavailable);
            }
            Ok(())
        }
        _ => Err(ResourceError::ContractUnavailable),
    }
}

fn normalize_exact_quantity(value: &str) -> Result<String, ResourceError> {
    if value.is_empty()
        || value.len() > 128
        || !value.bytes().all(|b| b == b'.' || b.is_ascii_digit())
    {
        return Err(ResourceError::ContractUnavailable);
    }
    let parsed: Decimal = value
        .parse()
        .map_err(|_| ResourceError::ContractUnavailable)?;
    if parsed.is_sign_negative() {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(parsed.normalize().to_string())
}
