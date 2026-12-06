use chrono::{DateTime, Utc};
use olp_domain::code::Allowance;
use serde::{Deserialize, Serialize};

use crate::cooldowns::allowance_exhaustions;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ThreadAvailability {
    Available,
    Unavailable,
    Unknown,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ThreadStatus {
    pub status: ThreadAvailability,
    pub checked_at: DateTime<Utc>,
    pub last_observed_at: Option<DateTime<Utc>>,
    pub retry_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct ThreadAccountEvidence {
    pub eligible: bool,
    pub health: String,
    pub health_observed_at: Option<DateTime<Utc>>,
    pub unavailable_until: Option<DateTime<Utc>>,
    pub allowance: Option<Allowance>,
    pub cooldown_retry_at: Option<DateTime<Utc>>,
    pub cooldown_observed_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Copy)]
struct ThreadBlocker {
    observed_at: Option<DateTime<Utc>>,
    deadline: Option<DateTime<Utc>>,
}

impl ThreadBlocker {
    fn active(self, now: DateTime<Utc>) -> bool {
        self.deadline.is_none_or(|d| d > now)
    }

    fn outdates(self, healthy: DateTime<Utc>, now: DateTime<Utc>) -> bool {
        self.observed_at.is_some_and(|obs| healthy <= obs)
            || (!self.active(now) && self.deadline.is_some_and(|d| healthy < d))
    }
}

fn thread_blockers(evidence: &ThreadAccountEvidence) -> Vec<ThreadBlocker> {
    let mut out = Vec::new();
    if matches!(evidence.health.as_str(), "unavailable" | "quota_limited") {
        out.push(ThreadBlocker {
            observed_at: evidence.health_observed_at,
            deadline: evidence.unavailable_until,
        });
    }
    if evidence.cooldown_retry_at.is_some() {
        out.push(ThreadBlocker {
            observed_at: evidence.cooldown_observed_at,
            deadline: evidence.cooldown_retry_at,
        });
    }
    for exhaustion in allowance_exhaustions(evidence.allowance.as_ref()) {
        out.push(ThreadBlocker {
            observed_at: Some(exhaustion.observed_at),
            deadline: exhaustion.resets_at,
        });
    }
    out
}

struct ThreadAccountAssessment {
    blocking: Vec<Option<DateTime<Utc>>>,
    positive: bool,
    last_observed: Option<DateTime<Utc>>,
}

fn assess_thread_account(
    now: DateTime<Utc>,
    evidence: &ThreadAccountEvidence,
) -> ThreadAccountAssessment {
    let blockers = thread_blockers(evidence);
    let allowance_observed = evidence.allowance.as_ref().map(|a| a.observed_at);
    let blocking = blockers
        .iter()
        .filter(|b| b.active(now))
        .map(|b| b.deadline)
        .collect();
    let positive = evidence.health == "healthy"
        && evidence
            .health_observed_at
            .is_some_and(|healthy| !blockers.iter().any(|b| b.outdates(healthy, now)));
    let last_observed = latest_time(&[
        evidence.health_observed_at,
        evidence.cooldown_observed_at,
        allowance_observed,
    ]);
    ThreadAccountAssessment {
        blocking,
        positive,
        last_observed,
    }
}

pub fn assess_thread_status(
    now: DateTime<Utc>,
    binding_unavailable: bool,
    accounts: &[ThreadAccountEvidence],
) -> ThreadStatus {
    let assessments: Vec<ThreadAccountAssessment> = accounts
        .iter()
        .map(|acc| assess_thread_account(now, acc))
        .collect();
    let observed_times: Vec<Option<DateTime<Utc>>> =
        assessments.iter().map(|a| a.last_observed).collect();
    let last_observed = latest_time(&observed_times);
    let blocking: Vec<Option<DateTime<Utc>>> = assessments
        .iter()
        .flat_map(|a| a.blocking.iter().copied())
        .collect();

    if binding_unavailable || accounts.iter().any(|acc| !acc.eligible) {
        return ThreadStatus {
            status: ThreadAvailability::Unavailable,
            checked_at: now,
            last_observed_at: last_observed,
            retry_at: None,
        };
    }
    if !blocking.is_empty() {
        return ThreadStatus {
            status: ThreadAvailability::Unavailable,
            checked_at: now,
            last_observed_at: last_observed,
            retry_at: known_deadline(&blocking),
        };
    }
    if !assessments.is_empty() && assessments.iter().all(|a| a.positive) {
        return ThreadStatus {
            status: ThreadAvailability::Available,
            checked_at: now,
            last_observed_at: last_observed,
            retry_at: None,
        };
    }
    ThreadStatus {
        status: ThreadAvailability::Unknown,
        checked_at: now,
        last_observed_at: last_observed,
        retry_at: None,
    }
}

fn known_deadline(deadlines: &[Option<DateTime<Utc>>]) -> Option<DateTime<Utc>> {
    if deadlines.iter().any(Option::is_none) {
        return None;
    }
    latest_time(deadlines)
}

fn latest_time(times: &[Option<DateTime<Utc>>]) -> Option<DateTime<Utc>> {
    times.iter().flatten().copied().max()
}
