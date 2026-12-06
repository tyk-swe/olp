use std::collections::{BTreeMap, BTreeSet};

use chrono::{DateTime, Utc};
use olp_domain::oif::{Kind, OifDocument, Value as OifValue};
use olp_domain::retained::Endpoint;
use olp_usage::{AttemptUsage, UsageEvidence, UsageQuantities};
use serde_json::{Map, Value};

use crate::retained::observation::{
    RetainedEvidenceLine, RetainedObservation, lookup_path, meta_str, parse_oif_count,
    parse_oif_count_field, parse_oif_time, parse_rfc3339, retained_file_metadata_fields,
    retained_state, retained_terminal, valid_retained_container_memory_tier,
};
use crate::retained::{KIND_FILE, METADATA_LIMIT, Resource, ResourceError, STATE_DELETED};

pub fn enrich_retained(
    resource: &Resource,
    endpoint: &Endpoint,
    source: &OifDocument,
    now: DateTime<Utc>,
) -> Result<Resource, ResourceError> {
    if source.root().kind() != Kind::Object {
        return Err(ResourceError::ContractUnavailable);
    }
    let mut meta = match &resource.metadata {
        Value::Object(map) => map.clone(),
        Value::Null => Map::new(),
        _ => return Err(ResourceError::ContractUnavailable),
    };
    let root = source.root();
    enrich_timestamps(&resource.kind, &root, &mut meta)?;
    if resource.kind == KIND_FILE {
        for &name in retained_file_metadata_fields() {
            if let Some(val) = root.lookup(name) {
                let parsed: Value = serde_json::from_str(val.raw())?;
                meta.insert(name.to_owned(), parsed);
            }
        }
    }
    let mut next = enrich_status(resource, &root, now, &mut meta);
    next = enrich_meter(next, endpoint, &root, &mut meta)?;
    let next_meta = Value::Object(meta);
    if serde_json::to_vec(&next_meta)?.len() > METADATA_LIMIT {
        return Err(ResourceError::MetadataTooLarge);
    }
    next.metadata = next_meta;
    Ok(next)
}

pub(crate) fn observe_training(
    kind: &str,
    root: &OifValue,
    model: &str,
    start: DateTime<Utc>,
    end: DateTime<Utc>,
    mut base: RetainedObservation,
) -> Result<RetainedObservation, ResourceError> {
    let field = if kind == "vertex_tuning_job" {
        lookup_path(
            root.clone(),
            &[
                "tuningDataStats",
                "supervisedTuningDataStats",
                "totalBillableTokenCount",
            ],
        )
    } else {
        root.lookup("trained_tokens")
    };
    let Some(val) = field.filter(|v| !matches!(v.kind(), Kind::Null | Kind::Absent)) else {
        return Ok(base);
    };
    let tokens = parse_oif_count(&val)?;
    base.lines.push(RetainedEvidenceLine {
        component: "training".to_owned(),
        model: model.to_owned(),
        memory_tier: String::new(),
        start,
        end,
        usage: AttemptUsage {
            quantities: UsageQuantities {
                training_tokens: Some(tokens),
                ..UsageQuantities::default()
            },
            evidence: UsageEvidence::ObservedComplete,
            deferred: true,
        },
    });
    base.coverage_complete = true;
    Ok(base)
}

pub(crate) fn observe_eval_run(
    resource: &Resource,
    root: &OifValue,
    models: &[String],
    start: DateTime<Utc>,
    end: DateTime<Utc>,
    mut base: RetainedObservation,
) -> Result<RetainedObservation, ResourceError> {
    let Some(per_model) = root.lookup("per_model_usage") else {
        return Ok(base);
    };
    if per_model.kind() == Kind::Null {
        return Ok(base);
    }
    if per_model.kind() != Kind::Array {
        return Err(ResourceError::ContractUnavailable);
    }
    let serving_models: BTreeMap<String, String> = resource
        .metadata
        .get("serving_models")
        .map(|v| serde_json::from_value(v.clone()))
        .transpose()?
        .unwrap_or_default();
    let mut seen = BTreeSet::new();
    for item in per_model.elements() {
        let name = resolve_eval_model(&item, &serving_models)?;
        if !models.contains(&name) || !seen.insert(name.clone()) {
            return Err(ResourceError::InvalidRetainedMetadata(
                "evaluation usage names an unpinned or duplicate model".to_owned(),
            ));
        }
        let input = parse_oif_count_field(&item, "prompt_tokens")?;
        let output = parse_oif_count_field(&item, "completion_tokens")?;
        let cached = parse_oif_count_field(&item, "cached_tokens")?;
        let total = parse_oif_count_field(&item, "total_tokens")?;
        let invocations = parse_oif_count_field(&item, "invocation_count")?;
        if cached > input || input.checked_add(output) != Some(total) {
            return Err(ResourceError::ContractUnavailable);
        }
        base.lines.push(RetainedEvidenceLine {
            component: "generation".to_owned(),
            model: name,
            memory_tier: String::new(),
            start,
            end,
            usage: AttemptUsage {
                quantities: UsageQuantities {
                    input_tokens: Some(input),
                    output_tokens: Some(output),
                    cached_input_tokens: Some(cached),
                    invocation_count: Some(invocations),
                    ..UsageQuantities::default()
                },
                evidence: UsageEvidence::ObservedComplete,
                deferred: true,
            },
        });
    }
    base.coverage_complete = seen.len() == models.len();
    Ok(base)
}

