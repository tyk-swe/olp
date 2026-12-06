use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::pricing;

use crate::util::bigint::BigUint;
use crate::util::tz::TimeZone;

use super::money::{COST_DIGITS, COST_UNIT};
use super::price::{Price, PriceTier};

#[derive(Debug, Default, Clone)]
pub(crate) struct RateSet {
    pub input: Option<BigUint>,
    pub cached: Option<BigUint>,
    pub cache_write: Option<BigUint>,
    pub cache_write_5m: Option<BigUint>,
    pub cache_write_1h: Option<BigUint>,
    pub output: Option<BigUint>,
    pub audio_input: Option<BigUint>,
    pub cached_audio_input: Option<BigUint>,
    pub audio_output: Option<BigUint>,
    pub image_input: Option<BigUint>,
    pub cached_image_input: Option<BigUint>,
    pub image_output: Option<BigUint>,
}

#[derive(Debug, Clone, Copy)]
pub(crate) enum RateField {
    Input,
    Cached,
    CacheWrite,
    CacheWrite5m,
    CacheWrite1h,
    Output,
    AudioInput,
    CachedAudioInput,
    AudioOutput,
    ImageInput,
    CachedImageInput,
    ImageOutput,
}

impl RateField {
    pub const fn name(self) -> &'static str {
        match self {
            Self::Input => "input_per_million",
            Self::Cached => "cached_input_per_million",
            Self::CacheWrite => "cache_write_input_per_million",
            Self::CacheWrite5m => "cache_write_5m_input_per_million",
            Self::CacheWrite1h => "cache_write_1h_input_per_million",
            Self::Output => "output_per_million",
            Self::AudioInput => "audio_input_per_million",
            Self::CachedAudioInput => "cached_audio_input_per_million",
            Self::AudioOutput => "audio_output_per_million",
            Self::ImageInput => "image_input_per_million",
            Self::CachedImageInput => "cached_image_input_per_million",
            Self::ImageOutput => "image_output_per_million",
        }
    }

    pub fn of(self, set: &RateSet) -> Option<&BigUint> {
        match self {
            Self::Input => set.input.as_ref(),
            Self::Cached => set.cached.as_ref(),
            Self::CacheWrite => set.cache_write.as_ref(),
            Self::CacheWrite5m => set.cache_write_5m.as_ref(),
            Self::CacheWrite1h => set.cache_write_1h.as_ref(),
            Self::Output => set.output.as_ref(),
            Self::AudioInput => set.audio_input.as_ref(),
            Self::CachedAudioInput => set.cached_audio_input.as_ref(),
            Self::AudioOutput => set.audio_output.as_ref(),
            Self::ImageInput => set.image_input.as_ref(),
            Self::CachedImageInput => set.cached_image_input.as_ref(),
            Self::ImageOutput => set.image_output.as_ref(),
        }
    }
}

impl RateSet {
    pub const fn input_head(&self) -> bool {
        self.input.is_some() || self.audio_input.is_some() || self.image_input.is_some()
    }

    pub const fn output_head(&self) -> bool {
        self.output.is_some() || self.audio_output.is_some() || self.image_output.is_some()
    }

    pub fn first_rate<'a>(&'a self, chain: &[RateField]) -> Option<(&'a BigUint, &'static str)> {
        for &field in chain {
            if let Some(rate) = field.of(self) {
                return Some((rate, field.name()));
            }
        }
        None
    }

    pub fn max_input_rate(&self) -> Option<&BigUint> {
        [
            &self.input,
            &self.cached,
            &self.cache_write,
            &self.cache_write_5m,
            &self.cache_write_1h,
            &self.audio_input,
            &self.cached_audio_input,
            &self.image_input,
            &self.cached_image_input,
        ]
        .into_iter()
        .flatten()
        .max()
    }

    pub fn min_input_rate(&self) -> Option<&BigUint> {
        [
            &self.input,
            &self.cached,
            &self.cache_write,
            &self.cache_write_5m,
            &self.cache_write_1h,
            &self.audio_input,
            &self.cached_audio_input,
            &self.image_input,
            &self.cached_image_input,
        ]
        .into_iter()
        .flatten()
        .min()
    }

    pub fn max_output_rate(&self) -> Option<&BigUint> {
        [&self.output, &self.audio_output, &self.image_output]
            .into_iter()
            .flatten()
            .max()
    }
}

