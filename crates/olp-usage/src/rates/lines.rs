use std::cmp::Ordering;
use std::collections::BTreeMap;

use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};

use crate::event::AttemptUsage;
use crate::event::validate::validate_retained_usage;
use crate::util::bigint::{BigRat, BigUint};

use super::money::{COST_DIGITS, COST_UNIT, Cost, QUOTIENT_DIGITS};
use super::parse::scaled_decimal;
use super::price::Price;

const STORAGE_GIB_DAY_DIVISOR: u64 = (1_u64 << 30) * 86_400;
const CACHE_TOKEN_HOUR_DIVISOR: u64 = 1_000_000 * 3_600;
const TRAINING_TOKENS_DIVISOR: u64 = 1_000_000;
const TRAINING_UNIT_LABEL: &str = "1000000 Training Tokens";
const STORAGE_UNIT_LABEL: &str = "GiB Day";
const CACHE_STORAGE_UNIT_LABEL: &str = "1000000 Token Hours";
const CONTAINER_SESSION_UNIT_LABEL: &str = "Session";

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PriceLine {
    pub component: String,
    pub tier: Option<String>,
    pub unit: String,
    pub quantity: String,
    pub list_unit_price: String,
    pub contracted_unit_price: String,
}

pub(crate) struct RawPriceLine {
    pub component: String,
    pub tier: Option<String>,
    pub unit: String,
    pub quantity: Decimal,
    pub base_rate: Decimal,
}

#[derive(Default)]
pub(crate) struct DetailAccumulator {
    pub components: Vec<String>,
    pub lines: Vec<RawPriceLine>,
}

impl DetailAccumulator {
    pub fn add_component(&mut self, name: impl Into<String>) {
        self.components.push(name.into());
    }

    pub fn add_line(
        &mut self,
        component: impl Into<String>,
        tier: Option<String>,
        unit: impl Into<String>,
        quantity: Decimal,
        base_rate: Decimal,
    ) {
        self.lines.push(RawPriceLine {
            component: component.into(),
            tier,
            unit: unit.into(),
            quantity,
            base_rate,
        });
    }
}

pub(crate) fn retained_total(
    retained: &Price,
    base: &BigUint,
    usage: &AttemptUsage,
    mut acc: Option<&mut DetailAccumulator>,
) -> Option<BigRat> {
    validate_retained_usage(usage).ok()?;
    let mut total = BigRat::from_frac(base.clone(), BigUint::pow10(QUOTIENT_DIGITS));
    let training_str = usage.quantities.training_tokens.map(|v| v.to_string());
    add_retained_term(
        &mut total,
        acc.as_deref_mut(),
        "training_per_million",
        TRAINING_UNIT_LABEL,
        None,
        training_str.as_deref(),
        retained.training_per_million.as_deref(),
        TRAINING_TOKENS_DIVISOR,
    )?;
    add_retained_term(
        &mut total,
        acc.as_deref_mut(),
        "storage_per_gib_day",
        STORAGE_UNIT_LABEL,
        None,
        usage.quantities.storage_byte_seconds.as_deref(),
        retained.storage_per_gib_day.as_deref(),
        STORAGE_GIB_DAY_DIVISOR,
    )?;
    add_retained_term(
        &mut total,
        acc.as_deref_mut(),
        "cache_storage_per_million_token_hour",
        CACHE_STORAGE_UNIT_LABEL,
        None,
        usage.quantities.cache_token_seconds.as_deref(),
        retained.cache_storage_per_million_token_hour.as_deref(),
        CACHE_TOKEN_HOUR_DIVISOR,
    )?;
    for (tier, &count) in &usage.quantities.container_sessions {
        let rate = retained.container_per_session.get(tier)?;
        let qty_str = count.to_string();
        let component = format!("container_per_session.{tier}");
        add_retained_term(
            &mut total,
            acc.as_deref_mut(),
            &component,
            CONTAINER_SESSION_UNIT_LABEL,
            Some(tier.clone()),
            Some(qty_str.as_str()),
            Some(rate.as_str()),
            1,
        )?;
    }
    Some(total)
}

#[allow(
    clippy::too_many_arguments,
    reason = "Retained term helper bundles component label, tier, quantity, rate and divisor"
)]
fn add_retained_term(
    total: &mut BigRat,
    acc: Option<&mut DetailAccumulator>,
    component: &str,
    unit: &str,
    tier: Option<String>,
    quantity: Option<&str>,
    rate: Option<&str>,
    divisor: u64,
) -> Option<()> {
    let Some(qty_str) = quantity else {
        return Some(());
    };
    let rate_str = rate?;
    let q = BigRat::parse_non_negative_decimal(qty_str)?;
    let r = BigRat::parse_non_negative_decimal(rate_str)?;
    let term = q.mul(&r).div_u64(divisor);
    *total = total.add(&term);
    if let Some(a) = acc {
        a.add_component(component);
        if !q.is_zero() {
            let q_dec: Decimal = qty_str.parse().ok()?;
            let r_dec: Decimal = rate_str.parse().ok()?;
            let qty = if divisor == 1 {
                q_dec
            } else {
                q_dec.checked_div(Decimal::from(divisor))?
            };
            a.add_line(component, tier, unit, qty, r_dec);
        }
    }
    Some(())
}