fn resolve_eval_model(
    item: &OifValue,
    serving_models: &BTreeMap<String, String>,
) -> Result<String, ResourceError> {
    let raw = item
        .lookup("model_name")
        .and_then(|v| v.text())
        .filter(|s| !s.is_empty())
        .ok_or(ResourceError::ContractUnavailable)?;
    if serving_models.is_empty() {
        return Ok(raw);
    }
    let mut logical = String::new();
    for (candidate, native) in serving_models {
        if native != &raw {
            continue;
        }
        if !logical.is_empty() {
            return Err(ResourceError::InvalidRetainedMetadata(
                "evaluation usage has an ambiguous native model binding".to_owned(),
            ));
        }
        logical.clone_from(candidate);
    }
    if logical.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(logical)
}

fn enrich_timestamps(
    kind: &str,
    root: &OifValue,
    meta: &mut Map<String, Value>,
) -> Result<(), ResourceError> {
    let fields = [
        ("created_at", "created_at", true),
        ("finished_at", "finished_at", true),
        ("createTime", "create_time", true),
        ("endTime", "finished_at", true),
        ("updateTime", "update_time", false),
    ];
    for (native, stored, immutable) in fields {
        if kind == KIND_FILE && native == "created_at" {
            continue;
        }
        let Some(val) = root.lookup(native) else {
            continue;
        };
        if val.kind() == Kind::Null {
            continue;
        }
        let formatted = parse_oif_time(&val)?.to_rfc3339();
        if immutable
            && let Some(existing) = meta.get(stored)
            && existing.as_str() != Some(formatted.as_str())
        {
            return Err(ResourceError::InvalidRetainedMetadata(
                "immutable retained creation time changed".to_owned(),
            ));
        }
        meta.insert(stored.to_owned(), Value::String(formatted));
    }
    Ok(())
}

fn enrich_status(
    resource: &Resource,
    root: &OifValue,
    now: DateTime<Utc>,
    meta: &mut Map<String, Value>,
) -> Resource {
    let mut next = resource.clone();
    let mut state = retained_state(root);
    if state.is_empty() {
        return next;
    }
    let previous = meta
        .get("native_status")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_owned();
    if retained_terminal(&next.kind, &previous) && !retained_terminal(&next.kind, &state) {
        state = previous;
    }
    if next.kind != KIND_FILE
        && !matches!(
            next.state.as_str(),
            STATE_DELETED | "submitting" | "submission_unknown"
        )
    {
        next.state.clone_from(&state);
    }
    meta.insert("native_status".to_owned(), Value::String(state.clone()));
    if retained_terminal(&next.kind, &state) && !meta.contains_key("terminal_observed_at") {
        meta.insert(
            "terminal_observed_at".to_owned(),
            Value::String(now.to_rfc3339()),
        );
    }
    next
}

