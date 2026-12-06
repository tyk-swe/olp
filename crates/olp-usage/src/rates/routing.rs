use std::sync::Arc;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::event::AttemptUsage;
use crate::util::bigint::{BigRat, BigUint};

use super::eval::apply_markup_units;
use super::money::{COST_DIGITS, COST_UNIT, Cost, PER_MILLION, clamp_cost};
use super::parse::{ParsedTier, PriceRates, parse_rates, scaled_decimal};
use super::price::Price;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RoutingPrice {
    #[serde(flatten)]
    pub price: Price,
    pub revision_id: String,
    pub revision: i32,
    pub effective_at: DateTime<Utc>,
    pub scope_priority: i32,
    #[serde(skip)]
    rates: Option<Arc<PriceRates>>,
}

impl RoutingPrice {
    pub fn new(mut loaded: Self) -> Self {
        loaded.rates = Some(Arc::new(parse_rates(&loaded.price)));
        loaded.scope_priority = scope_priority(
            loaded.price.provider_id.as_deref(),
            loaded.price.vendor_id.as_deref(),
        );
        loaded
    }

    pub fn from_parts(
        price: Price,
        revision_id: String,
        revision: i32,
        effective_at: DateTime<Utc>,
    ) -> Self {
        Self::new(Self {
            price,
            revision_id,
            revision,
            effective_at,
            scope_priority: 0,
            rates: None,
        })
    }

    fn parsed_rates(&self) -> Arc<PriceRates> {
        self.rates
            .clone()
            .unwrap_or_else(|| Arc::new(parse_rates(&self.price)))
    }

    pub fn cost(
        &self,
        usage: &AttemptUsage,
        started_at: DateTime<Utc>,
        successful: bool,
        discount: Option<&RoutingDiscount>,
    ) -> Option<Cost> {
        let mult = discount.and_then(|d| d.multiplier_units.as_ref());
        self.parsed_rates()
            .cost(usage, started_at, successful, mult)
    }

    pub fn cost_bound(
        &self,
        input: i64,
        output: i64,
        generation: bool,
        at: DateTime<Utc>,
        discount: Option<&RoutingDiscount>,
    ) -> Option<Cost> {
        let r = self.parsed_rates();
        let window = r.window_at(at);
        cost_bound_through_tiers(&r, input, output, generation, discount, window, &r.tiers)
    }

    pub fn cost_floor(
        &self,
        input: i64,
        at: DateTime<Utc>,
        discount: Option<&RoutingDiscount>,
    ) -> Option<Cost> {
        let r = self.parsed_rates();
        if !r.valid {
            return None;
        }
        let rates = r.select_rates(Some(input));
        if !rates.input_head() {
            return None;
        }
        let rate = rates.min_input_rate()?;
        let clamped_input = u64::try_from(input.max(0)).ok()?;
        let mut floor = rate
            .mul_u64(clamped_input)
            .div_rem(&BigUint::from_u64(PER_MILLION))
            .0;
        if let Some(ref per_req) = r.per_request {
            floor = floor.add(per_req);
        }
        if let Some(window) = r.window_at(at) {
            floor = floor.mul(window).div_rem(&COST_UNIT).0;
        }
        if let Some(mult) = discount.and_then(|d| d.multiplier_units.as_ref()) {
            floor = floor.mul(mult).div_rem(&COST_UNIT).0;
        }
        Some(clamp_cost(floor))
    }

    pub fn workflow_model_cost_bound(
        &self,
        input: i64,
        output: i64,
        discount: Option<&RoutingDiscount>,
    ) -> Option<Cost> {
        if input < 1 || output < 1 {
            return None;
        }
        for fee in self.price.tool_calls.values() {
            let cost = Cost::parse(fee)?;
            if !cost.is_zero() {
                return None;
            }
        }
        let r = self.parsed_rates();
        let window = r.maximum_window();
        cost_bound_through_tiers(&r, input, output, true, discount, window, &r.tiers)
    }

    pub fn scalar(&self, operation: &str) -> Option<BigRat> {
        let amounts: Vec<Option<&str>> = match operation {
            "generation" | "decision" => vec![
                self.price.input_per_million.as_deref(),
                self.price.output_per_million.as_deref(),
            ],
            "embeddings" => vec![self.price.input_per_million.as_deref()],
            "search" => vec![self.price.per_request.as_deref()],
            _ => vec![self.price.unit_price.as_deref()],
        };
        let mut total = BigRat::zero();
        for amount in amounts {
            let text = amount?;
            let val = BigRat::parse_non_negative_decimal(text)?;
            total = total.add(&val);
        }
        Some(total)
    }
}

fn cost_bound_single(
    r: &PriceRates,
    input: i64,
    output: i64,
    generation: bool,
    discount: Option<&RoutingDiscount>,
    window: Option<&BigUint>,
) -> Option<Cost> {
    if !r.valid {
        return None;
    }
    let rates = r.select_rates(Some(input));
    if !rates.input_head() || (generation && !rates.output_head()) {
        return None;
    }
    let in_rate = rates.max_input_rate()?;
    let in_tokens = u64::try_from(input.max(0)).ok()?;
    let mut bound = ceil_per_million(in_tokens, in_rate);
    if generation {
        let out_rate = rates.max_output_rate()?;
        let out_tokens = u64::try_from(output.max(0)).ok()?;
        bound = bound.add(&ceil_per_million(out_tokens, out_rate));
    }
    if let Some(ref per_req) = r.per_request {
        bound = bound.add(per_req);
    }
    if let Some(win) = window {
        bound = bound.mul(win).div_ceil(&COST_UNIT);
    }
    if let Some(mult) = discount.and_then(|d| d.multiplier_units.as_ref()) {
        bound = bound.mul(mult).div_ceil(&COST_UNIT);
    }
    Some(clamp_cost(bound))
}

