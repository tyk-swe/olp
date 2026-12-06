use std::time::Duration;

use chrono::{DateTime, Utc};
use uuid::Uuid;

use crate::behavior::sampled;
use crate::error::{NO_ELIGIBLE_TARGETS, RoutingError};
use crate::metadata::ModelMetadata;
use crate::passthrough::PASSTHROUGH_OPERATION;
use crate::plan::{Decision, Options, SelectionSource, compute_estimated_cost};
use crate::plan_order::{
    apply_prepared, capacity_reason, constraint_reason, eligible_slots, no_slot_reason,
};
use crate::policy::{
    EffectivePolicy, STRATEGY_BOUNDED_COST, STRATEGY_LATENCY, STRATEGY_THROUGHPUT,
    decimal_less_or_equal, decimal_less_or_equal_parsed, provider_matches_selector,
};
use crate::selection::{Attempt, score, select_slots};
use crate::selectors::Selection;
use crate::signals::{CostBound, TokenDemand};
use crate::types::{Provider, Route, Slot, Target};

#[derive(Debug, Clone)]
pub(crate) struct SkippedSlot {
    pub id: String,
    pub reason: String,
}

#[derive(Debug, Clone)]
pub(crate) struct RankedCandidate {
    pub provider: Provider,
    pub target: Target,
    pub metadata: ModelMetadata,
    pub slots: Vec<Slot>,
    pub skipped: Vec<SkippedSlot>,
    pub attempt: Attempt,
    pub decision: Decision,
    pub order: usize,
    pub preference: i32,
    pub locality: i32,
    pub shadow: bool,
    pub bound: Option<CostBound>,
    pub cost_ranked: bool,
    pub allowed: bool,
}

struct EvalCtx<'a, S: SelectionSource + ?Sized> {
    source: &'a S,
    route: &'a Route,
    route_id: Uuid,
    operation: &'a str,
    surface: &'a str,
    mode: &'a str,
    affinity: &'a [u8],
    policy: &'a EffectivePolicy,
    chosen: &'a Selection,
    options: &'a Options<'a>,
    now: DateTime<Utc>,
    lazy_prepare: bool,
}

#[allow(
    clippy::too_many_arguments,
    reason = "internal candidate evaluator carries request context"
)]
pub(crate) fn evaluate_candidates<S: SelectionSource + ?Sized>(
    source: &S,
    route: &Route,
    operation: &str,
    surface: &str,
    mode: &str,
    affinity: &[u8],
    policy: &EffectivePolicy,
    chosen: &Selection,
    options: &Options<'_>,
    lazy_prepare: bool,
) -> Result<Vec<RankedCandidate>, RoutingError> {
    let now = options.now.unwrap_or_else(Utc::now);
    let route_id = route
        .resolve_uuid()
        .map_err(|_| RoutingError::selection(NO_ELIGIBLE_TARGETS))?;
    let ctx = EvalCtx {
        source,
        route,
        route_id,
        operation,
        surface,
        mode,
        affinity,
        policy,
        chosen,
        options,
        now,
        lazy_prepare,
    };
    Ok(route
        .targets
        .iter()
        .map(|target| evaluate_one(&ctx, target))
        .collect())
}

fn evaluate_one<S: SelectionSource + ?Sized>(
    ctx: &EvalCtx<'_, S>,
    target: &Target,
) -> RankedCandidate {
    let provider_opt = ctx.source.lookup_provider(&target.provider_id);
    let exists = provider_opt.is_some();
    let provider = provider_opt.cloned().unwrap_or_default();
    let (metadata, _) = provider.metadata(&target.provider_model);
    let order_len = ctx.policy.preferences.order.as_ref().map_or(0, Vec::len);
    let shadow = target.shadow.is_some();

    let owned_demand = if let Some(demand_fn) = ctx.options.demand
        && (!ctx.options.live
            || ctx.options.estimate_cost
            || metadata.context_length.is_some()
            || metadata.max_output_tokens.is_some())
    {
        demand_fn(&provider, target)
    } else {
        ctx.options.token_demand.cloned()
    };

    let (decision, discount) = build_initial_decision(
        ctx,
        target,
        &provider,
        &metadata,
        shadow,
        owned_demand.as_ref(),
    );
    let conn_region = if provider.identity.cloud_region.is_empty() {
        metadata.region.as_deref().unwrap_or("")
    } else {
        provider.identity.cloud_region.as_str()
    };
    let locality = i32::from(!ctx.options.region.is_empty() && conn_region != ctx.options.region);

    let mut row = RankedCandidate {
        attempt: Attempt {
            target_id: target.id.clone(),
            provider_id: target.provider_id.clone(),
            provider_revision_id: provider.revision_id.clone(),
            provider_kind: provider.identity.kind.clone(),
            upstream_model: target.provider_model.clone(),
            timeout: Duration::from_millis(u64::try_from(target.timeout.max(0)).unwrap_or(0)),
            priority: target.priority,
            score: 0.0,
            strategy: ctx.policy.strategy.clone(),
            policy_digest: ctx.policy.digest.clone(),
            vendor_id: provider.options.vendor_id.clone(),
            price: decision.price.clone(),
            discount,
            performance: decision.performance.clone(),
            slots: Vec::new(),
        },
        provider,
        target: target.clone(),
        metadata,
        slots: Vec::new(),
        skipped: Vec::new(),
        decision,
        order: order_len,
        preference: 0,
        locality,
        shadow,
        bound: None,
        cost_ranked: false,
        allowed: false,
    };

    let mut reason = qualify_candidate(ctx, &mut row, exists, owned_demand.as_ref());
    let target_uuid = if let Ok(id) = target.resolve_uuid() {
        id
    } else {
        reason = Some("target_unknown".to_owned());
        Uuid::nil()
    };
    if let Some(r) = reason {
        row.decision.reason = Some(r);
    } else {
        row.decision.eligible = true;
    }
    row.attempt.score = score(
        ctx.route_id,
        target_uuid,
        target.weight,
        ctx.operation,
        ctx.surface,
        ctx.mode,
        ctx.affinity,
    );
    row.preference = compute_preference(ctx.policy, row.decision.performance.as_ref());
    row
}

