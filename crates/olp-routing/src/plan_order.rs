use std::cmp::Ordering;
use std::collections::{HashMap, HashSet};

use chrono::{DateTime, Utc};
use rust_decimal::Decimal;

use crate::metadata::ModelMetadata;
use crate::plan::{CandidatePreparation, Options, compute_estimated_cost};
use crate::plan_rank::{RankedCandidate, SkippedSlot};
use crate::policy::{
    EffectivePolicy, STRATEGY_BOUNDED_COST, STRATEGY_CAPACITY, STRATEGY_LATENCY, STRATEGY_PRICE,
    STRATEGY_THROUGHPUT, any_selector_matches, decimal_less_or_equal_parsed,
};
use crate::signals::{RoutingPrice, TokenDemand};
use crate::supply::{SpendCap, SupplyQuery, SupplySlot, SupplyState, compare_known};
use crate::types::{Eligibility, Provider, Route, Slot};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
struct CostTier {
    unhealthy: bool,
    shadow: bool,
    priority: i32,
    locality: i32,
    order: usize,
    preference: i32,
}

impl RankedCandidate {
    const fn cost_tier(&self) -> CostTier {
        CostTier {
            unhealthy: self.decision.unhealthy,
            shadow: self.shadow,
            priority: self.attempt.priority,
            locality: self.locality,
            order: self.order,
            preference: self.preference,
        }
    }
}

pub(crate) fn apply_bounded_cost(
    rows: Vec<RankedCandidate>,
    strategy: &str,
    operation: &str,
    caller_cost_exempt: bool,
) -> Vec<RankedCandidate> {
    if strategy != STRATEGY_BOUNDED_COST || rows.len() < 2 {
        return rows;
    }
    let mut tiers: HashMap<CostTier, (usize, usize)> = HashMap::new();
    for row in &rows {
        if !row.decision.eligible {
            continue;
        }
        let entry = tiers.entry(row.cost_tier()).or_insert((0, 0));
        entry.0 += 1;
        if row.bound.is_some() {
            entry.1 += 1;
        }
    }
    rows.into_iter()
        .map(|mut row| {
            let (eligible, bounded) = tiers.get(&row.cost_tier()).copied().unwrap_or((0, 0));
            if !row.decision.eligible || eligible < 2 {
                return row;
            }
            if operation != "generation" {
                row.decision.bounded_cost_fallback_reason =
                    Some("operation_not_generation".to_owned());
            } else if caller_cost_exempt || bounded < 2 {
                row.decision.bounded_cost_fallback_reason =
                    Some("insufficient_cost_bounds".to_owned());
            } else if row.bound.is_none() {
                row.decision.bounded_cost_fallback_reason = Some("cost_bound_unknown".to_owned());
            } else {
                row.cost_ranked = true;
            }
            row
        })
        .collect()
}

pub(crate) fn order_candidates(rows: &mut [RankedCandidate], strategy: &str, operation: &str) {
    let scalars: Vec<Option<Decimal>> = if strategy == STRATEGY_PRICE {
        rows.iter()
            .map(|r| r.decision.price.as_ref().and_then(|p| p.scalar(operation)))
            .collect()
    } else {
        Vec::new()
    };
    let mut indexed: Vec<(usize, RankedCandidate)> = rows.iter().cloned().enumerate().collect();
    indexed.sort_by(|(ia, a), (ib, b)| {
        b.decision
            .eligible
            .cmp(&a.decision.eligible)
            .then_with(|| a.decision.unhealthy.cmp(&b.decision.unhealthy))
            .then_with(|| a.attempt.priority.cmp(&b.attempt.priority))
            .then_with(|| a.locality.cmp(&b.locality))
            .then_with(|| a.order.cmp(&b.order))
            .then_with(|| a.preference.cmp(&b.preference))
            .then_with(|| {
                compare_strategy(
                    strategy,
                    a,
                    b,
                    scalars.get(*ia).copied().flatten(),
                    scalars.get(*ib).copied().flatten(),
                )
            })
            .then_with(|| b.attempt.score.total_cmp(&a.attempt.score))
    });
    for (slot, (_, item)) in rows.iter_mut().zip(indexed) {
        *slot = item;
    }
}

