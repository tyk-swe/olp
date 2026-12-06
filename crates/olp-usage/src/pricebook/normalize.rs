use std::collections::{BTreeMap, HashSet};
use std::str::FromStr;

use olp_connectors::ConnectorKind;
use olp_domain::problem::Problem;
use olp_domain::{ids, pricing, vendors};

use crate::event::MAX_TOOL_CALLS;
use crate::event::validate::valid_operation;
use crate::rates::{Price, PriceTier, PriceWindows};
use crate::util::tz::TimeZone;

use super::MAX_REVISION_PRICES;

#[derive(Clone, Copy)]
pub struct Normalizer {
    vendor_kind: fn(&str) -> Option<&'static str>,
}

impl Default for Normalizer {
    fn default() -> Self {
        Self {
            vendor_kind: vendors::kind,
        }
    }
}

impl Normalizer {
    pub const fn new(vendor_kind: fn(&str) -> Option<&'static str>) -> Self {
        Self { vendor_kind }
    }

    pub fn vendor_kind(&self, vendor: &str) -> Option<&'static str> {
        (self.vendor_kind)(vendor)
    }
}

pub fn valid_provider_kind(value: &str) -> bool {
    ConnectorKind::from_str(value).is_ok()
}

pub fn validate_prices(
    prices: &[Price],
    normalizer: Normalizer,
) -> Result<(Vec<Price>, String), Problem> {
    if prices.is_empty() || prices.len() > MAX_REVISION_PRICES {
        return Err(Problem::invalid(
            "prices",
            format!("A pricing revision must contain 1–{MAX_REVISION_PRICES} entries."),
        ));
    }
    let mut cleaned = Vec::with_capacity(prices.len());
    let mut dimensions = HashSet::with_capacity(prices.len());
    let mut currency = String::new();
    for price in prices {
        let entry = normalize_price(price, normalizer)?;
        if currency.is_empty() {
            currency.clone_from(&entry.currency);
        } else if currency != entry.currency {
            return Err(Problem::invalid(
                "prices",
                "A pricing revision cannot mix currencies.",
            ));
        }
        let key = dimension_key(&entry);
        if !dimensions.insert(key) {
            return Err(Problem::invalid(
                "prices",
                "A pricing revision cannot repeat the same scoped dimensions.",
            ));
        }
        cleaned.push(entry);
    }
    Ok((cleaned, currency))
}

pub fn normalize_price(price: &Price, normalizer: Normalizer) -> Result<Price, Problem> {
    let mut entry = price.clone();
    entry.model = entry.model.trim().to_owned();
    entry.currency = entry.currency.trim().to_ascii_uppercase();
    normalize_container_rates(&mut entry.container_per_session)?;
    validate_price_scope(&mut entry, normalizer)?;
    validate_price_rates(&entry)?;
    normalize_price_amounts(&mut entry)?;
    normalize_tool_call_fees(&mut entry.tool_calls)?;
    normalize_tiers(&mut entry)?;
    normalize_windows(entry.windows.as_mut())?;
    Ok(entry)
}

fn validate_price_scope(entry: &mut Price, normalizer: Normalizer) -> Result<(), Problem> {
    if !valid_provider_kind(&entry.provider_kind) {
        return Err(Problem::invalid("prices", "Use a supported provider kind."));
    }
    if !valid_operation(&entry.operation) {
        return Err(Problem::invalid(
            "prices",
            "Use a supported pricing operation.",
        ));
    }
    if let Some(ref vendor_raw) = entry.vendor_id {
        let vendor = vendor_raw.trim().to_owned();
        if normalizer.vendor_kind(&vendor) != Some(entry.provider_kind.as_str()) {
            return Err(Problem::invalid(
                "prices",
                "The pricing vendor must match the connector.",
            ));
        }
        entry.vendor_id = Some(vendor);
    }
    if let Some(ref provider_raw) = entry.provider_id {
        let parsed = ids::parse(provider_raw)
            .map_err(|_| Problem::invalid("prices", "Use a valid provider identifier."))?;
        entry.provider_id = Some(parsed);
    } else if entry.provider_kind == "plugin" {
        return Err(Problem::invalid(
            "prices",
            "Scope a plugin provider's price to that provider.",
        ));
    }
    if entry.model.is_empty() || !pricing::valid_currency(&entry.currency) {
        return Err(Problem::invalid(
            "prices",
            "Pricing entries require a model and a three-letter ISO currency.",
        ));
    }
    Ok(())
}