pub(crate) fn pg_quotient(charge: &BigUint) -> BigUint {
    if charge.is_zero() {
        return BigUint::zero();
    }
    let scale = pg_quotient_scale(charge);
    if scale >= QUOTIENT_DIGITS {
        return charge.clone();
    }
    let unit = BigUint::pow10(QUOTIENT_DIGITS - scale);
    charge.div_round_half_up(&unit).mul(&unit)
}

fn pg_quotient_scale(charge: &BigUint) -> usize {
    let digits = charge.to_string();
    let (weight, leading) = if digits.len() > COST_DIGITS {
        let integer = digits.len() - COST_DIGITS;
        let w = (integer - 1) / 4;
        let lead = digits[..integer - 4 * w].parse::<i32>().unwrap_or(0);
        (i32::try_from(w).unwrap_or(0), lead)
    } else {
        let pad = "0".repeat(COST_DIGITS - digits.len());
        let fraction = format!("{pad}{digits}");
        let mut group = 0_usize;
        while group * 4 + 4 <= fraction.len() && &fraction[group * 4..group * 4 + 4] == "0000" {
            group += 1;
        }
        let lead = fraction[group * 4..group * 4 + 4]
            .parse::<i32>()
            .unwrap_or(0);
        (-(i32::try_from(group).unwrap_or(0) + 1), lead)
    };
    let mut quotient_weight = weight - 1;
    if leading <= 100 {
        quotient_weight -= 1;
    }
    let raw = (16 - quotient_weight * 4)
        .max(i32::try_from(COST_DIGITS).unwrap_or(12))
        .min(1000);
    usize::try_from(raw).unwrap_or(COST_DIGITS)
}

pub(crate) fn round_scaled_total(
    base: &BigUint,
    window: Option<&BigUint>,
    batch: Option<&BigUint>,
    discount: Option<&BigUint>,
) -> Cost {
    let mut total = base.clone();
    let mut divisor_digits = 6_usize;
    if let Some(w) = window {
        total = total.mul(w);
        divisor_digits += COST_DIGITS;
    }
    if let Some(b) = batch {
        total = total.mul(b);
        divisor_digits += COST_DIGITS;
    }
    if let Some(d) = discount {
        total = total.mul(d);
        divisor_digits += COST_DIGITS;
    }
    let divisor = BigUint::pow10(divisor_digits);
    Cost::from_units(total.div_round_half_up(&divisor))
}

pub(crate) fn round_retained_cost(
    base: &BigRat,
    window: Option<&BigUint>,
    batch: Option<&BigUint>,
    discount: Option<&BigUint>,
) -> Cost {
    let mut total = base.clone();
    for factor in [window, batch, discount].into_iter().flatten() {
        total = total.mul(&BigRat::from_frac(factor.clone(), COST_UNIT.clone()));
    }
    let scaled = total.mul(&BigRat::from_frac(COST_UNIT.clone(), BigUint::from_u64(1)));
    Cost::from_units(scaled.round_half_up_to_uint())
}

pub fn apply_markup(cost: &Cost, markup: &str) -> Option<Cost> {
    let units = scaled_decimal(markup, COST_DIGITS)?;
    if cost.is_zero() {
        return Some(Cost::zero());
    }
    Some(Cost::from_units(apply_markup_units(cost, &units)))
}

pub(crate) fn apply_markup_units(cost: &Cost, markup_units: &BigUint) -> BigUint {
    cost.units.mul(markup_units).div_round_half_up(&COST_UNIT)
}

pub fn scale_price_lines(lines: &[PriceLine], factor: &str) -> Result<Vec<PriceLine>, String> {
    let multiplier: Decimal = factor
        .parse()
        .map_err(|err| format!("invalid scale factor: {err}"))?;
    let mut inputs = Vec::with_capacity(lines.len());
    for line in lines {
        let qty: Decimal = line
            .quantity
            .parse()
            .map_err(|err| format!("invalid line quantity: {err}"))?;
        let unit_price: Decimal = line
            .contracted_unit_price
            .parse()
            .map_err(|err| format!("invalid line unit price: {err}"))?;
        let price = unit_price
            .checked_mul(multiplier)
            .ok_or_else(|| "scaled unit price overflow".to_owned())?;
        inputs.push(MergedPriceLineInput {
            component: line.component.clone(),
            tier: line.tier.clone(),
            unit: line.unit.clone(),
            quantity: qty,
            list_price: price,
            contracted_price: price,
        });
    }
    Ok(merge_and_sort_price_lines(inputs))
}