fn compare_strategy(
    strategy: &str,
    a: &RankedCandidate,
    b: &RankedCandidate,
    a_scalar: Option<Decimal>,
    b_scalar: Option<Decimal>,
) -> Ordering {
    match strategy {
        STRATEGY_CAPACITY => compare_known(a.decision.headroom, b.decision.headroom),
        STRATEGY_BOUNDED_COST => match (a.cost_ranked, b.cost_ranked) {
            (true, false) => Ordering::Less,
            (false, true) => Ordering::Greater,
            (false, false) => Ordering::Equal,
            (true, true) => {
                let ac = a.bound.as_ref().map(|x| x.cost);
                let bc = b.bound.as_ref().map(|x| x.cost);
                ac.cmp(&bc)
            }
        },
        STRATEGY_PRICE => match (a_scalar, b_scalar) {
            (Some(av), Some(bv)) => av.cmp(&bv),
            (Some(_), None) => Ordering::Less,
            (None, Some(_)) => Ordering::Greater,
            (None, None) => Ordering::Equal,
        },
        STRATEGY_LATENCY => match (&a.decision.performance, &b.decision.performance) {
            (Some(ap), Some(bp)) => ap.latency_ms.total_cmp(&bp.latency_ms),
            (Some(_), None) => Ordering::Less,
            (None, Some(_)) => Ordering::Greater,
            (None, None) => Ordering::Equal,
        },
        STRATEGY_THROUGHPUT => {
            let at = a.decision.performance.as_ref().and_then(|p| p.throughput);
            let bt = b.decision.performance.as_ref().and_then(|p| p.throughput);
            compare_known(at, bt)
        }
        _ => Ordering::Equal,
    }
}

pub(crate) fn eligible_slots(
    slots: Vec<Slot>,
    eligibility: Option<&dyn Fn(&str) -> Eligibility>,
) -> (Vec<Slot>, Vec<SkippedSlot>) {
    let Some(check) = eligibility else {
        return (slots, Vec::new());
    };
    let mut kept = Vec::with_capacity(slots.len());
    let mut skipped = Vec::new();
    for slot in slots {
        if let Some(cred_id) = &slot.credential_id {
            let elig = check(cred_id);
            if !elig.is_eligible() {
                skipped.push(SkippedSlot {
                    id: slot.id,
                    reason: format!("credential_{}", elig.as_str()),
                });
                continue;
            }
        }
        kept.push(slot);
    }
    (kept, skipped)
}

pub(crate) fn no_slot_reason(skipped: &[SkippedSlot]) -> String {
    if skipped.is_empty() || skipped.iter().any(|slot| slot.reason != skipped[0].reason) {
        return "no_eligible_credentials".to_owned();
    }
    skipped[0].reason.clone()
}

pub(crate) fn supply_query(route: &Route, rows: &[RankedCandidate], capacity: bool) -> SupplyQuery {
    let mut query = SupplyQuery::default();
    if let Some(budget) = &route.behavior.budget
        && !route.behavior.caller_cost_exempt
    {
        query.caps.push(SpendCap {
            owner_id: route.id.clone(),
            limits: budget.clone(),
        });
    }
    let mut seen = HashSet::new();
    for row in rows {
        if !row.decision.eligible {
            continue;
        }
        if !route.behavior.caller_cost_exempt
            && let Some(costs) = row.provider.supply().costs()
            && seen.insert(row.provider.id.clone())
        {
            query.caps.push(SpendCap {
                owner_id: row.provider.id.clone(),
                limits: costs,
            });
        }
        for slot in &row.slots {
            if !route.behavior.caller_cost_exempt
                && let Some(costs) = slot.limits.supply.costs()
                && seen.insert(slot.id.clone())
            {
                query.caps.push(SpendCap {
                    owner_id: slot.id.clone(),
                    limits: costs,
                });
            }
            if capacity {
                query.slots.push(SupplySlot {
                    provider: row.provider.clone(),
                    slot: slot.clone(),
                    model: row.attempt.upstream_model.clone(),
                });
            }
        }
    }
    query
}