#[derive(Debug, Clone)]
pub(crate) struct ParsedTier {
    pub above: i64,
    pub rates: RateSet,
}

#[derive(Debug, Clone)]
pub(crate) struct ParsedWindow {
    pub days: [bool; 8],
    pub start: u16,
    pub end: u16,
    pub multiplier: BigUint,
}

#[derive(Debug, Default, Clone)]
pub(crate) struct PriceRates {
    pub retained: Price,
    pub valid: bool,
    pub rate_set: RateSet,
    pub unit: Option<BigUint>,
    pub per_request: Option<BigUint>,
    pub batch: Option<BigUint>,
    pub tools: BTreeMap<String, BigUint>,
    pub tiers: Vec<ParsedTier>,
    pub location: Option<TimeZone>,
    pub windows: Vec<ParsedWindow>,
}

impl PriceRates {
    pub fn select_tier(&self, input: Option<i64>) -> (&RateSet, Option<i64>) {
        let Some(tokens) = input else {
            return (&self.rate_set, None);
        };
        let mut selected = &self.rate_set;
        let mut matched: Option<i64> = None;
        for tier in &self.tiers {
            if tier.above < tokens && matched.is_none_or(|prev| tier.above > prev) {
                selected = &tier.rates;
                matched = Some(tier.above);
            }
        }
        (selected, matched)
    }

    pub fn select_rates(&self, input: Option<i64>) -> &RateSet {
        self.select_tier(input).0
    }

    pub fn window_at(&self, at: DateTime<Utc>) -> Option<&BigUint> {
        let loc = self.location.as_ref()?;
        let (day, minutes) = loc.local_iso_weekday_and_minutes(at);
        let day_idx = usize::try_from(day).ok()?;
        for window in &self.windows {
            if day_idx < 8
                && window.days[day_idx]
                && minutes >= window.start
                && minutes < window.end
            {
                return Some(&window.multiplier);
            }
        }
        None
    }

    pub fn maximum_window(&self) -> Option<&BigUint> {
        if !self.valid || self.windows.is_empty() {
            return None;
        }
        let highest = self.windows.iter().map(|w| &w.multiplier).max()?;
        (highest > &*COST_UNIT).then_some(highest)
    }
}

pub(crate) fn parse_rates(price: &Price) -> PriceRates {
    let invalid = PriceRates::default();
    for rate in [
        price.training_per_million.as_deref(),
        price.storage_per_gib_day.as_deref(),
        price.cache_storage_per_million_token_hour.as_deref(),
    ]
    .into_iter()
    .flatten()
    {
        if scaled_decimal(rate, COST_DIGITS).is_none() {
            return invalid;
        }
    }
    for (tier, fee) in &price.container_per_session {
        if !pricing::valid_container_tier(tier) || scaled_decimal(fee, COST_DIGITS).is_none() {
            return invalid;
        }
    }
    let Some(rate_set) = parse_price_rate_set(price) else {
        return invalid;
    };
    let Ok(unit) = parse_opt_rate(price.unit_price.as_deref()) else {
        return invalid;
    };
    let Ok(per_request) = parse_opt_rate(price.per_request.as_deref()) else {
        return invalid;
    };
    let Ok(batch) = parse_opt_rate(price.batch_multiplier.as_deref()) else {
        return invalid;
    };
    let mut tools = BTreeMap::new();
    for (tool, fee) in &price.tool_calls {
        let Some(scaled) = scaled_decimal(fee, COST_DIGITS) else {
            return invalid;
        };
        tools.insert(tool.clone(), scaled);
    }
    let mut tiers = Vec::with_capacity(price.tiers.len());
    for tier in &price.tiers {
        let Some(rates) = parse_tier_rate_set(tier) else {
            return invalid;
        };
        tiers.push(ParsedTier {
            above: tier.above_input_tokens,
            rates,
        });
    }
    let Ok((location, windows)) = parse_windows(price.windows.as_ref()) else {
        return invalid;
    };
    PriceRates {
        retained: price.clone(),
        valid: true,
        rate_set,
        unit,
        per_request,
        batch,
        tools,
        tiers,
        location,
        windows,
    }
}