struct MergedPriceLineInput {
    component: String,
    tier: Option<String>,
    unit: String,
    quantity: Decimal,
    list_price: Decimal,
    contracted_price: Decimal,
}

pub(crate) fn build_price_lines(
    raw: &[RawPriceLine],
    window: Option<&BigUint>,
    batch: Option<&BigUint>,
    discount: Option<&BigUint>,
) -> Vec<PriceLine> {
    let mut mult = Decimal::ONE;
    if let Some(w) = window
        && let Some(dec) = decimal_from_scaled(w, COST_DIGITS)
    {
        mult *= dec;
    }
    if let Some(b) = batch
        && let Some(dec) = decimal_from_scaled(b, COST_DIGITS)
    {
        mult *= dec;
    }
    let disc = discount
        .and_then(|d| decimal_from_scaled(d, COST_DIGITS))
        .unwrap_or(Decimal::ONE);
    let inputs = raw
        .iter()
        .map(|entry| {
            let list_price = entry.base_rate * mult;
            let contracted_price = list_price * disc;
            MergedPriceLineInput {
                component: entry.component.clone(),
                tier: entry.tier.clone(),
                unit: entry.unit.clone(),
                quantity: entry.quantity,
                list_price,
                contracted_price,
            }
        })
        .collect();
    merge_and_sort_price_lines(inputs)
}

fn merge_and_sort_price_lines(inputs: Vec<MergedPriceLineInput>) -> Vec<PriceLine> {
    #[derive(PartialEq, Eq, PartialOrd, Ord)]
    struct LineKey {
        component: String,
        tier: Option<String>,
        unit: String,
        list_text: String,
        contracted_text: String,
    }
    struct Group {
        component: String,
        tier: Option<String>,
        unit: String,
        quantity: Decimal,
        list_price: Decimal,
        list_text: String,
        contracted_text: String,
    }
    let mut map: BTreeMap<LineKey, Group> = BTreeMap::new();
    for entry in inputs {
        let list_text = trim_decimal_string(entry.list_price);
        let contracted_text = trim_decimal_string(entry.contracted_price);
        let key = LineKey {
            component: entry.component.clone(),
            tier: entry.tier.clone(),
            unit: entry.unit.clone(),
            list_text: list_text.clone(),
            contracted_text: contracted_text.clone(),
        };
        map.entry(key)
            .and_modify(|g| g.quantity += entry.quantity)
            .or_insert(Group {
                component: entry.component,
                tier: entry.tier,
                unit: entry.unit,
                quantity: entry.quantity,
                list_price: entry.list_price,
                list_text,
                contracted_text,
            });
    }
    let mut groups: Vec<Group> = map.into_values().collect();
    groups.sort_by(|a, b| {
        a.component
            .cmp(&b.component)
            .then_with(|| compare_opt_tier(a.tier.as_deref(), b.tier.as_deref()))
            .then_with(|| a.list_price.cmp(&b.list_price))
    });
    groups
        .into_iter()
        .map(|g| PriceLine {
            component: g.component,
            tier: g.tier,
            unit: g.unit,
            quantity: trim_decimal_string(g.quantity),
            list_unit_price: g.list_text,
            contracted_unit_price: g.contracted_text,
        })
        .collect()
}

fn compare_opt_tier(a: Option<&str>, b: Option<&str>) -> Ordering {
    match (a, b) {
        (None, None) => Ordering::Equal,
        (None, Some(_)) => Ordering::Greater,
        (Some(_), None) => Ordering::Less,
        (Some(x), Some(y)) => x.cmp(y),
    }
}

pub(crate) fn decimal_from_scaled(value: &BigUint, scale: usize) -> Option<Decimal> {
    let mut digits = value.to_string();
    if scale == 0 {
        return digits.parse::<Decimal>().ok();
    }
    if digits.len() <= scale {
        let pad = "0".repeat(scale + 1 - digits.len());
        digits = format!("{pad}{digits}");
    }
    let split = digits.len() - scale;
    let formatted = format!("{}.{}", &digits[..split], &digits[split..]);
    formatted.parse::<Decimal>().ok()
}

pub fn trim_decimal_string(value: Decimal) -> String {
    if value.is_zero() {
        return "0".to_owned();
    }
    let text = value.normalize().to_string();
    if text == "-0" {
        return "0".to_owned();
    }
    text
}
