use std::time::Duration;

use chrono::{DateTime, Utc};
use olp_domain::code::{
    Allowance, AllowanceEvidence, AllowanceUnit, AllowanceWindow, CountObservation, Refusal,
};
use serde::{Deserialize, Serialize};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CooldownClass {
    Quota,
    Entitlement,
    Rate,
    Capacity,
    Concurrency,
}

impl CooldownClass {
    pub const ALL: [Self; 5] = [
        Self::Quota,
        Self::Entitlement,
        Self::Rate,
        Self::Capacity,
        Self::Concurrency,
    ];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Quota => "quota",
            Self::Entitlement => "entitlement",
            Self::Rate => "rate",
            Self::Capacity => "capacity",
            Self::Concurrency => "concurrency",
        }
    }
}

pub fn earliest_recovery(
    now: DateTime<Utc>,
    times: &[Option<DateTime<Utc>>],
) -> Option<DateTime<Utc>> {
    times
        .iter()
        .flatten()
        .copied()
        .filter(|candidate| *candidate > now)
        .min()
}

pub fn latest_deadline(
    now: DateTime<Utc>,
    times: &[Option<DateTime<Utc>>],
) -> Option<DateTime<Utc>> {
    times
        .iter()
        .flatten()
        .copied()
        .filter(|candidate| *candidate > now)
        .max()
}

#[derive(Debug, Clone, Copy)]
pub(crate) struct AllowanceExhaustion {
    pub resets_at: Option<DateTime<Utc>>,
    pub observed_at: DateTime<Utc>,
}

pub(crate) fn allowance_exhaustions(allowance: Option<&Allowance>) -> Vec<AllowanceExhaustion> {
    let Some(allowance) = allowance else {
        return Vec::new();
    };
    let mut out = Vec::new();
    for window in &allowance.windows {
        let exhausted = window.evidence == AllowanceEvidence::Passive
            && match window.unit {
                AllowanceUnit::Percent => window.remaining_percent == 0.0,
                AllowanceUnit::Count | AllowanceUnit::Credits | AllowanceUnit::Cents => {
                    window.remaining_value == Some(0.0)
                }
            };
        if exhausted {
            out.push(AllowanceExhaustion {
                resets_at: window.resets_at,
                observed_at: window.observed_at,
            });
        }
    }
    for (remaining, observation) in [
        (
            allowance.remaining_tokens,
            allowance.token_observation.as_ref(),
        ),
        (
            allowance.remaining_requests,
            allowance.request_observation.as_ref(),
        ),
    ] {
        if remaining == Some(0)
            && let Some(obs) = observation
        {
            out.push(AllowanceExhaustion {
                resets_at: obs.resets_at,
                observed_at: obs.observed_at,
            });
        }
    }
    out
}

pub fn exhausted_resets(
    allowance: Option<&Allowance>,
    now: DateTime<Utc>,
) -> Vec<Option<DateTime<Utc>>> {
    allowance_exhaustions(allowance)
        .into_iter()
        .filter(|e| e.resets_at.is_none_or(|t| t > now))
        .map(|e| e.resets_at)
        .collect()
}

pub fn blocking_deadline(
    now: DateTime<Utc>,
    unavailable_until: Option<DateTime<Utc>>,
    cooldown_retry_at: Option<DateTime<Utc>>,
    allowance: Option<&Allowance>,
) -> Option<DateTime<Utc>> {
    let resets = exhausted_resets(allowance, now);
    if resets.iter().any(Option::is_none) {
        return None;
    }
    let mut all = Vec::with_capacity(2 + resets.len());
    all.push(unavailable_until);
    all.push(cooldown_retry_at);
    all.extend(resets);
    latest_deadline(now, &all)
}

#[allow(
    clippy::cast_possible_truncation,
    clippy::cast_sign_loss,
    reason = "positive ceil seconds fits in u64"
)]
pub fn retry_after_duration(refusal: Option<&Refusal>, now: DateTime<Utc>) -> Duration {
    let Some(retry_at) = refusal.and_then(|r| r.retry_at) else {
        return Duration::ZERO;
    };
    if retry_at <= now {
        return Duration::ZERO;
    }
    let delta = retry_at.signed_duration_since(now);
    let secs = delta.num_seconds();
    let ceil_secs = secs + i64::from(delta.subsec_nanos() > 0);
    Duration::from_secs(u64::try_from(ceil_secs.max(0)).unwrap_or(0))
}