fn cost_bound_through_tiers(
    r: &PriceRates,
    input: i64,
    output: i64,
    generation: bool,
    discount: Option<&RoutingDiscount>,
    window: Option<&BigUint>,
    tiers: &[ParsedTier],
) -> Option<Cost> {
    let Some((first, rest)) = tiers.split_first() else {
        return cost_bound_single(r, input, output, generation, discount, window);
    };
    let bound = cost_bound_through_tiers(r, input, output, generation, discount, window, rest)?;
    if first.above >= input {
        return Some(bound);
    }
    let prior = cost_bound_single(r, first.above, output, generation, discount, window)?;
    Some(if prior > bound { prior } else { bound })
}

fn ceil_per_million(tokens: u64, rate: &BigUint) -> BigUint {
    rate.mul_u64(tokens)
        .div_ceil(&BigUint::from_u64(PER_MILLION))
}

const fn scope_priority(provider_id: Option<&str>, vendor_id: Option<&str>) -> i32 {
    match (provider_id.is_some(), vendor_id.is_some()) {
        (true, true) => 3,
        (true, false) => 2,
        (false, true) => 1,
        (false, false) => 0,
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RoutingDiscount {
    pub id: String,
    pub provider_kind: String,
    pub vendor_id: Option<String>,
    pub provider_id: Option<String>,
    pub multiplier: String,
    pub effective_at: DateTime<Utc>,
    pub created_at: DateTime<Utc>,
    #[serde(skip)]
    pub(crate) multiplier_units: Option<BigUint>,
}

impl RoutingDiscount {
    pub fn new(mut loaded: Self) -> Result<Self, String> {
        let units = scaled_decimal(&loaded.multiplier, COST_DIGITS).ok_or_else(|| {
            format!(
                "stored discount multiplier {:?} is invalid",
                loaded.multiplier
            )
        })?;
        loaded.multiplier_units = Some(units);
        Ok(loaded)
    }

    pub fn from_parts(
        id: String,
        provider_kind: String,
        vendor_id: Option<String>,
        provider_id: Option<String>,
        multiplier: String,
        effective_at: DateTime<Utc>,
        created_at: DateTime<Utc>,
    ) -> Result<Self, String> {
        Self::new(Self {
            id,
            provider_kind,
            vendor_id,
            provider_id,
            multiplier,
            effective_at,
            created_at,
            multiplier_units: None,
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RoutingCardRevision {
    pub id: String,
    pub revision: i32,
    pub markup: String,
    pub effective_at: DateTime<Utc>,
    #[serde(default)]
    pub prices: Vec<RoutingPrice>,
    #[serde(skip)]
    markup_units: Option<BigUint>,
}

impl RoutingCardRevision {
    pub fn new(mut loaded: Self) -> Result<Self, String> {
        let units = scaled_decimal(&loaded.markup, COST_DIGITS)
            .ok_or_else(|| format!("stored rate card markup {:?} is invalid", loaded.markup))?;
        loaded.markup_units = Some(units);
        Ok(loaded)
    }

    pub fn from_parts(
        id: String,
        revision: i32,
        markup: String,
        effective_at: DateTime<Utc>,
        prices: Vec<RoutingPrice>,
    ) -> Result<Self, String> {
        Self::new(Self {
            id,
            revision,
            markup,
            effective_at,
            prices,
            markup_units: None,
        })
    }

    pub fn explicit(
        &self,
        kind: &str,
        vendor: &str,
        model: &str,
        operation: &str,
    ) -> Option<&RoutingPrice> {
        let mut found: Option<&RoutingPrice> = None;
        for candidate in &self.prices {
            if candidate.price.provider_kind != kind
                || candidate.price.model != model
                || candidate.price.operation != operation
                || candidate
                    .price
                    .vendor_id
                    .as_deref()
                    .is_some_and(|v| v != vendor)
            {
                continue;
            }
            if found.is_none() || candidate.price.vendor_id.is_some() {
                found = Some(candidate);
            }
        }
        found
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "Charge resolution requires usage, start time, success flag, cost, and routing dimensions"
    )]
    pub fn charge(
        &self,
        usage: &AttemptUsage,
        started_at: DateTime<Utc>,
        successful: bool,
        cost: Option<&Cost>,
        kind: &str,
        vendor: &str,
        model: &str,
        operation: &str,
    ) -> Option<Cost> {
        if let Some(explicit) = self.explicit(kind, vendor, model, operation) {
            return explicit.cost(usage, started_at, successful, None);
        }
        let cost = cost?;
        if cost.is_zero() {
            return Some(Cost::zero());
        }
        let markup_units = self
            .markup_units
            .clone()
            .or_else(|| scaled_decimal(&self.markup, COST_DIGITS))?;
        Some(clamp_cost(apply_markup_units(cost, &markup_units)))
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "ChargeBound resolution requires token bounds, timestamp, cost bound, and dimensions"
    )]
    pub fn charge_bound(
        &self,
        input: i64,
        output: i64,
        generation: bool,
        at: DateTime<Utc>,
        bound: &Cost,
        kind: &str,
        vendor: &str,
        model: &str,
        operation: &str,
    ) -> Option<Cost> {
        if let Some(explicit) = self.explicit(kind, vendor, model, operation) {
            return explicit.cost_bound(input, output, generation, at, None);
        }
        if bound.is_zero() {
            return Some(Cost::zero());
        }
        let markup_units = self
            .markup_units
            .clone()
            .or_else(|| scaled_decimal(&self.markup, COST_DIGITS))?;
        let total = bound.units.mul(&markup_units).div_ceil(&COST_UNIT);
        Some(clamp_cost(total))
    }
}