#[allow(
    clippy::cast_precision_loss,
    reason = "i64 performance thresholds compared to f64 metrics"
)]
fn compute_preference(policy: &EffectivePolicy, perf: Option<&crate::signals::Performance>) -> i32 {
    if policy.strategy == STRATEGY_LATENCY
        && let Some(max_lat) = policy.preferences.preferred_max_latency_ms
        && perf.is_none_or(|p| p.latency_ms > max_lat as f64)
    {
        return 1;
    }
    if policy.strategy == STRATEGY_THROUGHPUT
        && let Some(min_tput) = policy.preferences.preferred_min_throughput
        && perf
            .and_then(|p| p.throughput)
            .is_none_or(|t| t < min_tput as f64)
    {
        return 1;
    }
    0
}

fn build_initial_decision<S: SelectionSource + ?Sized>(
    ctx: &EvalCtx<'_, S>,
    target: &Target,
    provider: &Provider,
    metadata: &ModelMetadata,
    shadow: bool,
    demand: Option<&TokenDemand>,
) -> (Decision, Option<crate::signals::RoutingDiscount>) {
    let price = ctx.options.inputs.and_then(|inputs| {
        inputs.price(
            &provider.identity.kind,
            &provider.id,
            &provider.options.vendor_id,
            &target.provider_model,
            ctx.operation,
            ctx.now,
        )
    });
    let discount = ctx.options.inputs.and_then(|inputs| {
        inputs.discount(
            &provider.identity.kind,
            &provider.id,
            &provider.options.vendor_id,
            ctx.now,
        )
    });
    let estimated_cost = if ctx.options.estimate_cost
        && let Some(worst) = ctx.options.worst_cost
    {
        compute_estimated_cost(
            provider,
            price.as_ref(),
            discount.as_ref(),
            demand,
            ctx.now,
            worst,
            target,
        )
    } else {
        None
    };
    let performance = ctx.options.inputs.and_then(|inputs| {
        inputs.metrics(
            &provider.id,
            &target.provider_model,
            ctx.operation,
            ctx.mode,
            ctx.now,
        )
    });
    let decision = Decision {
        incompatibility: None,
        target_id: target.id.clone(),
        provider_id: target.provider_id.clone(),
        upstream_model: target.provider_model.clone(),
        eligible: false,
        priority: target.priority,
        strategy: ctx.policy.strategy.clone(),
        attempt: None,
        credential_slot_id: None,
        reason: None,
        price,
        performance,
        vendor_id: (!provider.options.vendor_id.is_empty())
            .then(|| provider.options.vendor_id.clone()),
        metadata_observed_at: metadata.observed_at,
        estimated_input_tokens: demand.map(|d| d.estimated_input_tokens),
        requested_output_tokens: demand.and_then(|d| d.max_output_tokens),
        context_length: metadata.context_length,
        max_output_tokens: metadata.max_output_tokens,
        selector: ctx
            .chosen
            .selector
            .as_ref()
            .filter(|_| !shadow)
            .map(|s| s.id.clone()),
        shadow,
        unhealthy: ctx
            .options
            .unhealthy
            .is_some_and(|check| check(&target.provider_id)),
        headroom: None,
        max_cost: ctx.policy.max_cost.clone(),
        bounded_cost_fallback_reason: None,
        estimated_cost,
    };
    (decision, discount)
}

