use std::collections::{BTreeMap, BTreeSet};

use chrono::{DateTime, Duration, Utc};
use olp_domain::code::{Adapter, Refusal, Route};
use olp_routing::score;
use uuid::Uuid;

use crate::contract::{Account, Attempt, Binding, Operation, Pin, adapter_rank};
use crate::cooldowns::{CooldownClass, blocking_deadline, earliest_recovery, exhausted_resets};
use crate::decisions::{Candidate, Decision, choose_candidate};
use crate::threadstatus::ThreadAccountEvidence;

#[derive(Debug, Clone)]
pub struct MemoryAccount {
    pub account: Account,
    pub adapter: Adapter,
    pub pool_ids: BTreeSet<String>,
    pub weight: i64,
    pub max_concurrency: Option<usize>,
    pub active_generations: usize,
    pub draining: bool,
    pub cooldowns: BTreeMap<Option<String>, MemoryCooldown>,
}

#[derive(Debug, Clone)]
pub struct MemoryCooldown {
    pub class: CooldownClass,
    pub retry_at: DateTime<Utc>,
    pub observed_at: DateTime<Utc>,
}

#[derive(Debug, Clone)]
pub struct MemoryPermit {
    pub binding: Binding,
    pub pin: Pin,
    pub account: Account,
    pub attempt: Attempt,
    pub decision: Decision,
}

pub fn tree_accounts(binding: &Binding, pins: &[Pin]) -> Vec<String> {
    let mut tree = vec![binding.account_id.clone()];
    for pin in pins {
        if !tree.contains(&pin.account_id) {
            tree.push(pin.account_id.clone());
        }
    }
    tree
}

#[allow(
    clippy::too_many_arguments,
    reason = "mirrors Postgres code_account candidate evaluation over in-memory snapshot"
)]
pub fn select_memory_account(
    accounts: &BTreeMap<String, MemoryAccount>,
    route: &Route,
    api_key_id: &str,
    operation: &Operation,
    providers: &[String],
    pinned_id: &str,
    tree: &[String],
    now: DateTime<Utc>,
) -> Result<(MemoryAccount, Vec<Candidate>), Refusal> {
    let route_id = Uuid::parse_str(&route.id).unwrap_or_else(|_| Uuid::nil());
    let affinity = format!("{api_key_id}:{}", operation.identity.conversation);
    let tree_adapters: BTreeMap<u8, usize> = tree
        .iter()
        .enumerate()
        .filter_map(|(pos, id)| accounts.get(id).map(|e| (adapter_rank(e.adapter), pos)))
        .collect();

    let rows: Vec<(&MemoryAccount, Candidate, Option<DateTime<Utc>>)> = accounts
        .values()
        .filter_map(|entry| {
            evaluate_candidate(
                entry,
                route,
                operation,
                providers,
                pinned_id,
                tree,
                &tree_adapters,
                route_id,
                affinity.as_bytes(),
                now,
            )
        })
        .collect();
    let outcomes: Vec<Candidate> = rows.iter().map(|(_, c, _)| c.clone()).collect();
    let Some(chosen) = choose_candidate(&outcomes) else {
        return Err(Refusal::new(503, "code_account_unavailable"));
    };
    if !chosen.eligible() {
        return Err(unavailable_memory_refusal(&chosen, &rows, &outcomes, now));
    }
    let selected = rows
        .into_iter()
        .find(|(entry, _, _)| entry.account.id == chosen.account_id)
        .map(|(entry, _, _)| entry.clone())
        .ok_or_else(|| Refusal::new(503, "code_account_unavailable"))?;
    Ok((selected, outcomes))
}