fn enrich_meter(
    mut resource: Resource,
    endpoint: &Endpoint,
    root: &OifValue,
    meta: &mut Map<String, Value>,
) -> Result<Resource, ResourceError> {
    match resource.kind.as_str() {
        "context_cache" if endpoint.action != "delete" => {
            let model = root
                .lookup("model")
                .and_then(|v| v.text())
                .filter(|s| !s.is_empty())
                .ok_or_else(|| {
                    ResourceError::InvalidRetainedMetadata(
                        "cache model does not match the admitted model".to_owned(),
                    )
                })?;
            let pinned = meta
                .get("serving_model")
                .and_then(Value::as_str)
                .filter(|s| !s.is_empty())
                .or_else(|| meta.get("upstream_model").and_then(Value::as_str))
                .unwrap_or_default();
            if model.trim_start_matches("models/") != pinned.trim_start_matches("models/") {
                return Err(ResourceError::InvalidRetainedMetadata(
                    "cache model does not match the admitted model".to_owned(),
                ));
            }
            let tokens = lookup_path(root.clone(), &["usageMetadata", "totalTokenCount"])
                .ok_or_else(|| {
                    ResourceError::InvalidRetainedMetadata(
                        "cache response is missing authoritative token usage".to_owned(),
                    )
                })
                .and_then(|v| parse_oif_count(&v))?;
            if let Some(prior) = meta.get("total_token_count")
                && prior.as_i64() != Some(tokens)
            {
                return Err(ResourceError::InvalidRetainedMetadata(
                    "immutable cache quantity changed".to_owned(),
                ));
            }
            let expiry = root
                .lookup("expireTime")
                .ok_or_else(|| {
                    ResourceError::InvalidRetainedMetadata(
                        "cache response is missing authoritative expiration".to_owned(),
                    )
                })
                .and_then(|v| parse_oif_time(&v))?;
            resource.expires_at = Some(expiry);
            meta.insert("model".to_owned(), Value::String(model));
            meta.insert("total_token_count".to_owned(), Value::from(tokens));
            meta.insert("expires_at".to_owned(), Value::String(expiry.to_rfc3339()));
        }
        "vector_store" => {
            if let Some(val) = root.lookup("usage_bytes")
                && val.kind() != Kind::Null
            {
                let bytes = parse_oif_count(&val)?;
                meta.insert("usage_bytes".to_owned(), Value::from(bytes));
            }
            if let Some(val) = root.lookup("expires_at") {
                if val.kind() == Kind::Null {
                    resource.expires_at = None;
                    meta.insert("expires_at".to_owned(), Value::Null);
                } else {
                    let expiry = parse_oif_time(&val)?;
                    resource.expires_at = Some(expiry);
                    meta.insert("expires_at".to_owned(), Value::String(expiry.to_rfc3339()));
                }
            }
        }
        "container" => {
            if let Some(tier) = root
                .lookup("memory_limit")
                .and_then(|v| v.text())
                .filter(|s| !s.is_empty())
            {
                if !valid_retained_container_memory_tier(&tier) {
                    return Err(ResourceError::ContractUnavailable);
                }
                if let Some(existing) = meta.get("memory_tier")
                    && existing.as_str() != Some(tier.as_str())
                {
                    return Err(ResourceError::InvalidRetainedMetadata(
                        "container memory tier differs from its admitted tier".to_owned(),
                    ));
                }
                meta.insert("memory_tier".to_owned(), Value::String(tier));
            }
        }
        _ => {}
    }
    Ok(resource)
}

pub(crate) struct EvidenceContext {
    pub(crate) start: DateTime<Utc>,
    pub(crate) end: DateTime<Utc>,
    pub(crate) model: String,
    pub(crate) models: Vec<String>,
}

pub(crate) fn retained_evidence_context(
    resource: &Resource,
) -> Result<EvidenceContext, ResourceError> {
    let model = meta_str(&resource.metadata, "upstream_model")?;
    if model.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    let models: Vec<String> = resource
        .metadata
        .get("authorized_models")
        .map(|v| serde_json::from_value(v.clone()))
        .transpose()?
        .unwrap_or_default();
    let mut start = resource.created_at;
    for key in ["created_at", "create_time"] {
        let raw = meta_str(&resource.metadata, key)?;
        if !raw.is_empty() {
            start = parse_rfc3339(&raw)?;
        }
    }
    let finished_raw = meta_str(&resource.metadata, "finished_at")?;
    let observed_raw = meta_str(&resource.metadata, "terminal_observed_at")?;
    let primary = if finished_raw.is_empty() {
        &observed_raw
    } else {
        &finished_raw
    };
    if primary.is_empty() {
        return Err(ResourceError::ContractUnavailable);
    }
    let mut end = parse_rfc3339(primary)?;
    if end <= start && !observed_raw.is_empty() {
        let obs = parse_rfc3339(&observed_raw)?;
        if obs > start {
            end = obs;
        }
    }
    if end <= start {
        return Err(ResourceError::ContractUnavailable);
    }
    Ok(EvidenceContext {
        start,
        end,
        model,
        models,
    })
}
