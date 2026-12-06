use serde::{Deserialize, Serialize};
use thiserror::Error;

pub const MAX_ENTRIES: usize = 128;
pub const MAX_EVIDENCE_BYTES: usize = 256 << 10;
pub const MAX_CATEGORIES: usize = 32;
const MAX_LATENCY_MS: i64 = 24 * 60 * 60 * 1000;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Phase {
    Input,
    InputParallel,
    Output,
    OutputStream,
}

impl Phase {
    pub const fn is_output(self) -> bool {
        matches!(self, Self::Output | Self::OutputStream)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Action {
    Block,
    Redact,
    Mask,
    Annotate,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OnError {
    FailClosed,
    FailOpen,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Outcome {
    Passed,
    Blocked,
    Redacted,
    Masked,
    Annotated,
    Monitored,
    FailedOpen,
    FailedClosed,
    Skipped,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum Scope {
    #[serde(rename = "installation")]
    Installation,
    #[serde(rename = "organization")]
    Organization,
    #[serde(rename = "project")]
    Project,
    #[serde(rename = "route")]
    Route,
    #[serde(rename = "toolset")]
    Toolset,
    #[serde(rename = "api-key")]
    ApiKey,
}

pub fn valid_identifier(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=128).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'.' | b':' | b'/' | b'-'))
}

pub fn valid_category(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && bytes[0].is_ascii_lowercase()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'_' | b'.'))
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Evidence {
    pub guardrail_id: String,
    pub revision: String,
    pub phase: Phase,
    pub action: Action,
    pub outcome: Outcome,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub categories: Vec<String>,
    pub latency_ms: i64,
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{0}")]
pub struct EvidenceError(pub &'static str);

pub fn validate_evidence(values: &[Evidence]) -> Result<(), EvidenceError> {
    if values.len() > MAX_ENTRIES * 4 {
        return Err(EvidenceError("too many guardrail decisions"));
    }
    for entry in values {
        if !valid_identifier(&entry.guardrail_id)
            || !valid_identifier(&entry.revision)
            || entry.latency_ms < 0
            || entry.latency_ms > MAX_LATENCY_MS
            || entry.categories.len() > MAX_CATEGORIES
        {
            return Err(EvidenceError("invalid guardrail evidence"));
        }
        if !entry.categories.iter().all(|c| valid_category(c)) {
            return Err(EvidenceError("invalid guardrail category"));
        }
    }
    if !values.is_empty() {
        let encoded_len = serde_json::to_vec(values).map_or(usize::MAX, |b| b.len());
        if encoded_len > MAX_EVIDENCE_BYTES {
            return Err(EvidenceError("guardrail evidence exceeds byte bound"));
        }
    }
    Ok(())
}

fn evidence_size(value: &Evidence) -> usize {
    serde_json::to_vec(value).map_or(0, |b| b.len()) + 1
}

pub fn merge_evidence(decisions: &[Evidence], values: &[Evidence]) -> Vec<Evidence> {
    let mut merged = decisions.to_vec();
    let mut size: usize = 2 + merged.iter().map(evidence_size).sum::<usize>();
    for value in values {
        let existing_idx = merged.iter().position(|d| {
            d.guardrail_id == value.guardrail_id
                && d.revision == value.revision
                && d.phase == value.phase
                && d.action == value.action
                && d.outcome == value.outcome
        });
        match existing_idx {
            None => {
                let added = evidence_size(value);
                if merged.len() < MAX_ENTRIES * 4 && size + added <= MAX_EVIDENCE_BYTES {
                    merged.push(value.clone());
                    size += added;
                }
            }
            Some(idx) => {
                let mut next = merged[idx].clone();
                next.latency_ms += value.latency_ms;
                next.categories.extend(value.categories.iter().cloned());
                next.categories.sort();
                next.categories.dedup();
                let old_sz = evidence_size(&merged[idx]);
                let new_sz = evidence_size(&next);
                let next_total = size.saturating_sub(old_sz) + new_sz;
                if next.categories.len() <= MAX_CATEGORIES && next_total <= MAX_EVIDENCE_BYTES {
                    merged[idx] = next;
                    size = next_total;
                }
            }
        }
    }
    merged
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_and_merges_evidence_without_duplicating_categories() {
        let first = Evidence {
            guardrail_id: "gr-1".to_owned(),
            revision: "rev-1".to_owned(),
            phase: Phase::OutputStream,
            action: Action::Redact,
            outcome: Outcome::Redacted,
            categories: vec!["pii.email".to_owned()],
            latency_ms: 12,
        };
        let second = Evidence {
            categories: vec!["pii.email".to_owned(), "pii.phone".to_owned()],
            latency_ms: 8,
            ..first.clone()
        };
        assert!(validate_evidence(std::slice::from_ref(&first)).is_ok());
        let merged = merge_evidence(&[first], &[second]);
        assert_eq!(merged.len(), 1);
        assert_eq!(merged[0].latency_ms, 20);
        assert_eq!(merged[0].categories, vec!["pii.email", "pii.phone"]);
        assert!(Phase::OutputStream.is_output());
        assert!(!Phase::InputParallel.is_output());
    }
}
