use std::collections::HashSet;

use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};

use crate::behavior::{FALLBACK_BUDGET, FALLBACK_CONTEXT_WINDOW, Features, Selector};
use crate::error::{
    ATTEMPT_BUDGET_INCREASE_FORBIDDEN, Incompatibility, OPERATION_NOT_SUPPORTED, ROUTE_NOT_FOUND,
    RoutingError,
};
use crate::plan_order::{
    apply_bounded_cost, apply_supply, order_candidates, prepare_ranked_candidates, supply_query,
};
use crate::plan_rank::{RankedCandidate, evaluate_candidates};
use crate::policy::{EffectivePolicy, Preferences, STRATEGY_BOUNDED_COST, STRATEGY_CAPACITY};
use crate::selection::Attempt;
use crate::selectors::{PredicateResult, SelectorOutcome, select_targets};
use crate::signals::{
    CostBound, EstimatedCost, Performance, RoutingDiscount, RoutingPrice, SignalInputs, TokenDemand,
};
use crate::supply::{SupplyReader, budget_reason, order_slots};
use crate::types::{Eligibility, Provider, Route, Target};

pub trait SelectionSource {
    fn lookup_route(&self, slug: &str) -> Option<&Route>;
    fn lookup_provider(&self, id: &str) -> Option<&Provider>;
    fn resolve_policy(
        &self,
        route: &Route,
        key_id: &str,
        requested: Option<&Preferences>,
    ) -> Result<EffectivePolicy, RoutingError>;
}

pub type NamesFn<'a> = &'a dyn Fn() -> Vec<String>;
pub type DemandFn<'a> = &'a dyn Fn(&Provider, &Target) -> Option<TokenDemand>;
pub type PrepareFn<'a> =
    &'a dyn Fn(&Provider, &Target) -> Result<Option<CandidatePreparation>, PrepareError>;
pub type WorstCostFn<'a> = &'a dyn Fn(
    &Provider,
    &Target,
    Option<&RoutingPrice>,
    Option<&RoutingDiscount>,
) -> Option<CostBound>;

#[derive(Debug, Clone)]
pub struct PrepareError {
    pub incompatibility: Option<Incompatibility>,
    pub message: String,
}

impl PrepareError {
    pub fn unsupported(message: impl Into<String>) -> Self {
        Self {
            incompatibility: None,
            message: message.into(),
        }
    }

    pub fn incompatible(detail: Incompatibility) -> Self {
        let message = detail.message.clone();
        Self {
            incompatibility: Some(detail),
            message,
        }
    }
}

pub struct CandidatePreparation {
    pub parameters: Option<Vec<String>>,
    pub demand: Option<TokenDemand>,
}

