use chrono::{DateTime, Utc};
use rust_decimal::Decimal;

use crate::event::AttemptUsage;
use crate::event::validate::retained_values;
use crate::util::bigint::BigUint;

pub(crate) use super::lines::apply_markup_units;
use super::lines::{
    DetailAccumulator, build_price_lines, decimal_from_scaled, pg_quotient, retained_total,
    round_retained_cost, round_scaled_total,
};
pub use super::lines::{PriceLine, apply_markup, scale_price_lines, trim_decimal_string};
use super::money::{COST_DIGITS, COST_UNIT, Cost, MEDIA_DIGITS, PER_MILLION};
use super::parse::{PriceRates, RateField, RateSet, parse_rates, scaled_decimal};
use super::price::Price;

const CHAIN_TEXT: &[RateField] = &[RateField::Input];
const CHAIN_CACHED: &[RateField] = &[RateField::Cached, RateField::Input];
const CHAIN_CACHED_AUDIO: &[RateField] = &[
    RateField::CachedAudioInput,
    RateField::Cached,
    RateField::Input,
];
const CHAIN_CACHED_IMAGE: &[RateField] = &[
    RateField::CachedImageInput,
    RateField::Cached,
    RateField::Input,
];
const CHAIN_AUDIO: &[RateField] = &[RateField::AudioInput, RateField::Input];
const CHAIN_IMAGE: &[RateField] = &[RateField::ImageInput, RateField::Input];
const CHAIN_WRITE: &[RateField] = &[RateField::CacheWrite, RateField::Input];
const CHAIN_WRITE_5M: &[RateField] = &[
    RateField::CacheWrite5m,
    RateField::CacheWrite,
    RateField::Input,
];
const CHAIN_WRITE_1H: &[RateField] = &[
    RateField::CacheWrite1h,
    RateField::CacheWrite,
    RateField::Input,
];
const CHAIN_OUTPUT: &[RateField] = &[RateField::Output];
const CHAIN_AUDIO_OUT: &[RateField] = &[RateField::AudioOutput, RateField::Output];
const CHAIN_IMAGE_OUT: &[RateField] = &[RateField::ImageOutput, RateField::Output];

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct UsagePricing {
    pub complete: bool,
    pub list_cost: Cost,
    pub cost: Cost,
    pub components: Vec<String>,
    pub lines: Vec<PriceLine>,
}

pub fn evaluate_price(
    price: Option<&Price>,
    usage: &AttemptUsage,
    started_at: DateTime<Utc>,
    successful: bool,
    discount: Option<&str>,
) -> UsagePricing {
    let Some(price) = price else {
        return UsagePricing::default();
    };
    let discount_units = match discount {
        Some(text) => {
            let Some(units) = scaled_decimal(text, COST_DIGITS) else {
                return UsagePricing::default();
            };
            Some(units)
        }
        None => None,
    };
    parse_rates(price).evaluate(usage, started_at, successful, discount_units.as_ref(), true)
}

impl PriceRates {
    pub(crate) fn cost(
        &self,
        usage: &AttemptUsage,
        started_at: DateTime<Utc>,
        successful: bool,
        discount: Option<&BigUint>,
    ) -> Option<Cost> {
        if !usage.evidence.complete() {
            return None;
        }
        let res = self.evaluate(usage, started_at, successful, discount, false);
        res.complete.then(|| res.cost.for_storage())
    }

    pub(crate) fn evaluate(
        &self,
        usage: &AttemptUsage,
        started_at: DateTime<Utc>,
        successful: bool,
        discount: Option<&BigUint>,
        details: bool,
    ) -> UsagePricing {
        if !self.valid {
            return UsagePricing::default();
        }
        if usage.deferred
            && usage.quantities.invocation_count.is_some_and(|n| n > 1)
            && !self.tiers.is_empty()
        {
            return UsagePricing::default();
        }
        let mut acc = details.then(DetailAccumulator::default);
        let (selected, matched_tier) = self.select_tier(usage.quantities.input_tokens);
        let tier_label = matched_tier.map(|threshold| {
            if let Some(ref mut a) = acc {
                a.add_component("tiers");
            }
            threshold.to_string()
        });
        let Some(total) = self.accumulate_base(
            selected,
            tier_label.as_deref(),
            usage,
            successful,
            acc.as_mut(),
        ) else {
            return UsagePricing::default();
        };
        let window = self.window_at(started_at);
        if window.is_some()
            && let Some(ref mut a) = acc
        {
            a.add_component("windows");
        }
        let batch = if usage.quantities.batch {
            let Some(ref mult) = self.batch else {
                return UsagePricing::default();
            };
            if let Some(ref mut a) = acc {
                a.add_component("batch_multiplier");
            }
            Some(mult)
        } else {
            None
        };
        if discount.is_some_and(|d| d != &*COST_UNIT)
            && let Some(ref mut a) = acc
        {
            a.add_component("discount");
        }
        self.finalize_evaluation(&total, usage, window, batch, discount, acc)
    }