fn validate_price_rates(entry: &Price) -> Result<(), Problem> {
    let has_any = entry.input_per_million.is_some()
        || entry.output_per_million.is_some()
        || entry.unit_price.is_some()
        || entry.per_request.is_some()
        || !entry.tool_calls.is_empty()
        || entry.training_per_million.is_some()
        || entry.storage_per_gib_day.is_some()
        || entry.cache_storage_per_million_token_hour.is_some()
        || !entry.container_per_session.is_empty()
        || entry.audio_input_per_million.is_some()
        || entry.audio_output_per_million.is_some()
        || entry.image_input_per_million.is_some()
        || entry.image_output_per_million.is_some();
    if !has_any {
        return Err(Problem::invalid(
            "prices",
            "Pricing entries require at least one rate.",
        ));
    }
    if entry.cached_input_per_million.is_some() && entry.input_per_million.is_none() {
        return Err(Problem::invalid(
            "prices",
            "A cached input rate requires an input rate to discount.",
        ));
    }
    if entry.input_per_million.is_none()
        && (entry.cache_write_input_per_million.is_some()
            || entry.cache_write_5m_input_per_million.is_some()
            || entry.cache_write_1h_input_per_million.is_some())
    {
        return Err(Problem::invalid(
            "prices",
            "A cache write rate requires an input rate.",
        ));
    }
    Ok(())
}

fn normalize_price_amounts(entry: &mut Price) -> Result<(), Problem> {
    for amount in [
        &mut entry.input_per_million,
        &mut entry.cached_input_per_million,
        &mut entry.output_per_million,
        &mut entry.unit_price,
        &mut entry.cache_write_input_per_million,
        &mut entry.cache_write_5m_input_per_million,
        &mut entry.cache_write_1h_input_per_million,
        &mut entry.audio_input_per_million,
        &mut entry.cached_audio_input_per_million,
        &mut entry.audio_output_per_million,
        &mut entry.image_input_per_million,
        &mut entry.cached_image_input_per_million,
        &mut entry.image_output_per_million,
        &mut entry.per_request,
        &mut entry.batch_multiplier,
        &mut entry.training_per_million,
        &mut entry.storage_per_gib_day,
        &mut entry.cache_storage_per_million_token_hour,
    ] {
        if let Some(val) = amount.as_mut() {
            *val = normalize_price_amount(val)?;
        }
    }
    Ok(())
}

fn normalize_tool_call_fees(calls: &mut BTreeMap<String, String>) -> Result<(), Problem> {
    if calls.is_empty() {
        return Ok(());
    }
    if calls.len() > MAX_TOOL_CALLS {
        return Err(Problem::invalid(
            "prices",
            format!("Tool call fees name 1–{MAX_TOOL_CALLS} tools."),
        ));
    }
    for (tool, fee) in calls.iter_mut() {
        if !ids::valid_metered_tool(tool) {
            return Err(Problem::invalid(
                "prices",
                "A tool call fee name is malformed.",
            ));
        }
        *fee = normalize_price_amount(fee)?;
    }
    Ok(())
}

fn normalize_tiers(entry: &mut Price) -> Result<(), Problem> {
    if entry.tiers.is_empty() {
        return Ok(());
    }
    if entry.tiers.len() > pricing::MAX_TIERS {
        return Err(Problem::invalid(
            "prices",
            format!("Pricing tiers name 1–{} thresholds.", pricing::MAX_TIERS),
        ));
    }
    let present = per_million_presence(entry);
    let mut previous = 0_i64;
    for tier in &mut entry.tiers {
        if tier.above_input_tokens <= previous {
            return Err(Problem::invalid(
                "prices",
                "Pricing tiers require strictly increasing positive input thresholds.",
            ));
        }
        previous = tier.above_input_tokens;
        normalize_tier_fields(tier, present)?;
    }
    Ok(())
}

fn per_million_presence(p: &Price) -> [bool; 12] {
    [
        p.input_per_million.is_some(),
        p.cached_input_per_million.is_some(),
        p.cache_write_input_per_million.is_some(),
        p.cache_write_5m_input_per_million.is_some(),
        p.cache_write_1h_input_per_million.is_some(),
        p.output_per_million.is_some(),
        p.audio_input_per_million.is_some(),
        p.cached_audio_input_per_million.is_some(),
        p.audio_output_per_million.is_some(),
        p.image_input_per_million.is_some(),
        p.cached_image_input_per_million.is_some(),
        p.image_output_per_million.is_some(),
    ]
}

fn normalize_tier_fields(tier: &mut PriceTier, present: [bool; 12]) -> Result<(), Problem> {
    let slots = [
        &mut tier.input_per_million,
        &mut tier.cached_input_per_million,
        &mut tier.cache_write_input_per_million,
        &mut tier.cache_write_5m_input_per_million,
        &mut tier.cache_write_1h_input_per_million,
        &mut tier.output_per_million,
        &mut tier.audio_input_per_million,
        &mut tier.cached_audio_input_per_million,
        &mut tier.audio_output_per_million,
        &mut tier.image_input_per_million,
        &mut tier.cached_image_input_per_million,
        &mut tier.image_output_per_million,
    ];
    for (expected, slot) in present.into_iter().zip(slots) {
        if expected != slot.is_some() {
            return Err(Problem::invalid(
                "prices",
                "A pricing tier must carry the same per-million rates as its entry.",
            ));
        }
        if let Some(val) = slot.as_mut() {
            *val = normalize_price_amount(val)?;
        }
    }
    Ok(())
}