pub(crate) fn apply_supply(
    route: &Route,
    rows: &mut [RankedCandidate],
    state: Option<&SupplyState>,
) {
    let route_reason = if route.behavior.budget.is_some() && !route.behavior.caller_cost_exempt {
        state.map_or_else(
            || Some("route_budget_unavailable".to_owned()),
            |s| s.spend_reason(&route.id, "route"),
        )
    } else {
        None
    };

    for row in rows {
        if !row.decision.eligible {
            continue;
        }
        let mut reason = route_reason.clone();
        if !route.behavior.caller_cost_exempt
            && reason.is_none()
            && row.provider.supply().costs().is_some()
        {
            reason = state.map_or_else(
                || Some("connection_budget_unavailable".to_owned()),
                |s| s.spend_reason(&row.attempt.provider_id, "connection"),
            );
        }
        if !route.behavior.caller_cost_exempt && reason.is_none() && !row.slots.is_empty() {
            let skipped_before = row.skipped.len();
            let mut kept = Vec::with_capacity(row.slots.len());
            for slot in row.slots.drain(..) {
                if slot.limits.supply.costs().is_some() {
                    let why = state.map_or_else(
                        || Some("slot_budget_unavailable".to_owned()),
                        |s| s.spend_reason(&slot.id, "slot"),
                    );
                    if let Some(why) = why {
                        row.skipped.push(SkippedSlot {
                            id: slot.id,
                            reason: why,
                        });
                        continue;
                    }
                }
                kept.push(slot);
            }
            row.slots = kept;
            if row.slots.is_empty() && row.skipped.len() > skipped_before {
                reason = Some(row.skipped[skipped_before].reason.clone());
            }
        }
        if let Some(r) = reason {
            row.decision.eligible = false;
            row.decision.reason = Some(r);
            continue;
        }
        for slot in &row.slots {
            if let Some(fraction) =
                state.and_then(|s| s.headroom_for(&slot.id, &row.attempt.upstream_model))
                && row.decision.headroom.is_none_or(|cur| fraction > cur)
            {
                row.decision.headroom = Some(fraction);
            }
        }
    }
}

pub(crate) fn capacity_reason(m: &ModelMetadata, demand: Option<&TokenDemand>) -> Option<String> {
    let demand = demand?;
    if let Some(ctx_len) = m.context_length {
        if demand.estimated_input_tokens > ctx_len {
            return Some("context_length_exceeded".to_owned());
        }
        if let Some(max_out) = demand.max_output_tokens
            && demand.estimated_input_tokens.saturating_add(max_out) > ctx_len
        {
            return Some("context_length_exceeded".to_owned());
        }
    }
    if let (Some(model_max), Some(req_max)) = (m.max_output_tokens, demand.max_output_tokens)
        && req_max > model_max
    {
        return Some("max_output_tokens_exceeded".to_owned());
    }
    None
}

pub(crate) fn constraint_reason(
    policy: &EffectivePolicy,
    provider: &Provider,
    m: &ModelMetadata,
    price: Option<&RoutingPrice>,
    parameters: Option<&dyn Fn() -> Vec<String>>,
) -> Option<String> {
    for (idx, c) in policy.constraints.iter().enumerate() {
        if c.only.is_some() && !any_selector_matches(c.only.as_deref(), provider) {
            return Some("provider_not_allowed".to_owned());
        }
        if any_selector_matches(c.ignore.as_deref(), provider) {
            return Some("provider_ignored".to_owned());
        }
        if !fact_allowed(c.regions.as_deref(), m.region.as_deref()) {
            return Some("region_not_allowed".to_owned());
        }
        if !fact_allowed(c.quantizations.as_deref(), m.quantization.as_deref()) {
            return Some("quantization_not_allowed".to_owned());
        }
        if c.deny_data_collection == Some(true)
            && (m.data_collection != Some(false) || m.source.is_none() || m.observed_at.is_none())
        {
            return Some("data_collection_not_allowed".to_owned());
        }
        if c.require_zero_data_retention == Some(true)
            && (m.zero_data_retention != Some(true)
                || m.source.is_none()
                || m.observed_at.is_none())
        {
            return Some("zero_data_retention_required".to_owned());
        }
        if c.require_parameters == Some(true)
            && let Some(get_names) = parameters
        {
            let names = get_names();
            if !names.is_empty() {
                let Some(supported) = &m.supported_parameters else {
                    return Some("parameters_unknown".to_owned());
                };
                if names.iter().any(|name| !supported.contains(name)) {
                    return Some("parameter_not_supported".to_owned());
                }
            }
        }
        if let Some(ceiling) = policy.ceilings.get(idx)
            && ceiling.active
        {
            let ok = !ceiling.invalid
                && price.is_some_and(|p| {
                    decimal_less_or_equal_parsed(p.input_per_million.as_deref(), ceiling.input)
                        && decimal_less_or_equal_parsed(
                            p.output_per_million.as_deref(),
                            ceiling.output,
                        )
                        && decimal_less_or_equal_parsed(p.unit_price.as_deref(), ceiling.unit)
                });
            if !ok {
                return Some("price_ceiling_exceeded_or_unknown".to_owned());
            }
        }
    }
    None
}

