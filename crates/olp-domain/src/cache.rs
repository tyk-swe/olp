use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::ids::valid_route_slug;

pub const DEFAULT_TTL_SECONDS: i64 = 3600;
pub const MAX_TTL_SECONDS: i64 = 604_800;
pub const DEFAULT_MAX_ENTRY_BYTES: usize = 1 << 20;
pub const MAX_ENTRY_BYTES: usize = 16 << 20;
pub const DEFAULT_SIMILARITY: f64 = 0.95;
pub const DEFAULT_MAX_CANDIDATES: usize = 5;
pub const MAX_CANDIDATE_COUNT: usize = 32;

const ALLOWED_OPERATIONS: &[&str] = &["generation", "embeddings", "rerank", "moderation"];
const ALLOWED_COUNT_AGAINST: &[&str] = &["requests", "tokens", "budgets"];
const ALLOWED_PROMPT_POSITIONS: &[&str] = &["system", "tools", "last_user"];

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{0}")]
pub struct CachePolicyError(pub &'static str);

#[derive(Debug, Default, Clone, PartialEq, Serialize, Deserialize)]
pub struct Policy {
    pub mode: String,
    #[serde(default, skip_serializing_if = "is_zero_i64")]
    pub ttl_seconds: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub scope: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub operations: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub streaming: String,
    #[serde(default, skip_serializing_if = "is_zero_usize")]
    pub max_entry_bytes: usize,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub count_hits_against: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub embedding_route: String,
    #[serde(default, skip_serializing_if = "is_zero_f64")]
    pub similarity_threshold: f64,
    #[serde(default, skip_serializing_if = "is_zero_usize")]
    pub max_candidates: usize,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub allow_unsealed_vectors: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub allow_multiturn: bool,
}

#[allow(clippy::trivially_copy_pass_by_ref)] // serde skip_serializing_if requires &T
const fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

#[allow(clippy::trivially_copy_pass_by_ref)] // serde skip_serializing_if requires &T
const fn is_zero_usize(v: &usize) -> bool {
    *v == 0
}

#[allow(clippy::trivially_copy_pass_by_ref)] // serde skip_serializing_if requires &T
fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

impl Policy {
    pub fn effective(&self) -> Self {
        let operations = if self.operations.is_empty() {
            if self.mode == "semantic" {
                vec!["generation".to_owned()]
            } else {
                ALLOWED_OPERATIONS.iter().map(|&s| s.to_owned()).collect()
            }
        } else {
            self.operations.clone()
        };
        Self {
            mode: self.mode.clone(),
            ttl_seconds: if self.ttl_seconds == 0 {
                DEFAULT_TTL_SECONDS
            } else {
                self.ttl_seconds
            },
            scope: if self.scope.is_empty() {
                "key".to_owned()
            } else {
                self.scope.clone()
            },
            operations,
            streaming: if self.streaming.is_empty() {
                "replay".to_owned()
            } else {
                self.streaming.clone()
            },
            max_entry_bytes: if self.max_entry_bytes == 0 {
                DEFAULT_MAX_ENTRY_BYTES
            } else {
                self.max_entry_bytes
            },
            count_hits_against: if self.count_hits_against.is_empty() {
                vec!["requests".to_owned()]
            } else {
                self.count_hits_against.clone()
            },
            embedding_route: self.embedding_route.clone(),
            similarity_threshold: if self.similarity_threshold == 0.0 {
                DEFAULT_SIMILARITY
            } else {
                self.similarity_threshold
            },
            max_candidates: if self.max_candidates == 0 {
                DEFAULT_MAX_CANDIDATES
            } else {
                self.max_candidates
            },
            allow_unsealed_vectors: self.allow_unsealed_vectors,
            allow_multiturn: self.allow_multiturn,
        }
    }

    pub fn validate(&self) -> Result<(), CachePolicyError> {
        let e = self.effective();
        if e.mode != "exact" && e.mode != "semantic" {
            return Err(CachePolicyError("cache.mode must be exact or semantic"));
        }
        if !matches!(e.scope.as_str(), "key" | "project" | "route") {
            return Err(CachePolicyError(
                "cache.scope must be key, project or route",
            ));
        }
        if !(1..=MAX_TTL_SECONDS).contains(&e.ttl_seconds)
            || !(1..=MAX_ENTRY_BYTES).contains(&e.max_entry_bytes)
        {
            return Err(CachePolicyError(
                "cache TTL must be 1\u{2013}604800 seconds and entries 1\u{2013}16777216 bytes",
            ));
        }
        if e.streaming != "replay" && e.streaming != "bypass" {
            return Err(CachePolicyError("cache.streaming must be replay or bypass"));
        }
        if !unique_members(&e.operations, ALLOWED_OPERATIONS) {
            return Err(CachePolicyError(
                "cache.operations contains unsupported or duplicate operations",
            ));
        }
        if !unique_members(&e.count_hits_against, ALLOWED_COUNT_AGAINST)
            || !e.count_hits_against.iter().any(|v| v == "requests")
        {
            return Err(CachePolicyError(
                "cache.count_hits_against must contain requests and may include tokens and budgets",
            ));
        }
        if e.mode == "semantic" {
            if !e.allow_unsealed_vectors || !valid_route_slug(&e.embedding_route) {
                return Err(CachePolicyError(
                    "semantic caching requires an embedding route and allow_unsealed_vectors acknowledgement",
                ));
            }
            if !(e.similarity_threshold > 0.0
                && e.similarity_threshold <= 1.0
                && (1..=MAX_CANDIDATE_COUNT).contains(&e.max_candidates))
            {
                return Err(CachePolicyError(
                    "semantic similarity must be greater than zero and at most one, with 1\u{2013}32 candidates",
                ));
            }
            if e.operations.len() != 1 || e.operations[0] != "generation" {
                return Err(CachePolicyError(
                    "semantic caching supports only generation; set operations to [generation]",
                ));
            }
        } else if !e.embedding_route.is_empty() || e.allow_unsealed_vectors || e.allow_multiturn {
            return Err(CachePolicyError(
                "semantic options require cache.mode semantic",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PromptPolicy {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub positions: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub ttl: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key_source: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub session_label: String,
}

impl PromptPolicy {
    pub fn validate(&self) -> Result<(), CachePolicyError> {
        if !self.ttl.is_empty() && self.ttl != "5m" && self.ttl != "1h" {
            return Err(CachePolicyError("prompt_cache.ttl must be 5m or 1h"));
        }
        if !self.positions.is_empty() && !unique_members(&self.positions, ALLOWED_PROMPT_POSITIONS)
        {
            return Err(CachePolicyError(
                "prompt_cache.positions must contain unique system, tools or last_user positions",
            ));
        }
        if !self.key_source.is_empty() && self.key_source != "key" && self.key_source != "session" {
            return Err(CachePolicyError(
                "prompt_cache.key_source must be key or session",
            ));
        }
        if self.key_source == "session"
            && (self.session_label.is_empty() || self.session_label.len() > 32)
        {
            return Err(CachePolicyError(
                "prompt_cache.session_label is required for session keys",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Controls {
    pub no_cache: bool,
    pub no_store: bool,
    pub max_age: Option<i64>,
    pub ttl: Option<i64>,
}

pub fn parse_controls(raw: &str) -> Result<Controls, CachePolicyError> {
    if raw.len() > 512 {
        return Err(CachePolicyError("X-OLP-Cache is too long"));
    }
    let mut controls = Controls::default();
    let mut seen = BTreeSet::new();
    for item in raw.split(',').map(str::trim).filter(|s| !s.is_empty()) {
        let (name_raw, value_opt) = match item.split_once('=') {
            Some((k, v)) => (k, Some(v.trim())),
            None => (item, None),
        };
        let name = name_raw.trim().to_ascii_lowercase();
        if !seen.insert(name.clone()) {
            return Err(CachePolicyError("duplicate X-OLP-Cache directive"));
        }
        match name.as_str() {
            "no-cache" | "no-store" => {
                if value_opt.is_some() {
                    return Err(CachePolicyError("cache flag cannot have a value"));
                }
                if name == "no-cache" {
                    controls.no_cache = true;
                } else {
                    controls.no_store = true;
                }
            }
            "max-age" | "ttl" => {
                let parsed = value_opt
                    .and_then(|v| v.parse::<i64>().ok())
                    .filter(|n| (0..=MAX_TTL_SECONDS).contains(n))
                    .ok_or(CachePolicyError(
                        "cache age and TTL must be 0\u{2013}604800 seconds",
                    ))?;
                if name == "max-age" {
                    controls.max_age = Some(parsed);
                } else {
                    controls.ttl = Some(parsed);
                }
            }
            _ => return Err(CachePolicyError("unsupported X-OLP-Cache directive")),
        }
    }
    Ok(controls)
}

fn unique_members(values: &[String], allowed: &[&str]) -> bool {
    if values.is_empty() {
        return false;
    }
    let mut seen = BTreeSet::new();
    values
        .iter()
        .all(|v| allowed.contains(&v.as_str()) && seen.insert(v.as_str()))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn exact_and_semantic_policy_validation() {
        let exact = Policy {
            mode: "exact".to_owned(),
            ..Policy::default()
        };
        assert!(exact.validate().is_ok());
        assert_eq!(exact.effective().ttl_seconds, DEFAULT_TTL_SECONDS);

        let semantic_missing_ack = Policy {
            mode: "semantic".to_owned(),
            embedding_route: "embed-1".to_owned(),
            ..Policy::default()
        };
        assert!(semantic_missing_ack.validate().is_err());

        let semantic_ok = Policy {
            mode: "semantic".to_owned(),
            embedding_route: "embed-1".to_owned(),
            allow_unsealed_vectors: true,
            ..Policy::default()
        };
        assert!(semantic_ok.validate().is_ok());
    }

    #[test]
    fn parses_cache_controls_and_rejects_duplicates() {
        let parsed = parse_controls("no-cache, max-age=120, ttl=600").expect("parse");
        assert!(parsed.no_cache);
        assert!(!parsed.no_store);
        assert_eq!(parsed.max_age, Some(120));
        assert_eq!(parsed.ttl, Some(600));

        assert!(parse_controls("no-cache=1").is_err());
        assert!(parse_controls("no-cache, NO-CACHE").is_err());
        assert!(parse_controls("ttl=999999").is_err());
    }
}