fn normalize_windows(windows: Option<&mut PriceWindows>) -> Result<(), Problem> {
    let Some(windows) = windows else {
        return Ok(());
    };
    if TimeZone::load(&windows.time_zone).is_none() {
        return Err(Problem::invalid(
            "prices",
            "The pricing window time zone is unknown.",
        ));
    }
    if windows.periods.is_empty() || windows.periods.len() > pricing::MAX_WINDOW_PERIODS {
        return Err(Problem::invalid(
            "prices",
            format!(
                "Pricing windows name 1–{} periods.",
                pricing::MAX_WINDOW_PERIODS
            ),
        ));
    }
    let mut by_day: BTreeMap<i32, Vec<(u16, u16)>> = BTreeMap::new();
    for period in &mut windows.periods {
        let Some(start) = pricing::window_minutes(&period.start, false) else {
            return Err(Problem::invalid(
                "prices",
                "A pricing window start must be a time between 00:00 and 23:59.",
            ));
        };
        let Some(end) = pricing::window_minutes(&period.end, true) else {
            return Err(Problem::invalid(
                "prices",
                "A pricing window end must be a time between 00:01 and 24:00.",
            ));
        };
        if end <= start {
            return Err(Problem::invalid(
                "prices",
                "A pricing window end must fall after its start.",
            ));
        }
        period.multiplier = normalize_price_amount(&period.multiplier)?;
        if period.days.is_empty() || period.days.len() > 7 {
            return Err(Problem::invalid(
                "prices",
                "A pricing window period names the days it applies on.",
            ));
        }
        let mut seen = HashSet::new();
        for &day in &period.days {
            if !(1..=7).contains(&day) || !seen.insert(day) {
                return Err(Problem::invalid(
                    "prices",
                    "A pricing window period names unique ISO weekdays.",
                ));
            }
            let spans = by_day.entry(day).or_default();
            if spans.iter().any(|&(s, e)| start < e && s < end) {
                return Err(Problem::invalid(
                    "prices",
                    "Pricing window periods must not overlap on a shared day.",
                ));
            }
            spans.push((start, end));
        }
    }
    Ok(())
}

pub fn normalize_price_amount(value: &str) -> Result<String, Problem> {
    pricing::normalize_amount(value)
        .map(str::to_owned)
        .ok_or_else(|| {
            Problem::invalid(
                "prices",
                "Rates must be non-negative decimals with at most 12 integer and 12 fractional digits.",
            )
        })
}

fn normalize_container_rates(rates: &mut BTreeMap<String, String>) -> Result<(), Problem> {
    if rates.len() > pricing::MAX_CONTAINER_TIERS {
        return Err(Problem::invalid(
            "container_per_session",
            "At most sixteen memory tiers may be priced.",
        ));
    }
    for (tier, fee) in rates.iter_mut() {
        if !pricing::valid_container_tier(tier) {
            return Err(Problem::invalid(
                "container_per_session",
                "Use a native memory tier such as 1g or 4g.",
            ));
        }
        *fee = normalize_price_amount(fee)?;
    }
    Ok(())
}

pub fn dimension_key(p: &Price) -> String {
    let provider = p.provider_id.as_deref().unwrap_or("\x01");
    let vendor = p.vendor_id.as_deref().unwrap_or("\x01");
    format!(
        "{}\x00{provider}\x00{vendor}\x00{}\x00{}",
        p.provider_kind, p.model, p.operation
    )
}

pub fn is_removal(p: &Price) -> bool {
    p.input_per_million.is_none()
        && p.cached_input_per_million.is_none()
        && p.output_per_million.is_none()
        && p.cache_write_input_per_million.is_none()
        && p.cache_write_5m_input_per_million.is_none()
        && p.cache_write_1h_input_per_million.is_none()
        && p.audio_input_per_million.is_none()
        && p.cached_audio_input_per_million.is_none()
        && p.audio_output_per_million.is_none()
        && p.image_input_per_million.is_none()
        && p.cached_image_input_per_million.is_none()
        && p.image_output_per_million.is_none()
        && p.unit_price.is_none()
        && p.per_request.is_none()
        && p.batch_multiplier.is_none()
        && p.training_per_million.is_none()
        && p.storage_per_gib_day.is_none()
        && p.cache_storage_per_million_token_hour.is_none()
        && p.container_per_session.is_empty()
        && p.tool_calls.is_empty()
        && p.tiers.is_empty()
        && p.windows.is_none()
}