fn parse_windows(
    windows: Option<&super::price::PriceWindows>,
) -> Result<(Option<TimeZone>, Vec<ParsedWindow>), ()> {
    let Some(spec) = windows else {
        return Ok((None, Vec::new()));
    };
    let loc = TimeZone::load(&spec.time_zone).ok_or(())?;
    let mut parsed = Vec::with_capacity(spec.periods.len());
    for period in &spec.periods {
        let start = pricing::window_minutes(&period.start, false).ok_or(())?;
        let end = pricing::window_minutes(&period.end, true).ok_or(())?;
        let multiplier = scaled_decimal(&period.multiplier, COST_DIGITS).ok_or(())?;
        let mut days = [false; 8];
        for &day in &period.days {
            if !(1..=7).contains(&day) {
                return Err(());
            }
            if let Ok(idx) = usize::try_from(day) {
                days[idx] = true;
            }
        }
        parsed.push(ParsedWindow {
            days,
            start,
            end,
            multiplier,
        });
    }
    Ok((Some(loc), parsed))
}

fn parse_opt_rate(value: Option<&str>) -> Result<Option<BigUint>, ()> {
    match value {
        None => Ok(None),
        Some(raw) => scaled_decimal(raw, COST_DIGITS).map(Some).ok_or(()),
    }
}

fn parse_price_rate_set(p: &Price) -> Option<RateSet> {
    Some(RateSet {
        input: parse_opt_rate(p.input_per_million.as_deref()).ok()?,
        cached: parse_opt_rate(p.cached_input_per_million.as_deref()).ok()?,
        cache_write: parse_opt_rate(p.cache_write_input_per_million.as_deref()).ok()?,
        cache_write_5m: parse_opt_rate(p.cache_write_5m_input_per_million.as_deref()).ok()?,
        cache_write_1h: parse_opt_rate(p.cache_write_1h_input_per_million.as_deref()).ok()?,
        output: parse_opt_rate(p.output_per_million.as_deref()).ok()?,
        audio_input: parse_opt_rate(p.audio_input_per_million.as_deref()).ok()?,
        cached_audio_input: parse_opt_rate(p.cached_audio_input_per_million.as_deref()).ok()?,
        audio_output: parse_opt_rate(p.audio_output_per_million.as_deref()).ok()?,
        image_input: parse_opt_rate(p.image_input_per_million.as_deref()).ok()?,
        cached_image_input: parse_opt_rate(p.cached_image_input_per_million.as_deref()).ok()?,
        image_output: parse_opt_rate(p.image_output_per_million.as_deref()).ok()?,
    })
}

fn parse_tier_rate_set(t: &PriceTier) -> Option<RateSet> {
    Some(RateSet {
        input: parse_opt_rate(t.input_per_million.as_deref()).ok()?,
        cached: parse_opt_rate(t.cached_input_per_million.as_deref()).ok()?,
        cache_write: parse_opt_rate(t.cache_write_input_per_million.as_deref()).ok()?,
        cache_write_5m: parse_opt_rate(t.cache_write_5m_input_per_million.as_deref()).ok()?,
        cache_write_1h: parse_opt_rate(t.cache_write_1h_input_per_million.as_deref()).ok()?,
        output: parse_opt_rate(t.output_per_million.as_deref()).ok()?,
        audio_input: parse_opt_rate(t.audio_input_per_million.as_deref()).ok()?,
        cached_audio_input: parse_opt_rate(t.cached_audio_input_per_million.as_deref()).ok()?,
        audio_output: parse_opt_rate(t.audio_output_per_million.as_deref()).ok()?,
        image_input: parse_opt_rate(t.image_input_per_million.as_deref()).ok()?,
        cached_image_input: parse_opt_rate(t.cached_image_input_per_million.as_deref()).ok()?,
        image_output: parse_opt_rate(t.image_output_per_million.as_deref()).ok()?,
    })
}

pub(crate) fn scaled_decimal(text: &str, digits: usize) -> Option<BigUint> {
    let unsigned = text.trim_start_matches(['+', '-']);
    if text.len() - unsigned.len() > 1 {
        return None;
    }
    let (integer, fraction) = if let Some((int_part, frac_part)) = unsigned.split_once('.') {
        if int_part.is_empty() || frac_part.is_empty() || frac_part.len() > digits {
            return None;
        }
        (int_part, frac_part)
    } else {
        if unsigned.is_empty() {
            return None;
        }
        (unsigned, "")
    };
    let zeros = "0".repeat(digits - fraction.len());
    let whole = format!("{integer}{fraction}{zeros}");
    let scaled = BigUint::parse_digits(&whole)?;
    if text.starts_with('-') && !scaled.is_zero() {
        return None;
    }
    Some(scaled)
}
