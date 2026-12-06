use chrono::{DateTime, Utc};
use olp_domain::guardrail::{Evidence as GuardrailEvidence, validate_evidence};
use olp_domain::ids;
use serde::Deserialize;
use serde_json::value::RawValue;
use uuid::Uuid;

use super::validate::{
    check_estimate, parse_wire_decimal, validate_cache_evidence, validate_credential_source,
    validate_execution_ref, validate_interaction, validate_prompt_ref,
};
use super::wire::WireUsage;
use super::{
    Attempt, Baseline, CacheEvidence, EstimateProvenance, EventError, ExecutionReference,
    InputEstimate, InteractionEvidence, MAX_ATTEMPT_BUDGETS, PromptReference, RouteLeg, Routing,
};

#[derive(Deserialize)]
pub(crate) struct WireAttempt {
    #[serde(default)]
    execution: Option<ExecutionReference>,
    #[serde(default)]
    guardrail_decisions: Vec<GuardrailEvidence>,
    #[serde(default)]
    routing: Option<WireRouting>,
    id: Option<String>,
    ordinal: Option<u16>,
    provider_id: Option<String>,
    #[serde(default)]
    provider_request_id: String,
    upstream_model: Option<String>,
    started_at: Option<DateTime<Utc>>,
    completed_at: Option<DateTime<Utc>>,
    #[serde(default)]
    status_code: Option<u16>,
    #[serde(default)]
    error_class: Option<String>,
    committed: Option<bool>,
    latency_ms: Option<u64>,
    #[serde(default)]
    first_byte_ms: Option<u64>,
    #[serde(default)]
    usage: Option<WireUsage>,
    #[serde(default)]
    estimated_input_tokens: Option<i64>,
    #[serde(default)]
    estimate_provenance: Option<String>,
    #[serde(default)]
    model_family: Option<String>,
}

#[derive(Deserialize)]
pub(crate) struct WireRouting {
    #[serde(default)]
    prompt: Option<PromptReference>,
    #[serde(default)]
    cache: Option<CacheEvidence>,
    #[serde(default)]
    budget_exempt: bool,
    #[serde(default)]
    credential_source: String,
    #[serde(default)]
    interaction: Option<InteractionEvidence>,
    #[serde(default)]
    policy: Option<Box<RawValue>>,
    #[serde(default)]
    mode: Option<String>,
    #[serde(default)]
    first_output_ms: Option<u64>,
    #[serde(default)]
    streamed_output_tokens: Option<u64>,
    #[serde(default)]
    credential_slot_id: Option<String>,
    #[serde(default)]
    credential_version_id: Option<String>,
    provider_revision_id: Option<String>,
    #[serde(default)]
    pricing_revision_id: Option<String>,
    #[serde(default)]
    leg: Option<RouteLeg>,
    #[serde(default)]
    selector: Option<String>,
    #[serde(default)]
    retry: Option<i32>,
    #[serde(default)]
    budgets: Vec<String>,
    #[serde(default)]
    baseline: Option<Baseline>,
}

impl WireAttempt {
    pub(crate) fn decode(self) -> Result<Attempt, EventError> {
        validate_execution_ref(self.execution.as_ref()).map_err(EventError::Decode)?;
        validate_evidence(&self.guardrail_decisions)
            .map_err(|err| EventError::Decode(err.to_string()))?;
        let routing = self.routing.map(WireRouting::decode).transpose()?;
        let id = required_uuid("id", self.id.as_deref())?;
        let ordinal = i32::from(required_field("ordinal", self.ordinal)?);
        let provider_id = required_uuid("provider_id", self.provider_id.as_deref())?;
        let upstream_model = required_field("upstream_model", self.upstream_model)?;
        let started_at = required_field("started_at", self.started_at)?;
        let completed_at = required_field("completed_at", self.completed_at)?;
        let committed = required_field("committed", self.committed)?;
        let latency_ms = required_ms("latency_ms", self.latency_ms)?;
        let first_byte_ms = optional_ms("first_byte_ms", self.first_byte_ms)?;
        let usage = self.usage.map(WireUsage::decode).transpose()?;
        let provenance_str = self.estimate_provenance.as_deref().unwrap_or("");
        let has_provenance = !provenance_str.is_empty();
        if self.estimated_input_tokens.is_some() != has_provenance {
            return Err(EventError::Decode(
                "request metadata input estimate and its provenance must appear together"
                    .to_owned(),
            ));
        }
        let input_estimate = if has_provenance {
            let provenance = match provenance_str {
                "tokenizer" => EstimateProvenance::Tokenizer,
                "calibrated" => EstimateProvenance::Calibrated,
                "heuristic" => EstimateProvenance::Heuristic,
                _ => {
                    return Err(EventError::Decode(
                        "request metadata estimate provenance is unknown".to_owned(),
                    ));
                }
            };
            Some(InputEstimate {
                tokens: self.estimated_input_tokens.unwrap_or(0),
                provenance,
            })
        } else {
            None
        };
        let model_family = self.model_family.unwrap_or_default();
        check_estimate(input_estimate.as_ref(), &model_family)
            .map_err(|msg| EventError::Decode(format!("request metadata {msg}")))?;
        Ok(Attempt {
            execution: self.execution,
            guardrail_decisions: self.guardrail_decisions,
            routing,
            id,
            ordinal,
            provider_id,
            provider_request_id: self.provider_request_id,
            upstream_model,
            started_at,
            completed_at,
            status_code: self.status_code.map(i32::from),
            error_class: self.error_class,
            committed,
            latency_ms,
            first_byte_ms,
            usage,
            input_estimate,
            model_family,
        })
    }
}

