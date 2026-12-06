use chrono::{DateTime, Utc};
use olp_domain::guardrail::Evidence as GuardrailEvidence;
use olp_platform::upstream::Acceptance;
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

use super::{AttemptUsage, InputEstimate};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExecutionReference {
    pub dispatch_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub run_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub step_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub target_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub route_revision_id: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct CacheEvidence {
    pub result: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub currency: String,
    pub age_seconds: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub similarity: Option<f64>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub avoided_cost: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub budget_cost: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub budget_charge: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum ClientState {
    #[serde(rename = "unobserved")]
    Unobserved,
    #[serde(rename = "partially-observed")]
    Partial,
    #[serde(rename = "actionable")]
    Actionable,
    #[serde(rename = "terminal")]
    Terminal,
}

impl ClientState {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Unobserved => "unobserved",
            Self::Partial => "partially-observed",
            Self::Actionable => "actionable",
            Self::Terminal => "terminal",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InteractionEvidence {
    pub fidelity: String,
    pub plan_class: String,
    pub upstream_state: Acceptance,
    pub client_state: ClientState,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PromptReference {
    pub id: String,
    pub revision_id: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum LegVia {
    Selector,
    Fallback,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RouteLeg {
    pub route: String,
    pub revision_id: String,
    pub via: LegVia,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Baseline {
    pub provider_id: String,
    pub upstream_model: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vendor_id: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Routing {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prompt: Option<PromptReference>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache: Option<CacheEvidence>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub budget_exempt: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub credential_source: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub interaction: Option<InteractionEvidence>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub policy: Option<Box<RawValue>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub mode: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub first_output_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub streamed_output_tokens: Option<i64>,
    pub credential_slot_id: Option<String>,
    pub credential_version_id: Option<String>,
    pub provider_revision_id: String,
    pub pricing_revision_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub leg: Option<RouteLeg>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub selector: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub retry: Option<i32>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub budgets: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub baseline: Option<Baseline>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Attempt {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub execution: Option<ExecutionReference>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub guardrail_decisions: Vec<GuardrailEvidence>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub routing: Option<Routing>,
    pub id: String,
    pub ordinal: i32,
    pub provider_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub provider_request_id: String,
    pub upstream_model: String,
    pub started_at: DateTime<Utc>,
    pub completed_at: DateTime<Utc>,
    pub status_code: Option<i32>,
    pub error_class: Option<String>,
    pub committed: bool,
    pub latency_ms: i64,
    pub first_byte_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub usage: Option<AttemptUsage>,
    #[serde(flatten, default, skip_serializing_if = "Option::is_none")]
    pub input_estimate: Option<InputEstimate>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub model_family: String,
}