fn fact_allowed(allowed: Option<&[String]>, fact: Option<&str>) -> bool {
    allowed.is_none_or(|list| fact.is_some_and(|f| list.iter().any(|item| item == f)))
}

pub fn check_prepared(
    policy: &EffectivePolicy,
    provider: &Provider,
    model: &str,
    price: Option<&RoutingPrice>,
    prepared: Option<&CandidatePreparation>,
) -> Option<String> {
    let prepared = prepared?;
    let (metadata, _) = provider.metadata(model);
    if let Some(reason) = capacity_reason(&metadata, prepared.demand.as_ref()) {
        return Some(reason);
    }
    let names_fn = || prepared.parameters.clone().unwrap_or_default();
    let names_opt = prepared
        .parameters
        .as_ref()
        .map(|_| &names_fn as &dyn Fn() -> Vec<String>);
    constraint_reason(policy, provider, &metadata, price, names_opt)
}

pub(crate) fn prepare_ranked_candidates(
    rows: &mut [RankedCandidate],
    policy: &EffectivePolicy,
    options: &Options<'_>,
) -> bool {
    let now = options.now.unwrap_or_else(Utc::now);
    let mut found_primary = false;
    let mut any_failed = false;
    for row in rows {
        if !row.decision.eligible {
            continue;
        }
        if !row.shadow && found_primary {
            continue;
        }
        if let Some(reason) = apply_prepared(row, policy, options, now) {
            row.decision.eligible = false;
            row.decision.reason = Some(reason);
            any_failed = true;
            continue;
        }
        if !row.shadow {
            found_primary = true;
        }
    }
    any_failed
}

pub(crate) fn apply_prepared(
    row: &mut RankedCandidate,
    policy: &EffectivePolicy,
    options: &Options<'_>,
    now: DateTime<Utc>,
) -> Option<String> {
    let prepare = options.prepare?;
    let prepared = match prepare(&row.provider, &row.target) {
        Ok(Some(p)) => p,
        Ok(None) => return None,
        Err(err) => {
            if let Some(detail) = err.incompatibility {
                let code = detail.code.clone();
                row.decision.incompatibility = Some(detail);
                return Some(code);
            }
            return Some("unsupported_request_semantics".to_owned());
        }
    };
    let mut reason = capacity_reason(&row.metadata, prepared.demand.as_ref());
    if reason.is_none() {
        let names_fn = || prepared.parameters.clone().unwrap_or_default();
        let names_opt = prepared
            .parameters
            .as_ref()
            .map(|_| &names_fn as &dyn Fn() -> Vec<String>);
        reason = constraint_reason(
            policy,
            &row.provider,
            &row.metadata,
            row.decision.price.as_ref(),
            names_opt,
        );
    }
    if let Some(demand) = &prepared.demand {
        row.decision.estimated_input_tokens = Some(demand.estimated_input_tokens);
        row.decision.requested_output_tokens = demand.max_output_tokens;
        if options.estimate_cost
            && let Some(worst) = options.worst_cost
        {
            row.decision.estimated_cost = compute_estimated_cost(
                &row.provider,
                row.decision.price.as_ref(),
                row.attempt.discount.as_ref(),
                Some(demand),
                now,
                worst,
                &row.target,
            );
        }
    }
    reason
}