impl WireRouting {
    fn decode(self) -> Result<Routing, EventError> {
        validate_prompt_ref(self.prompt.as_ref()).map_err(EventError::Decode)?;
        validate_interaction(self.interaction.as_ref()).map_err(EventError::Decode)?;
        validate_cache_evidence(self.cache.as_ref()).map_err(EventError::Decode)?;
        let first_output_ms = optional_ms("routing.first_output_ms", self.first_output_ms)?;
        let streamed_output_tokens = self
            .streamed_output_tokens
            .map(|raw| {
                i64::try_from(raw).map_err(|_| {
                    EventError::Decode("routing.streamed_output_tokens is out of range".to_owned())
                })
            })
            .transpose()?;
        let credential_slot_id =
            optional_uuid("routing.credential_slot_id", self.credential_slot_id)?;
        let credential_version_id =
            optional_uuid("routing.credential_version_id", self.credential_version_id)?;
        let provider_revision_id = required_uuid(
            "routing.provider_revision_id",
            self.provider_revision_id.as_deref(),
        )?;
        let pricing_revision_id =
            optional_uuid("routing.pricing_revision_id", self.pricing_revision_id)?;
        if let Some(ref leg) = self.leg {
            if !ids::valid_route_slug(&leg.route) {
                return Err(EventError::Decode("routing.leg is malformed".to_owned()));
            }
            let _ = required_uuid("routing.leg.revision_id", Some(leg.revision_id.as_str()))?;
        }
        if let Some(ref selector) = self.selector
            && !ids::valid_selector_id(selector)
        {
            return Err(EventError::Decode(
                "routing.selector is malformed".to_owned(),
            ));
        }
        if let Some(retry) = self.retry
            && retry < 1
        {
            return Err(EventError::Decode(
                "routing.retry is out of range".to_owned(),
            ));
        }
        if self.budgets.len() > MAX_ATTEMPT_BUDGETS {
            return Err(EventError::Decode(
                "routing.budgets names too many caps".to_owned(),
            ));
        }
        for owner in &self.budgets {
            let _ = required_uuid("routing.budgets", Some(owner.as_str()))?;
        }
        if let Some(ref baseline) = self.baseline {
            if self.selector.is_none()
                || baseline.upstream_model.is_empty()
                || baseline.upstream_model.len() > 512
            {
                return Err(EventError::Decode(
                    "routing.baseline is malformed".to_owned(),
                ));
            }
            let _ = required_uuid(
                "routing.baseline.provider_id",
                Some(baseline.provider_id.as_str()),
            )?;
        }
        let routing = Routing {
            prompt: self.prompt,
            cache: self.cache,
            budget_exempt: self.budget_exempt,
            credential_source: self.credential_source,
            interaction: self.interaction,
            policy: self.policy,
            mode: self.mode,
            first_output_ms,
            streamed_output_tokens,
            credential_slot_id,
            credential_version_id,
            provider_revision_id,
            pricing_revision_id,
            leg: self.leg,
            selector: self.selector,
            retry: self.retry,
            budgets: self.budgets,
            baseline: self.baseline,
        };
        validate_credential_source(&routing).map_err(EventError::Decode)?;
        Ok(routing)
    }
}

pub(crate) fn required_field<T>(field: &str, value: Option<T>) -> Result<T, EventError> {
    value.ok_or_else(|| EventError::Decode(format!("request metadata field {field} is missing")))
}

pub(crate) fn required_uuid(field: &str, value: Option<&str>) -> Result<String, EventError> {
    let text = required_field(field, value)?;
    Uuid::parse_str(text)
        .map(|id| id.to_string())
        .map_err(|_| EventError::Decode(format!("request metadata field {field} is not a uuid")))
}

pub(crate) fn optional_uuid(
    field: &str,
    value: Option<String>,
) -> Result<Option<String>, EventError> {
    value
        .map(|raw| required_uuid(field, Some(raw.as_str())))
        .transpose()
}

pub(crate) fn required_label(
    field: &str,
    value: Option<String>,
    allowed: &[&str],
) -> Result<String, EventError> {
    let label = required_field(field, value)?;
    if !allowed.contains(&label.as_str()) {
        return Err(EventError::Decode(format!(
            "request metadata field {field} has unknown value"
        )));
    }
    Ok(label)
}

pub(crate) fn required_ms(field: &str, value: Option<u64>) -> Result<i64, EventError> {
    let raw = required_field(field, value)?;
    i64::try_from(raw)
        .map_err(|_| EventError::Decode(format!("request metadata field {field} is out of range")))
}

pub(crate) fn optional_ms(field: &str, value: Option<u64>) -> Result<Option<i64>, EventError> {
    value.map(|v| required_ms(field, Some(v))).transpose()
}

pub(crate) fn optional_decimal(
    field: &str,
    value: Option<String>,
) -> Result<Option<String>, EventError> {
    let Some(raw) = value else {
        return Ok(None);
    };
    parse_wire_decimal(&raw).map_err(|err| {
        EventError::Decode(format!(
            "request metadata field {field} is not a decimal: {err}"
        ))
    })?;
    Ok(Some(raw))
}
