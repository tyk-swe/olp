use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};
use thiserror::Error;

use crate::ids::is_lower_hex;
use crate::problem::Problem;

pub const HEADER: &str = "X-OLP-Attribution";
pub const HEADER_BYTES: usize = 4096;
pub const MAX_KEYS: usize = 4;
pub const MAX_BYTES: usize = 1024;
pub const DELEGATION_PAIR_KEY: &str = "delegation_pair";

pub fn valid_key(key: &str) -> bool {
    let bytes = key.as_bytes();
    (1..=32).contains(&bytes.len())
        && bytes[0].is_ascii_alphabetic()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'.' | b'-'))
}

pub fn valid_value(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-'))
}

pub fn valid_end_user_digest(value: &str) -> bool {
    is_lower_hex(value, 64)
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{reason}")]
pub struct AttributionError {
    pub reason: &'static str,
}

impl AttributionError {
    const fn new(reason: &'static str) -> Self {
        Self { reason }
    }
}

pub fn validate(attribution: &BTreeMap<String, String>) -> Result<(), AttributionError> {
    if attribution.len() > MAX_KEYS {
        return Err(AttributionError::new("too_many_keys"));
    }
    for (key, value) in attribution {
        if key == DELEGATION_PAIR_KEY || !valid_key(key) {
            return Err(AttributionError::new("invalid_key"));
        }
        if !valid_value(value) {
            return Err(AttributionError::new("invalid_value"));
        }
    }
    let encoded =
        serde_json::to_vec(attribution).map_err(|_| AttributionError::new("invalid_encoding"))?;
    if encoded.len() > MAX_BYTES {
        return Err(AttributionError::new("too_large"));
    }
    Ok(())
}

pub fn to_json(attribution: &BTreeMap<String, String>) -> Vec<u8> {
    if attribution.is_empty() {
        return b"{}".to_vec();
    }
    serde_json::to_vec(attribution).unwrap_or_else(|_| b"{}".to_vec())
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Policy {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub required_attribution_keys: Vec<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub attribution_defaults: BTreeMap<String, String>,
}

impl Policy {
    pub fn validate(&self) -> Result<(), AttributionError> {
        validate(&self.attribution_defaults)?;
        let mut seen = BTreeSet::new();
        for key in &self.required_attribution_keys {
            if key == DELEGATION_PAIR_KEY || !valid_key(key) || !seen.insert(key.as_str()) {
                return Err(AttributionError::new("invalid_required_keys"));
            }
        }
        for key in self.attribution_defaults.keys() {
            seen.insert(key.as_str());
        }
        if seen.len() > MAX_KEYS {
            return Err(AttributionError::new("too_many_keys"));
        }
        Ok(())
    }
}

pub fn validate_policy(policy: Option<&Policy>) -> Result<(), Problem> {
    let Some(policy) = policy else {
        return Ok(());
    };
    policy.validate().map_err(|_| {
        Problem::invalid(
            "attribution_policy",
            "Use at most four distinct machine-token keys, unique requirements, and valid pinned values.",
        )
    })
}

pub fn resolve(
    labels: &BTreeMap<String, String>,
    policies: &[Policy],
) -> Result<BTreeMap<String, String>, AttributionError> {
    let mut pins: BTreeMap<String, String> = BTreeMap::new();
    for policy in policies {
        for (key, value) in &policy.attribution_defaults {
            if let Some(previous) = pins.get(key)
                && previous != value
            {
                return Err(AttributionError::new("conflicting_defaults"));
            }
            if let Some(supplied) = labels.get(key)
                && supplied != value
            {
                return Err(AttributionError::new("pinned_attribution_override"));
            }
            pins.insert(key.clone(), value.clone());
        }
    }
    let result = if pins.is_empty() {
        labels.clone()
    } else {
        let mut merged = pins;
        for (key, value) in labels {
            merged.insert(key.clone(), value.clone());
        }
        validate(&merged)?;
        merged
    };
    for policy in policies {
        for key in &policy.required_attribution_keys {
            if result.get(key).is_none_or(String::is_empty) {
                return Err(AttributionError::new("missing_attribution"));
            }
        }
    }
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_labels_and_rejects_reserved_delegation_key() {
        let valid_map = BTreeMap::from([("env".to_owned(), "prod-1".to_owned())]);
        assert!(validate(&valid_map).is_ok());

        let reserved = BTreeMap::from([(DELEGATION_PAIR_KEY.to_owned(), "abc".to_owned())]);
        assert_eq!(
            validate(&reserved).expect_err("reserved key").reason,
            "invalid_key"
        );
    }

    #[test]
    fn resolves_pinned_defaults_and_rejects_conflicts() {
        let project = Policy {
            required_attribution_keys: vec!["team".to_owned()],
            attribution_defaults: BTreeMap::from([("env".to_owned(), "prod".to_owned())]),
        };
        let caller = BTreeMap::from([("team".to_owned(), "core".to_owned())]);
        let resolved = resolve(&caller, std::slice::from_ref(&project)).expect("resolve");
        assert_eq!(resolved.get("env").map(String::as_str), Some("prod"));
        assert_eq!(resolved.get("team").map(String::as_str), Some("core"));

        let override_attempt = BTreeMap::from([
            ("env".to_owned(), "dev".to_owned()),
            ("team".to_owned(), "core".to_owned()),
        ]);
        assert_eq!(
            resolve(&override_attempt, std::slice::from_ref(&project))
                .expect_err("override rejected")
                .reason,
            "pinned_attribution_override"
        );

        let missing = BTreeMap::new();
        assert_eq!(
            resolve(&missing, &[project])
                .expect_err("missing required")
                .reason,
            "missing_attribution"
        );
    }
}