fn qualify_candidate<S: SelectionSource + ?Sized>(
    ctx: &EvalCtx<'_, S>,
    row: &mut RankedCandidate,
    exists: bool,
    demand: Option<&TokenDemand>,
) -> Option<String> {
    let mut reason = qualify_static(ctx, row, exists, demand);
    if let Some(order_list) = &ctx.policy.preferences.order
        && let Some(index) = order_list
            .iter()
            .position(|sel| provider_matches_selector(sel, &row.provider))
    {
        row.order = index;
    }
    let order_len = ctx.policy.preferences.order.as_ref().map_or(0, Vec::len);
    if reason.is_none()
        && ctx.policy.preferences.allow_fallbacks == Some(false)
        && order_len > 0
        && row.order == order_len
    {
        reason = Some("outside_preferred_order".to_owned());
    }
    if reason.is_none() && ctx.options.check_slots {
        reason = qualify_slots(ctx, row);
    }
    if reason.is_none() && ctx.options.prepare.is_some() && !ctx.lazy_prepare {
        reason = apply_prepared(row, ctx.policy, ctx.options, ctx.now);
    }
    if reason.is_none() {
        reason = qualify_cost_bound(ctx, row);
    }
    reason
}

fn qualify_static<S: SelectionSource + ?Sized>(
    ctx: &EvalCtx<'_, S>,
    row: &mut RankedCandidate,
    exists: bool,
    demand: Option<&TokenDemand>,
) -> Option<String> {
    let mut reason = if !exists {
        Some("target_unknown".to_owned())
    } else if !row.provider.enabled {
        Some("provider_not_active".to_owned())
    } else if !(row.provider.supports(
        &row.target.provider_model,
        ctx.operation,
        ctx.surface,
        ctx.mode,
    ) || (ctx.route.is_passthrough() && ctx.operation == PASSTHROUGH_OPERATION))
    {
        Some("capability_not_certified".to_owned())
    } else if row.shadow
        && !ctx.options.mirror.is_some_and(|seed| {
            row.target
                .shadow
                .as_ref()
                .is_some_and(|sh| sampled(&row.target.id, seed, sh.sample_rate))
        })
    {
        Some("shadow_not_sampled".to_owned())
    } else if !row.shadow && !ctx.chosen.admits(&row.target) {
        Some("selector_excluded".to_owned())
    } else {
        None
    };

    if reason.as_deref() == Some("selector_excluded") {
        row.allowed = capacity_reason(&row.metadata, demand).is_none()
            && constraint_reason(
                ctx.policy,
                &row.provider,
                &row.metadata,
                row.decision.price.as_ref(),
                ctx.options.parameters,
            )
            .is_none();
    }
    if reason.is_none() {
        reason = capacity_reason(&row.metadata, demand);
    }
    if reason.is_none() {
        reason = constraint_reason(
            ctx.policy,
            &row.provider,
            &row.metadata,
            row.decision.price.as_ref(),
            ctx.options.parameters,
        );
    }
    reason
}

fn qualify_slots<S: SelectionSource + ?Sized>(
    ctx: &EvalCtx<'_, S>,
    row: &mut RankedCandidate,
) -> Option<String> {
    if let Some(net) = &row.provider.options.network
        && !net.credential_id.is_empty()
        && let Some(elig_fn) = ctx.options.credential_eligibility
    {
        let elig = elig_fn(&net.credential_id);
        if !elig.is_eligible() {
            return Some(format!("network_credential_{}", elig.as_str()));
        }
    }
    let selected = select_slots(
        &row.provider,
        &row.target.provider_model,
        ctx.route,
        ctx.options.key_id,
        ctx.operation,
        ctx.surface,
        ctx.mode,
        ctx.affinity,
    );
    let (slots, skipped) = eligible_slots(selected, ctx.options.credential_eligibility);
    row.slots = slots;
    row.skipped = skipped;
    if row.slots.is_empty() {
        return Some(no_slot_reason(&row.skipped));
    }
    None
}

fn qualify_cost_bound<S: SelectionSource + ?Sized>(
    ctx: &EvalCtx<'_, S>,
    row: &mut RankedCandidate,
) -> Option<String> {
    if let Some(worst) = ctx.options.worst_cost
        && (ctx.policy.max_cost.is_some()
            || (ctx.policy.strategy == STRATEGY_BOUNDED_COST && ctx.operation == "generation"))
    {
        row.bound = worst(
            &row.provider,
            &row.target,
            row.decision.price.as_ref(),
            row.attempt.discount.as_ref(),
        );
    }
    if ctx.policy.max_cost.is_some()
        && ctx.options.worst_cost.is_some()
        && row.provider.commitment_at(ctx.now).is_none()
    {
        let within = row.bound.as_ref().is_some_and(|bound| {
            let cost_str = bound.cost.normalize().to_string();
            if ctx.policy.max_cost_dec.is_some() {
                decimal_less_or_equal_parsed(Some(&cost_str), ctx.policy.max_cost_dec)
            } else {
                decimal_less_or_equal(Some(&cost_str), ctx.policy.max_cost.as_deref())
            }
        });
        if !within {
            return Some("cost_limit_exceeded".to_owned());
        }
    }
    None
}