#[derive(Default)]
#[allow(
    clippy::struct_excessive_bools,
    reason = "mirrors Go routing.Options independent boolean flags"
)]
pub struct Options<'a> {
    pub region: &'a str,
    pub key_id: &'a str,
    pub preferences: Option<&'a Preferences>,
    pub parameters: Option<NamesFn<'a>>,
    pub inputs: Option<&'a SignalInputs>,
    pub token_demand: Option<&'a TokenDemand>,
    pub demand: Option<DemandFn<'a>>,
    pub now: Option<DateTime<Utc>>,
    pub check_slots: bool,
    pub credential_eligibility: Option<&'a dyn Fn(&str) -> Eligibility>,
    pub prepare: Option<PrepareFn<'a>>,
    pub supply: Option<&'a dyn SupplyReader>,
    pub unhealthy: Option<&'a dyn Fn(&str) -> bool>,
    pub features: Option<&'a Features>,
    pub evaluate: Option<&'a dyn Fn(&Selector) -> PredicateResult>,
    pub permitted: Option<&'a dyn Fn(&Route) -> bool>,
    pub mirror: Option<&'a [u8]>,
    pub estimate_cost: bool,
    pub worst_cost: Option<WorstCostFn<'a>>,
    pub caller_cost_exempt: bool,
    pub live: bool,
    pub lazy_prepare: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Decision {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub incompatibility: Option<Incompatibility>,
    pub target_id: String,
    pub provider_id: String,
    pub upstream_model: String,
    pub eligible: bool,
    pub priority: i32,
    pub strategy: String,
    pub attempt: Option<i32>,
    pub credential_slot_id: Option<String>,
    pub reason: Option<String>,
    pub price: Option<RoutingPrice>,
    pub performance: Option<Performance>,
    pub vendor_id: Option<String>,
    pub metadata_observed_at: Option<DateTime<Utc>>,
    pub estimated_input_tokens: Option<i64>,
    pub requested_output_tokens: Option<i64>,
    pub context_length: Option<i64>,
    pub max_output_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub selector: Option<String>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub shadow: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub unhealthy: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub headroom: Option<f64>,
    pub max_cost: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub bounded_cost_fallback_reason: Option<String>,
    pub estimated_cost: Option<EstimatedCost>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Baseline {
    pub provider_id: String,
    pub upstream_model: String,
    pub vendor_id: String,
}

#[derive(Debug, Clone)]
pub struct Plan {
    pub attempts: Vec<Attempt>,
    pub decisions: Vec<Decision>,
    pub policy: EffectivePolicy,
    pub budget: i32,
    pub selectors: Vec<SelectorOutcome>,
    pub delegate: String,
    pub shadows: Vec<Attempt>,
    pub baseline: Option<Baseline>,
}

impl Plan {
    pub fn selected(&self) -> Option<&str> {
        self.selectors
            .iter()
            .find(|outcome| outcome.matched)
            .map(|outcome| outcome.id.as_str())
    }

    pub fn conditions(&self) -> Vec<String> {
        if !self.attempts.is_empty() || !self.delegate.is_empty() {
            return Vec::new();
        }
        let mut out = Vec::new();
        let mut seen = HashSet::new();
        for decision in &self.decisions {
            if decision.shadow {
                continue;
            }
            let Some(reason) = decision.reason.as_deref() else {
                continue;
            };
            let condition =
                if reason == "context_length_exceeded" || reason == "max_output_tokens_exceeded" {
                    Some(FALLBACK_CONTEXT_WINDOW)
                } else if budget_reason(reason) {
                    Some(FALLBACK_BUDGET)
                } else {
                    None
                };
            if let Some(cond) = condition
                && seen.insert(cond)
            {
                out.push(cond.to_owned());
            }
        }
        out
    }

    pub(crate) fn add_candidates(&mut self, rows: Vec<RankedCandidate>, check_slots: bool) {
        let mut ordinal = 0_i32;
        for row in rows {
            if row.shadow {
                if row.decision.eligible {
                    self.shadows.push(row.attempt);
                }
                self.decisions.push(row.decision);
                continue;
            }
            if !row.decision.eligible {
                self.decisions.push(row.decision);
                continue;
            }
            self.attempts.push(row.attempt);
            let count = if check_slots { row.slots.len() } else { 1 };
            for idx in 0..count {
                let mut decision = row.decision.clone();
                if check_slots {
                    decision.credential_slot_id = Some(row.slots[idx].id.clone());
                }
                ordinal += 1;
                if ordinal <= self.budget {
                    decision.attempt = Some(ordinal);
                } else {
                    decision.eligible = false;
                    decision.reason = Some("attempt_budget_exhausted".to_owned());
                }
                self.decisions.push(decision);
            }
            for skipped in row.skipped {
                let mut decision = row.decision.clone();
                decision.eligible = false;
                decision.credential_slot_id = Some(skipped.id);
                decision.reason = Some(skipped.reason);
                self.decisions.push(decision);
            }
        }
    }
}

pub fn select<S: SelectionSource + ?Sized>(
    source: &S,
    slug: &str,
    operation: &str,
    surface: &str,
    mode: &str,
    affinity: &[u8],
    options: &Options<'_>,
) -> Result<Plan, RoutingError> {
    let route = source
        .lookup_route(slug)
        .ok_or_else(|| RoutingError::selection(ROUTE_NOT_FOUND))?;
    if !route.operations.iter().any(|op| op == operation) {
        return Err(RoutingError::selection(OPERATION_NOT_SUPPORTED));
    }
    let policy = source.resolve_policy(route, options.key_id, options.preferences)?;
    if options
        .preferences
        .and_then(|p| p.max_attempts)
        .is_some_and(|m| m > route.max_attempts)
    {
        return Err(RoutingError::selection(ATTEMPT_BUDGET_INCREASE_FORBIDDEN));
    }
    let budget = policy.preferences.budget(route.max_attempts);
    let chosen = select_targets(source, route, operation, options);
    let mut plan = Plan {
        attempts: Vec::new(),
        decisions: Vec::new(),
        policy: policy.clone(),
        budget,
        selectors: chosen.trace.clone(),
        delegate: String::new(),
        shadows: Vec::new(),
        baseline: None,
    };
    if let Some(sel) = &chosen.selector
        && !sel.route.is_empty()
    {
        plan.delegate.clone_from(&sel.route);
        return Ok(plan);
    }
    let lazy_prepare = options.lazy_prepare
        && options.prepare.is_some()
        && !options.estimate_cost
        && policy.max_cost.is_none()
        && policy.strategy != STRATEGY_BOUNDED_COST;

    let mut rows = evaluate_candidates(
        source,
        route,
        operation,
        surface,
        mode,
        affinity,
        &policy,
        &chosen,
        options,
        lazy_prepare,
    )?;

    let capacity = policy.strategy == STRATEGY_CAPACITY;
    let query = supply_query(route, &rows, capacity && options.check_slots);
    if !query.is_empty() {
        let state = options.supply.and_then(|r| r.read_supply(&query));
        apply_supply(route, &mut rows, state.as_ref());
        for row in &mut rows {
            if capacity {
                order_slots(&mut row.slots, &row.attempt.upstream_model, state.as_ref());
            }
            if options.check_slots {
                row.attempt.slots = row.slots.iter().map(|s| s.id.clone()).collect();
            }
        }
    }
    if chosen
        .selector
        .as_ref()
        .is_some_and(|sel| !sel.tags.is_empty())
    {
        plan.baseline = compute_baseline(&rows, operation);
    }
    let mut ranked = apply_bounded_cost(
        rows,
        &policy.strategy,
        operation,
        options.caller_cost_exempt,
    );
    order_candidates(&mut ranked, &policy.strategy, operation);
    if lazy_prepare && prepare_ranked_candidates(&mut ranked, &policy, options) {
        order_candidates(&mut ranked, &policy.strategy, operation);
    }
    plan.add_candidates(ranked, options.check_slots);
    Ok(plan)
}

fn compute_baseline(rows: &[RankedCandidate], operation: &str) -> Option<Baseline> {
    let mut best: Option<(&RankedCandidate, Decimal)> = None;
    for row in rows {
        if row.shadow || (!row.decision.eligible && !row.allowed) {
            continue;
        }
        let Some(scalar) = row
            .decision
            .price
            .as_ref()
            .and_then(|p| p.scalar(operation))
        else {
            continue;
        };
        if best.is_none_or(|(_, cur)| scalar > cur) {
            best = Some((row, scalar));
        }
    }
    best.map(|(row, _)| Baseline {
        provider_id: row.attempt.provider_id.clone(),
        upstream_model: row.attempt.upstream_model.clone(),
        vendor_id: row.attempt.vendor_id.clone(),
    })
}

pub(crate) fn compute_estimated_cost(
    provider: &Provider,
    price: Option<&RoutingPrice>,
    discount: Option<&RoutingDiscount>,
    demand: Option<&TokenDemand>,
    now: DateTime<Utc>,
    worst: WorstCostFn<'_>,
    target: &Target,
) -> Option<EstimatedCost> {
    let price = price?;
    let demand = demand?;
    if provider.commitment_at(now).is_some() {
        return Some(EstimatedCost {
            minimum: "0".to_owned(),
            maximum: "0".to_owned(),
            currency: price.currency.clone(),
            priced_input_tokens: None,
            reserved_output_tokens: None,
        });
    }
    let bound = worst(provider, target, Some(price), discount)?;
    let input = demand
        .cost_input_tokens
        .unwrap_or(demand.estimated_input_tokens);
    let floor = price.cost_floor(input, discount)?;
    Some(EstimatedCost {
        minimum: floor.normalize().to_string(),
        maximum: bound.cost.normalize().to_string(),
        currency: price.currency.clone(),
        priced_input_tokens: bound.input_tokens,
        reserved_output_tokens: bound.output_tokens,
    })
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if signature"
)]
const fn is_false(v: &bool) -> bool {
    !*v
}
