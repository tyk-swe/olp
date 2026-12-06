use std::cmp::Ordering;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DecisionReason {
    Chosen,
    Pin,
    Connection,
}

impl DecisionReason {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Chosen => "chosen",
            Self::Pin => "pin",
            Self::Connection => "connection",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SkipClass {
    Cooldown,
    Weight,
    Tree,
    Unavailable,
    Busy,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct Candidate {
    pub account_id: String,
    pub available: bool,
    pub cooldown: bool,
    pub busy: bool,
    pub position: i32,
    pub score: f64,
}

impl Candidate {
    pub const fn eligible(&self) -> bool {
        self.available && !self.busy
    }
}

fn candidate_preferred(left: &Candidate, right: &Candidate) -> Ordering {
    if left.position != right.position {
        return right.position.cmp(&left.position);
    }
    if left.eligible() != right.eligible() {
        return if left.eligible() {
            Ordering::Greater
        } else {
            Ordering::Less
        };
    }
    let score_cmp = left.score.total_cmp(&right.score);
    if score_cmp != Ordering::Equal {
        return score_cmp;
    }
    right.account_id.cmp(&left.account_id)
}

pub fn choose_candidate(candidates: &[Candidate]) -> Option<Candidate> {
    candidates
        .iter()
        .max_by(|left, right| candidate_preferred(left, right))
        .cloned()
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SkippedAccount {
    pub account_id: String,
    pub class: SkipClass,
}

pub fn skipped_accounts(candidates: &[Candidate], chosen: &Candidate) -> Vec<SkippedAccount> {
    let mut skipped: Vec<SkippedAccount> = candidates
        .iter()
        .filter(|candidate| candidate.account_id != chosen.account_id)
        .map(|candidate| {
            let class = if candidate.busy {
                SkipClass::Busy
            } else if !candidate.available && candidate.cooldown {
                SkipClass::Cooldown
            } else if !candidate.eligible() {
                SkipClass::Unavailable
            } else if candidate.position > chosen.position {
                SkipClass::Tree
            } else {
                SkipClass::Weight
            };
            SkippedAccount {
                account_id: candidate.account_id.clone(),
                class,
            }
        })
        .collect();
    skipped.sort_by(|left, right| left.account_id.cmp(&right.account_id));
    skipped
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Decision {
    pub id: String,
    pub attempt_id: Option<String>,
    pub project_id: String,
    pub route_id: String,
    pub route_revision_id: String,
    pub api_key_id: String,
    pub binding_id: String,
    pub root_id: String,
    pub chosen_account_id: String,
    pub reason: DecisionReason,
    pub skipped: Vec<SkippedAccount>,
    pub recovery_envelope: Option<String>,
    pub recovery_ordinal: Option<i32>,
    pub created_at: DateTime<Utc>,
}

impl Decision {
    pub fn validate(&self) -> Result<(), &'static str> {
        if self.chosen_account_id.is_empty() {
            return Err("invalid code decision");
        }
        if self.reason == DecisionReason::Connection {
            if self.attempt_id.is_some() {
                return Err("invalid code decision attempt");
            }
        } else if self.attempt_id.as_deref().is_none_or(str::is_empty) {
            return Err("invalid code decision attempt");
        }
        let mut sorted: Vec<&SkippedAccount> = self.skipped.iter().collect();
        sorted.sort_by(|left, right| left.account_id.cmp(&right.account_id));
        for (idx, skipped) in sorted.iter().enumerate() {
            if skipped.account_id.is_empty()
                || skipped.account_id == self.chosen_account_id
                || (idx > 0 && sorted[idx - 1].account_id == skipped.account_id)
            {
                return Err("invalid code decision skipped account");
            }
        }
        if let Some(ordinal) = self.recovery_ordinal
            && ordinal < 1
        {
            return Err("invalid code decision recovery ordinal");
        }
        if let Some(envelope) = &self.recovery_envelope
            && !valid_recovery_envelope(envelope)
        {
            return Err("invalid code decision recovery envelope");
        }
        Ok(())
    }
}

fn valid_recovery_envelope(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=100).contains(&bytes.len())
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
}