    fn accumulate_base(
        &self,
        selected: &RateSet,
        tier_label: Option<&str>,
        usage: &AttemptUsage,
        successful: bool,
        mut acc: Option<&mut DetailAccumulator>,
    ) -> Option<BigUint> {
        let mut total = BigUint::zero();
        total = accumulate_tokens(selected, tier_label, usage, total, acc.as_deref_mut())?;
        if let Some(ref media_str) = usage.quantities.media_units {
            let unit_rate = self.unit.as_ref()?;
            let units = scaled_decimal(media_str, MEDIA_DIGITS)?;
            if !units.is_zero()
                && let Some(ref mut a) = acc
            {
                a.add_component("unit_price");
                a.add_line(
                    "unit_price",
                    None,
                    "Units",
                    decimal_from_scaled(&units, MEDIA_DIGITS)?,
                    decimal_from_scaled(unit_rate, COST_DIGITS)?,
                );
            }
            total = total.add(&units.mul(unit_rate));
        }
        let default_invocations = i64::from(!usage.deferred);
        let invocations = usage
            .quantities
            .invocation_count
            .unwrap_or(default_invocations);
        if invocations < 0 {
            return None;
        }
        if successful
            && invocations > 0
            && let Some(ref per_req) = self.per_request
        {
            let inv_u64 = u64::try_from(invocations).ok()?;
            total = total.add(&per_req.mul_u64(PER_MILLION).mul_u64(inv_u64));
            if let Some(ref mut a) = acc {
                a.add_component("per_request");
                a.add_line(
                    "per_request",
                    None,
                    "Requests",
                    Decimal::from(invocations),
                    decimal_from_scaled(per_req, COST_DIGITS)?,
                );
            }
        }
        for (tool, &calls) in &usage.quantities.tool_calls {
            if calls <= 0 {
                continue;
            }
            let fee = self.tools.get(tool)?;
            let calls_u64 = u64::try_from(calls).ok()?;
            total = total.add(&fee.mul_u64(calls_u64).mul_u64(PER_MILLION));
            if let Some(ref mut a) = acc {
                let comp = format!("tool_calls.{tool}");
                a.add_component(comp.clone());
                a.add_line(
                    comp,
                    None,
                    "Calls",
                    Decimal::from(calls),
                    decimal_from_scaled(fee, COST_DIGITS)?,
                );
            }
        }
        Some(total)
    }

    fn finalize_evaluation(
        &self,
        total: &BigUint,
        usage: &AttemptUsage,
        window: Option<&BigUint>,
        batch: Option<&BigUint>,
        discount: Option<&BigUint>,
        mut acc: Option<DetailAccumulator>,
    ) -> UsagePricing {
        let (list_cost, cost) = if retained_values(usage) {
            let Some(rat_total) = retained_total(&self.retained, total, usage, acc.as_mut()) else {
                return UsagePricing::default();
            };
            let cost = round_retained_cost(&rat_total, window, batch, discount);
            let list_cost = if acc.is_some() {
                round_retained_cost(&rat_total, window, batch, None)
            } else {
                Cost::zero()
            };
            (list_cost, cost)
        } else {
            let cost = round_scaled_total(total, window, batch, discount);
            let list_cost = if acc.is_some() {
                round_scaled_total(total, window, batch, None)
            } else {
                Cost::zero()
            };
            (list_cost, cost)
        };
        let mut result = UsagePricing {
            complete: true,
            list_cost,
            cost,
            components: Vec::new(),
            lines: Vec::new(),
        };
        if let Some(mut a) = acc {
            a.components.sort();
            a.components.dedup();
            result.components = a.components;
            result.lines = build_price_lines(&a.lines, window, batch, discount);
        }
        result
    }
}