pub fn normalize_allowance(allowance: &mut Allowance) {
    allowance.windows.sort_by(|x, y| {
        let kx = format!("{}:{}", x.limit_id, x.window);
        let ky = format!("{}:{}", y.limit_id, y.window);
        kx.cmp(&ky)
    });
}

pub fn merge_allowance(current: &Allowance, incoming: &Allowance) -> Allowance {
    let (remaining_tokens, token_observation) = merge_allowance_count(
        current.remaining_tokens,
        current.token_observation.as_ref(),
        incoming.remaining_tokens,
        incoming.token_observation.as_ref(),
    );
    let (remaining_requests, request_observation) = merge_allowance_count(
        current.remaining_requests,
        current.request_observation.as_ref(),
        incoming.remaining_requests,
        incoming.request_observation.as_ref(),
    );
    let mut windows = merge_allowance_windows(&current.windows, &incoming.windows);
    windows.sort_by(|x, y| {
        let kx = format!("{}:{}", x.limit_id, x.window);
        let ky = format!("{}:{}", y.limit_id, y.window);
        kx.cmp(&ky)
    });
    let observed_at = if incoming.observed_at > current.observed_at {
        incoming.observed_at
    } else {
        current.observed_at
    };
    let credits = match (&current.credits, &incoming.credits) {
        (_, Some(inc))
            if current
                .credits
                .as_ref()
                .is_none_or(|c| inc.observed_at > c.observed_at) =>
        {
            Some(inc.clone())
        }
        (cur, _) => cur.clone(),
    };
    Allowance {
        windows,
        credits,
        remaining_tokens,
        remaining_requests,
        token_observation,
        request_observation,
        observed_at,
    }
}

fn merge_allowance_windows(
    current: &[AllowanceWindow],
    incoming: &[AllowanceWindow],
) -> Vec<AllowanceWindow> {
    let mut out = Vec::with_capacity(current.len() + incoming.len());
    for old in current {
        let found = incoming.iter().find(|w| {
            w.limit_id == old.limit_id && w.window == old.window && w.evidence == old.evidence
        });
        match found {
            Some(next) if next.observed_at > old.observed_at => {
                let mut merged = next.clone();
                merged.resets_at =
                    merge_allowance_reset(old.resets_at, next.resets_at, next.observed_at);
                out.push(merged);
            }
            _ => out.push(old.clone()),
        }
    }
    for next in incoming {
        let existed = current.iter().any(|old| {
            old.limit_id == next.limit_id
                && old.window == next.window
                && old.evidence == next.evidence
        });
        if !existed {
            out.push(next.clone());
        }
    }
    out
}

fn merge_allowance_count(
    current: Option<i64>,
    observation: Option<&CountObservation>,
    incoming: Option<i64>,
    incoming_observation: Option<&CountObservation>,
) -> (Option<i64>, Option<CountObservation>) {
    let (Some(inc), Some(inc_obs)) = (incoming, incoming_observation) else {
        return (current, observation.cloned());
    };
    if observation.is_some_and(|obs| inc_obs.observed_at <= obs.observed_at) {
        return (current, observation.cloned());
    }
    let reset = observation.and_then(|obs| obs.resets_at);
    (
        Some(inc),
        Some(CountObservation {
            observed_at: inc_obs.observed_at,
            resets_at: merge_allowance_reset(reset, inc_obs.resets_at, inc_obs.observed_at),
        }),
    )
}

fn merge_allowance_reset(
    current: Option<DateTime<Utc>>,
    incoming: Option<DateTime<Utc>>,
    observed_at: DateTime<Utc>,
) -> Option<DateTime<Utc>> {
    if incoming.is_some() {
        return incoming;
    }
    current.filter(|&cur| cur > observed_at)
}
