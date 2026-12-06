mod observations;

use std::collections::{BTreeMap, BTreeSet};
use std::time::Duration;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::ids;

pub use observations::{
    ALLOWANCE_WINDOW_NAMES, Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow,
    CountObservation, Credits, HealthObservation, MAX_ALLOWANCE_CHARGE_BYTES,
    MAX_ALLOWANCE_WINDOWS, normalize_limit_id, validate_allowance_charge,
};

pub const BASE_PATH: &str = "/code/";
pub const GENERATION_TIMEOUT: Duration = Duration::from_secs(600);
const MAX_SAFE_INT: i64 = (1_i64 << 53) - 1;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Adapter {
    Claude,
    Antigravity,
    Codex,
    #[serde(rename = "opencode_go")]
    OpenCodeGo,
    #[serde(rename = "zai_coding")]
    ZaiCoding,
    #[serde(rename = "minimax_plan")]
    MiniMaxPlan,
    KimiCode,
    QwenTokenPlan,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Protocol {
    Responses,
    Messages,
    Chat,
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{code}")]
pub struct Refusal {
    pub status: u16,
    pub code: &'static str,
    pub retry_at: Option<DateTime<Utc>>,
}

impl Refusal {
    pub const fn new(status: u16, code: &'static str) -> Self {
        Self {
            status,
            code,
            retry_at: None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PaidTarget {
    pub provider_id: String,
    pub slot_id: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResearchTools {
    pub account_id: String,
    pub services: Vec<String>,
}

impl ResearchTools {
    pub fn validate(&self) -> Result<(), &'static str> {
        if !ids::valid_or_nil(&self.account_id) {
            return Err("choose a research account");
        }
        if !(1..=3).contains(&self.services.len()) {
            return Err("choose between one and three research services");
        }
        let mut seen = BTreeSet::new();
        for service in &self.services {
            if research_endpoint(service).is_none() || !seen.insert(service.as_str()) {
                return Err("choose unique supported research services");
            }
        }
        Ok(())
    }

    pub fn enables(&self, service: &str) -> bool {
        research_endpoint(service).is_some() && self.services.iter().any(|s| s == service)
    }
}

pub fn research_endpoint(service: &str) -> Option<&'static str> {
    match service {
        "search" => Some("https://api.z.ai/api/mcp/web_search_prime/mcp"),
        "reader" => Some("https://api.z.ai/api/mcp/web_reader/mcp"),
        "zread" => Some("https://api.z.ai/api/mcp/zread/mcp"),
        _ => None,
    }
}

pub fn research_tool_allowed(service: &str, tool: &str) -> bool {
    match service {
        "search" => tool == "webSearchPrime",
        "reader" => tool == "webReader",
        "zread" => matches!(tool, "search_doc" | "get_repo_structure" | "read_file"),
        _ => false,
    }
}

#[allow(clippy::struct_excessive_bools)] // Wire JSON contract carries independent route feature flags
#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Route {
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub codex_cli_identity: bool,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub paid_fallback_targets: BTreeMap<String, PaidTarget>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub chat_to_antigravity: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub paid_participation: bool,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub paid_targets: BTreeMap<String, PaidTarget>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub model_pools: BTreeMap<String, Vec<String>>,
    #[serde(default, skip_serializing_if = "is_zero_u32")]
    pub initial_recovery_attempts: u32,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub model_rewriting: bool,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub aliases: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub chat_to_codex: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub messages_to_codex: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tools: Option<ResearchTools>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_body_bytes: Option<i64>,
    pub id: String,
    pub project_id: String,
    pub slug: String,
    pub pool_id: String,
    pub models: Vec<String>,
    pub enabled: bool,
    pub revision_id: String,
    pub revision: i32,
    pub etag: String,
    pub published_at: Option<DateTime<Utc>>,
}

#[allow(clippy::trivially_copy_pass_by_ref)] // serde skip_serializing_if requires &T
const fn is_zero_u32(v: &u32) -> bool {
    *v == 0
}

impl Route {
    pub fn base_path(&self) -> String {
        format!("{BASE_PATH}{}", self.slug)
    }

    pub fn validate_paid_targets(&self) -> Result<(), Refusal> {
        let total = self.paid_targets.len() + self.paid_fallback_targets.len();
        if total > 100 || (total > 0 && !self.paid_participation) {
            return Err(Refusal::new(400, "code_paid_participation_disabled"));
        }
        if !self.paid_fallback_targets.is_empty() && self.initial_recovery_attempts < 1 {
            return Err(Refusal::new(400, "code_paid_fallback_recovery_required"));
        }
        for model in self.paid_fallback_targets.keys() {
            if self.paid_targets.contains_key(model) {
                return Err(Refusal::new(400, "code_paid_target_conflict"));
            }
        }
        for (model, target) in self
            .paid_targets
            .iter()
            .chain(self.paid_fallback_targets.iter())
        {
            if !self.models.iter().any(|m| m == model) {
                return Err(Refusal::new(400, "code_paid_model_invalid"));
            }
            if !ids::valid(&target.provider_id) || !ids::valid(&target.slot_id) {
                return Err(Refusal::new(400, "code_paid_target_invalid"));
            }
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Identity {
    pub conversation: String,
    pub parent: String,
}

impl Identity {
    pub fn validate(&self) -> Result<(), Refusal> {
        if !valid_identifier(&self.conversation)
            || (!self.parent.is_empty()
                && (!valid_identifier(&self.parent) || self.parent == self.conversation))
        {
            return Err(Refusal::new(400, "code_identity_invalid"));
        }
        Ok(())
    }

    pub fn is_generic(&self) -> bool {
        self.conversation.starts_with("olp:request/")
            || self.conversation.starts_with("olp:affinity/")
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TokenBound {
    pub tokens: i64,
    pub evidence: String,
}

impl TokenBound {
    pub fn validate(&self) -> Result<(), Refusal> {
        if !(1..=MAX_SAFE_INT).contains(&self.tokens)
            || self.evidence.is_empty()
            || self.evidence.len() > 256
        {
            return Err(Refusal::new(422, "code_token_bound_unavailable"));
        }
        Ok(())
    }
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Usage {
    pub total: Option<i64>,
    pub input: Option<i64>,
    pub output: Option<i64>,
    pub cached: Option<i64>,
    pub reasoning: Option<i64>,
}

impl Usage {
    pub fn validate(self) -> Result<(), &'static str> {
        for n in [
            self.total,
            self.input,
            self.output,
            self.cached,
            self.reasoning,
        ]
        .into_iter()
        .flatten()
        {
            if !(0..=MAX_SAFE_INT).contains(&n) {
                return Err("invalid token usage");
            }
        }
        if let (Some(total), Some(input), Some(output)) = (self.total, self.input, self.output)
            && input + output != total
        {
            return Err("inconsistent token usage");
        }
        if let (Some(cached), Some(input)) = (self.cached, self.input)
            && cached > input
        {
            return Err("inconsistent cached usage");
        }
        if let (Some(reasoning), Some(output)) = (self.reasoning, self.output)
            && reasoning > output
        {
            return Err("inconsistent reasoning usage");
        }
        Ok(())
    }
}

pub fn validate_models(models: &[String]) -> Result<(), &'static str> {
    if !(1..=100).contains(&models.len()) {
        return Err("use between 1 and 100 native models");
    }
    let mut seen = BTreeSet::new();
    for model in models {
        if !valid_identifier(model) || model.len() > 200 || !seen.insert(model.as_str()) {
            return Err("use unique native model identifiers");
        }
    }
    Ok(())
}

fn valid_identifier(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=256).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'/' | b'-'))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_usage_identity_and_research_tools() {
        assert!(
            Usage {
                total: Some(15),
                input: Some(10),
                output: Some(5),
                cached: Some(4),
                reasoning: Some(2),
            }
            .validate()
            .is_ok()
        );

        assert!(
            Usage {
                total: Some(10),
                input: Some(8),
                output: Some(5),
                ..Usage::default()
            }
            .validate()
            .is_err()
        );

        let id = Identity {
            conversation: "olp:request/123".to_owned(),
            parent: String::new(),
        };
        assert!(id.validate().is_ok());
        assert!(id.is_generic());

        let research = ResearchTools {
            account_id: ids::new_uuid_v7(),
            services: vec!["search".to_owned(), "zread".to_owned()],
        };
        assert!(research.validate().is_ok());
        assert!(research_tool_allowed("zread", "read_file"));
        assert!(!research_tool_allowed("search", "read_file"));
    }

    #[test]
    fn validates_paid_targets_constraints() {
        let mut route = Route {
            models: vec!["gpt-5".to_owned()],
            paid_participation: true,
            initial_recovery_attempts: 1,
            paid_fallback_targets: BTreeMap::from([(
                "gpt-5".to_owned(),
                PaidTarget {
                    provider_id: ids::new_uuid_v7(),
                    slot_id: ids::new_uuid_v7(),
                },
            )]),
            ..Route::default()
        };
        assert!(route.validate_paid_targets().is_ok());

        route.initial_recovery_attempts = 0;
        assert_eq!(
            route
                .validate_paid_targets()
                .expect_err("requires recovery")
                .code,
            "code_paid_fallback_recovery_required"
        );
    }
}