fn accumulate_tokens(
    selected: &RateSet,
    tier_label: Option<&str>,
    usage: &AttemptUsage,
    mut total: BigUint,
    mut acc: Option<&mut DetailAccumulator>,
) -> Option<BigUint> {
    let q = &usage.quantities;
    if q.input_tokens.is_none() {
        if !input_shares_absent(usage) {
            return None;
        }
    } else {
        if !selected.input_head() {
            return None;
        }
        let charge = input_charge(selected, tier_label, usage, acc.as_deref_mut())?;
        total = total.add(&pg_quotient(&charge));
    }
    if q.output_tokens.is_none() {
        if q.audio_output_tokens.is_some() || q.image_output_tokens.is_some() {
            return None;
        }
    } else {
        if !selected.output_head() {
            return None;
        }
        let charge = output_charge(selected, tier_label, usage, acc)?;
        total = total.add(&pg_quotient(&charge));
    }
    Some(total)
}

fn input_shares_absent(u: &AttemptUsage) -> bool {
    let q = &u.quantities;
    q.cached_input_tokens.is_none()
        && q.cache_write_input_tokens.is_none()
        && q.cache_write_5m_input_tokens.is_none()
        && q.cache_write_1h_input_tokens.is_none()
        && q.audio_input_tokens.is_none()
        && q.cached_audio_input_tokens.is_none()
        && q.image_input_tokens.is_none()
        && q.cached_image_input_tokens.is_none()
}

fn remainder(total: i64, shares: &[i64]) -> Option<i64> {
    let mut left = total;
    for &share in shares {
        if share < 0 || share > left {
            return None;
        }
        left -= share;
    }
    Some(left)
}

fn input_charge(
    set: &RateSet,
    tier_label: Option<&str>,
    usage: &AttemptUsage,
    acc: Option<&mut DetailAccumulator>,
) -> Option<BigUint> {
    let q = &usage.quantities;
    let input = q.input_tokens?;
    let cached = q.cached_input_tokens.unwrap_or(0);
    let write = q.cache_write_input_tokens.unwrap_or(0);
    let short_write = q.cache_write_5m_input_tokens.unwrap_or(0);
    let long_write = q.cache_write_1h_input_tokens.unwrap_or(0);
    let audio = q.audio_input_tokens.unwrap_or(0);
    let cached_audio = q.cached_audio_input_tokens.unwrap_or(0);
    let image = q.image_input_tokens.unwrap_or(0);
    let cached_image = q.cached_image_input_tokens.unwrap_or(0);

    let audio_uncached = remainder(audio, &[cached_audio])?;
    let image_uncached = remainder(image, &[cached_image])?;
    let cached_text = remainder(cached, &[cached_audio, cached_image])?;
    let write_text = remainder(write, &[short_write, long_write])?;
    let text = remainder(input, &[cached, write, audio_uncached, image_uncached])?;

    charge_shares(
        set,
        tier_label,
        &[
            (text, CHAIN_TEXT),
            (cached_text, CHAIN_CACHED),
            (cached_audio, CHAIN_CACHED_AUDIO),
            (cached_image, CHAIN_CACHED_IMAGE),
            (audio_uncached, CHAIN_AUDIO),
            (image_uncached, CHAIN_IMAGE),
            (write_text, CHAIN_WRITE),
            (short_write, CHAIN_WRITE_5M),
            (long_write, CHAIN_WRITE_1H),
        ],
        acc,
    )
}

fn output_charge(
    set: &RateSet,
    tier_label: Option<&str>,
    usage: &AttemptUsage,
    acc: Option<&mut DetailAccumulator>,
) -> Option<BigUint> {
    let q = &usage.quantities;
    let output = q.output_tokens?;
    let audio = q.audio_output_tokens.unwrap_or(0);
    let image = q.image_output_tokens.unwrap_or(0);
    let text = remainder(output, &[audio, image])?;
    charge_shares(
        set,
        tier_label,
        &[
            (text, CHAIN_OUTPUT),
            (audio, CHAIN_AUDIO_OUT),
            (image, CHAIN_IMAGE_OUT),
        ],
        acc,
    )
}

fn charge_shares(
    set: &RateSet,
    tier_label: Option<&str>,
    shares: &[(i64, &[RateField])],
    mut acc: Option<&mut DetailAccumulator>,
) -> Option<BigUint> {
    let mut charge = BigUint::zero();
    for &(tokens, chain) in shares {
        if tokens < 0 {
            return None;
        }
        if tokens == 0 {
            continue;
        }
        let (rate, field_name) = set.first_rate(chain)?;
        if let Some(ref mut a) = acc {
            a.add_component(field_name);
            a.add_line(
                field_name,
                tier_label.map(str::to_owned),
                "1000000 Tokens",
                Decimal::new(tokens, 6),
                decimal_from_scaled(rate, COST_DIGITS)?,
            );
        }
        let tokens_u64 = u64::try_from(tokens).ok()?;
        charge = charge.add(&rate.mul_u64(tokens_u64));
    }
    Some(charge)
}