#[allow(
    clippy::too_many_arguments,
    reason = "evaluates one in-memory account candidate against pool, tree, cooldown, and capacity rules"
)]
fn evaluate_candidate<'a>(
    entry: &'a MemoryAccount,
    route: &Route,
    operation: &Operation,
    providers: &[String],
    pinned_id: &str,
    tree: &[String],
    tree_adapters: &BTreeMap<u8, usize>,
    route_id: Uuid,
    affinity: &[u8],
    now: DateTime<Utc>,
) -> Option<(&'a MemoryAccount, Candidate, Option<DateTime<Utc>>)> {
    if !entry.account.enabled
        || entry.account.project_id != route.project_id
        || !entry.pool_ids.contains(&route.pool_id)
        || (!pinned_id.is_empty() && entry.account.id != pinned_id)
        || (pinned_id.is_empty() && entry.draining)
        || !providers.contains(&entry.account.provider_id)
        || !entry.account.models.contains(&operation.model)
    {
        return None;
    }
    let pos = tree
        .iter()
        .position(|id| id == &entry.account.id)
        .map_or(i32::MAX, |idx| i32::try_from(idx + 1).unwrap_or(i32::MAX));
    if let Some(&earlier_pos) = tree_adapters.get(&adapter_rank(entry.adapter)) {
        let earlier = i32::try_from(earlier_pos + 1).unwrap_or(i32::MAX);
        if earlier < pos {
            return None;
        }
    }
    let cooldown_retry = entry
        .cooldowns
        .iter()
        .filter(|(m, cd)| {
            cd.retry_at > now && (m.is_none() || m.as_deref() == Some(operation.model.as_str()))
        })
        .map(|(_, cd)| cd.retry_at)
        .max();
    let health_blocked = matches!(
        entry.account.health.as_str(),
        "unavailable" | "quota_limited"
    ) && entry
        .account
        .unavailable_until
        .is_none_or(|until| until > now);
    let allowance_blocked = !exhausted_resets(entry.account.allowance.as_ref(), now).is_empty();
    let busy = entry
        .max_concurrency
        .is_some_and(|cap| entry.active_generations >= cap);
    let cooling = cooldown_retry.is_some();
    let available = !health_blocked && !allowance_blocked && !cooling;
    let account_uuid = Uuid::parse_str(&entry.account.id).unwrap_or_else(|_| Uuid::nil());
    let candidate = Candidate {
        account_id: entry.account.id.clone(),
        available,
        cooldown: health_blocked || cooling,
        busy,
        position: pos,
        score: score(
            route_id,
            account_uuid,
            entry.weight,
            &operation.name,
            "code",
            &operation.model,
            affinity,
        ),
    };
    Some((entry, candidate, cooldown_retry))
}

fn unavailable_memory_refusal(
    chosen: &Candidate,
    rows: &[(&MemoryAccount, Candidate, Option<DateTime<Utc>>)],
    outcomes: &[Candidate],
    now: DateTime<Utc>,
) -> Refusal {
    if outcomes
        .iter()
        .any(|c| c.position == chosen.position && c.busy)
    {
        return Refusal {
            status: 429,
            code: "code_account_busy",
            retry_at: Some(now + Duration::seconds(1)),
        };
    }
    let deadlines: Vec<Option<DateTime<Utc>>> = rows
        .iter()
        .filter(|(_, c, _)| c.position == chosen.position)
        .map(|(entry, _, retry)| {
            let blocked = matches!(
                entry.account.health.as_str(),
                "unavailable" | "quota_limited"
            );
            if blocked && entry.account.unavailable_until.is_none() {
                return None;
            }
            let unavail = if blocked {
                entry.account.unavailable_until
            } else {
                None
            };
            blocking_deadline(now, unavail, *retry, entry.account.allowance.as_ref())
        })
        .collect();
    Refusal {
        status: 503,
        code: "code_account_unavailable",
        retry_at: earliest_recovery(now, &deadlines),
    }
}

pub fn account_evidence(
    accounts: &BTreeMap<String, MemoryAccount>,
    route: &Route,
    account_id: &str,
) -> ThreadAccountEvidence {
    let Some(entry) = accounts.get(account_id) else {
        return ThreadAccountEvidence::default();
    };
    let (cooldown_retry_at, cooldown_observed_at) = entry.cooldowns.values().fold(
        (None::<DateTime<Utc>>, None::<DateTime<Utc>>),
        |(r, o), cd| {
            (
                Some(r.map_or(cd.retry_at, |cur| cur.max(cd.retry_at))),
                Some(o.map_or(cd.observed_at, |cur| cur.max(cd.observed_at))),
            )
        },
    );
    ThreadAccountEvidence {
        eligible: entry.account.enabled && entry.pool_ids.contains(&route.pool_id),
        health: entry.account.health.clone(),
        health_observed_at: entry.account.health_observed_at,
        unavailable_until: entry.account.unavailable_until,
        allowance: entry.account.allowance.clone(),
        cooldown_retry_at,
        cooldown_observed_at,
    }
}
