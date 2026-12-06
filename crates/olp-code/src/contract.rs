use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::code::{Adapter, Allowance, Identity, Protocol, Refusal, Usage};
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::headers::Headers;

#[derive(Debug, Error)]
pub enum CodeError {
    #[error(transparent)]
    Refusal(#[from] Refusal),
    #[error(transparent)]
    Problem(#[from] Problem),
    #[error("database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("serialization error: {0}")]
    Json(#[from] serde_json::Error),
    #[error("{0}")]
    Invalid(String),
}

impl CodeError {
    pub const fn refuse(status: u16, code: &'static str) -> Self {
        Self::Refusal(Refusal::new(status, code))
    }

    pub const fn refuse_with_retry(
        status: u16,
        code: &'static str,
        retry_at: Option<DateTime<Utc>>,
    ) -> Self {
        Self::Refusal(Refusal {
            status,
            code,
            retry_at,
        })
    }

    pub const fn refusal(&self) -> Option<&Refusal> {
        match self {
            Self::Refusal(r) => Some(r),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Dispatch {
    pub client_path: String,
    pub adapter: Adapter,
    pub protocol: Protocol,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Authorization {
    pub headers: Headers,
    pub principal: String,
    pub credential_id: String,
    pub grant_generation: i64,
    pub project_id: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct GrantCredential {
    pub access_token: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub facts: BTreeMap<String, String>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Account {
    pub id: String,
    pub project_id: String,
    pub provider_id: String,
    pub credential_id: String,
    pub principal: String,
    pub name: String,
    pub enabled: bool,
    pub models: Vec<String>,
    pub extra_usage_enabled: Option<bool>,
    pub etag: String,
    pub health: String,
    pub health_observed_at: Option<DateTime<Utc>>,
    pub unavailable_until: Option<DateTime<Utc>>,
    pub eligible: bool,
    pub allowance: Option<Allowance>,
    pub cycle_anchor: Option<String>,
    pub allowance_read_requested_at: Option<DateTime<Utc>>,
    pub allowance_read_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ConfigurationFile {
    pub file: String,
    pub format: String,
    pub configuration: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ModelCapability {
    pub protocol: Protocol,
    pub path: String,
    pub transports: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Model {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub model_pool: Vec<String>,
    pub paid: bool,
    pub id: String,
    pub object: String,
    pub capabilities: Vec<ModelCapability>,
    pub clients: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ClientConfiguration {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub paid_models: Vec<String>,
    pub models: Vec<Model>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub additional_files: Vec<ConfigurationFile>,
    pub route_slug: String,
    pub revision_id: String,
    pub revision: i32,
    pub base_url: String,
    pub native_models: Vec<String>,
    pub adapters: Vec<Adapter>,
    pub client: String,
    pub platform: String,
    pub instructions: String,
    pub supported_clients: Vec<String>,
    pub client_version: String,
    pub model: String,
    pub plan_model: Option<String>,
    pub small_model: Option<String>,
    pub format: String,
    pub file: Option<String>,
    pub configuration: String,
    pub qualification_gaps: Vec<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Pin {
    pub target_model: String,
    pub model: String,
    pub account_id: String,
    pub principal: String,
    pub created_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Binding {
    pub id: String,
    pub project_id: String,
    pub route_id: String,
    pub api_key_id: String,
    pub conversation: String,
    pub parent_id: Option<String>,
    pub root_id: String,
    pub account_id: String,
    pub principal: String,
    pub created_at: DateTime<Utc>,
    pub retired_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Operation {
    pub requested_model: String,
    pub name: String,
    pub model: String,
    pub identity: Identity,
}

impl Default for Operation {
    fn default() -> Self {
        Self {
            requested_model: String::new(),
            name: String::new(),
            model: String::new(),
            identity: Identity {
                conversation: String::new(),
                parent: String::new(),
            },
        }
    }
}

impl Operation {
    pub fn public_model(&self) -> &str {
        if self.requested_model.is_empty() {
            &self.model
        } else {
            &self.requested_model
        }
    }
}

pub const fn adapter_str(adapter: Adapter) -> &'static str {
    match adapter {
        Adapter::Claude => "claude",
        Adapter::Antigravity => "antigravity",
        Adapter::Codex => "codex",
        Adapter::OpenCodeGo => "opencode_go",
        Adapter::ZaiCoding => "zai_coding",
        Adapter::MiniMaxPlan => "minimax_plan",
        Adapter::KimiCode => "kimi_code",
        Adapter::QwenTokenPlan => "qwen_token_plan",
    }
}

pub fn parse_adapter(raw: &str) -> Option<Adapter> {
    match raw {
        "claude" => Some(Adapter::Claude),
        "antigravity" => Some(Adapter::Antigravity),
        "codex" => Some(Adapter::Codex),
        "opencode_go" => Some(Adapter::OpenCodeGo),
        "zai_coding" => Some(Adapter::ZaiCoding),
        "minimax_plan" => Some(Adapter::MiniMaxPlan),
        "kimi_code" => Some(Adapter::KimiCode),
        "qwen_token_plan" => Some(Adapter::QwenTokenPlan),
        _ => None,
    }
}

pub const fn adapter_rank(adapter: Adapter) -> u8 {
    match adapter {
        Adapter::Codex => 0,
        Adapter::Claude => 1,
        Adapter::Antigravity => 2,
        Adapter::OpenCodeGo => 3,
        Adapter::ZaiCoding => 4,
        Adapter::MiniMaxPlan => 5,
        Adapter::KimiCode => 6,
        Adapter::QwenTokenPlan => 7,
    }
}

pub const fn empty_allowance(observed_at: DateTime<Utc>) -> Allowance {
    Allowance {
        windows: Vec::new(),
        credits: None,
        remaining_tokens: None,
        remaining_requests: None,
        token_observation: None,
        request_observation: None,
        observed_at,
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Request {
    pub chat_choices: i64,
    pub recoverable: bool,
    pub operation: Operation,
    pub previous_response: String,
    pub estimate: i64,
    pub output_cap: i64,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Attempt {
    pub initial_recovery: bool,
    pub requested_model: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub attribution: BTreeMap<String, String>,
    pub end_user_digest: String,
    pub upstream_status: Option<i32>,
    pub outcome: Option<String>,
    pub id: String,
    pub project_id: String,
    pub route_id: String,
    pub route_revision_id: String,
    pub api_key_id: String,
    pub binding_id: String,
    pub account_id: String,
    pub operation: String,
    pub model: String,
    pub state: String,
    pub reserved_tokens: i64,
    pub input_tokens: Option<i64>,
    pub output_tokens: Option<i64>,
    pub cached_tokens: Option<i64>,
    pub reasoning_tokens: Option<i64>,
    pub bound_evidence: Option<String>,
    pub refusal: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub allowance_charge: Option<serde_json::Value>,
    pub created_at: DateTime<Utc>,
    pub finished_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Outcome {
    pub origin: String,
    pub kind: String,
    pub upstream_status: Option<i32>,
    pub observed_at: DateTime<Utc>,
}

impl Outcome {
    pub fn validate(&self) -> Result<(), &'static str> {
        if let Some(status) = self.upstream_status
            && !(100..=599).contains(&status)
        {
            return Err("invalid code outcome");
        }
        match self.origin.as_str() {
            "upstream" => {
                match self.kind.as_str() {
                    "headers" => {
                        if self.upstream_status.is_none() {
                            return Err("missing upstream status");
                        }
                    }
                    "completed" | "incomplete" | "failed" | "rejected" => {}
                    _ => return Err("invalid upstream outcome"),
                }
                if self.kind == "completed"
                    && self
                        .upstream_status
                        .is_some_and(|s| !(200..=299).contains(&s))
                {
                    return Err("invalid upstream outcome status");
                }
                if self.kind == "rejected" && self.upstream_status.is_none_or(|s| s < 400) {
                    return Err("invalid upstream outcome status");
                }
            }
            "gateway" => {
                if self.upstream_status.is_some()
                    || !matches!(
                        self.kind.as_str(),
                        "interrupted" | "transport_error" | "rejected"
                    )
                {
                    return Err("invalid gateway outcome");
                }
            }
            "client" => {
                if self.upstream_status.is_some() || self.kind != "canceled" {
                    return Err("invalid client outcome");
                }
            }
            _ => return Err("invalid code outcome origin"),
        }
        Ok(())
    }
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct Observation {
    pub terminal: bool,
    pub successful: bool,
    pub outcome: Option<Outcome>,
    pub usage: Usage,
    pub response_id: String,
    pub status: u16,
    pub retry_after: Vec<String>,
    pub allowance: Option<Allowance>,
    pub rejection_body: Vec<u8>,
    pub allowance_charge: Option<Vec<u8>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ResearchSessionBinding {
    pub api_key_id: String,
    pub revision_id: String,
    pub service: String,
    pub account_id: String,
    pub credential_id: String,
    pub generation: i64,
}
