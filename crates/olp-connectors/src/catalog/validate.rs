use std::collections::HashSet;

use chrono::NaiveDate;
use olp_domain::{ids, pricing};
use rust_decimal::Decimal;
use url::Url;

use super::{API_VERSION, Catalog, CatalogError, Lifecycle, Model, Price, Provenance, Windows};

const MODALITIES: &[&str] = &["audio", "embeddings", "file", "image", "text", "video"];
const FAMILY_NAMES: &[&str] = &["anthropic", "gemini", "other"];
const PRICE_OPERATIONS: &[&str] = &[
    "generation",
    "embeddings",
    "rerank",
    "moderation",
    "image_generation",
    "image_edit",
    "speech",
    "transcription",
    "translation",
    "video_create",
];
const UNREPRESENTABLE_COMPONENTS: &[&str] = &[
    "ambiguous",
    "batch_rates",
    "cache_storage",
    "conditions",
    "free_allowance",
    "holiday_calendar",
    "media_units",
    "minimum_charge",
    "plan_pricing",
    "prepaid_credits",
    "promotion",
    "regional_uplift",
    "service_tier",
    "thinking_mode",
    "tool_usage",
    "unpublished_rates",
    "video_input",
];

impl Catalog {
    pub fn validate(&self) -> Result<(), CatalogError> {
        if self.api_version != API_VERSION || !pricing::valid_currency(&self.currency) {
            return Err(CatalogError::Validation(
                "the catalog needs its format version, a currency and a publication time"
                    .to_owned(),
            ));
        }
        let mut seen_families = HashSet::new();
        for est in &self.estimation {
            if !FAMILY_NAMES.contains(&est.family.as_str())
                || !seen_families.insert(est.family.as_str())
            {
                return Err(CatalogError::Validation(format!(
                    "estimation family {:?} is unknown or repeated",
                    est.family
                )));
            }
            if !valid_nonneg_decimal(&est.factor) || est.factor == "0" {
                return Err(CatalogError::Validation(format!(
                    "estimation family {} needs a positive decimal factor",
                    est.family
                )));
            }
            self.validate_provenance(&est.provenance)?;
        }
        let mut seen_vendors = HashSet::new();
        for vendor in &self.vendors {
            if !valid_vendor_id(&vendor.id)
                || vendor.name.is_empty()
                || !seen_vendors.insert(vendor.id.as_str())
            {
                return Err(CatalogError::Validation(format!(
                    "vendor {:?} is malformed or repeated",
                    vendor.id
                )));
            }
            let mut seen_models = HashSet::new();
            for model in &vendor.models {
                self.validate_model(model, &mut seen_models)?;
            }
        }
        Ok(())
    }

    fn validate_model<'a>(
        &self,
        model: &'a Model,
        names: &mut HashSet<&'a str>,
    ) -> Result<(), CatalogError> {
        for name in
            std::iter::once(model.id.as_str()).chain(model.aliases.iter().map(String::as_str))
        {
            if !valid_model_id(name) || !names.insert(name) {
                return Err(CatalogError::Validation(format!(
                    "identifier {name:?} is malformed or names another model"
                )));
            }
        }
        if !model.canonical_model.is_empty() && !valid_canonical_model(&model.canonical_model) {
            return Err(CatalogError::Validation(
                "canonical_model must be organization/model".to_owned(),
            ));
        }
        if model.context_length.is_some_and(|n| n < 1)
            || model.max_output_tokens.is_some_and(|n| n < 1)
        {
            return Err(CatalogError::Validation(
                "token limits must be positive".to_owned(),
            ));
        }
        for list in [&model.input_modalities, &model.output_modalities] {
            if list.is_empty() || list.iter().any(|m| !MODALITIES.contains(&m.as_str())) {
                return Err(CatalogError::Validation(
                    "input and output modalities must be non-empty known modalities".to_owned(),
                ));
            }
        }
        if let Some(lc) = &model.lifecycle {
            validate_lifecycle(lc)?;
            self.validate_provenance(&lc.provenance)?;
        }
        if model.prices.is_empty() {
            return Err(CatalogError::Validation(
                "a model needs a list price".to_owned(),
            ));
        }
        let mut seen_ops = HashSet::new();
        for price in &model.prices {
            if !PRICE_OPERATIONS.contains(&price.operation.as_str())
                || !seen_ops.insert(price.operation.as_str())
            {
                return Err(CatalogError::Validation(format!(
                    "price operation {:?} is unknown or repeated",
                    price.operation
                )));
            }
            self.validate_price(price)?;
        }
        self.validate_provenance(&model.provenance)
    }

    fn validate_price(&self, price: &Price) -> Result<(), CatalogError> {
        let mut priced = validate_scalar_rates(price)?;
        if price.tool_calls.len() > 16 {
            return Err(CatalogError::Validation(
                "tool_calls takes at most 16 tool fees".to_owned(),
            ));
        }
        for (tool, fee) in &price.tool_calls {
            if !ids::valid_metered_tool(tool) || !valid_nonneg_decimal(fee) {
                return Err(CatalogError::Validation(format!(
                    "invalid tool fee for {tool:?}"
                )));
            }
            priced = true;
        }
        if price.container_per_session.len() > pricing::MAX_CONTAINER_TIERS {
            return Err(CatalogError::Validation(
                "too many container tiers".to_owned(),
            ));
        }
        for (tier, fee) in &price.container_per_session {
            if !pricing::valid_container_tier(tier) || !valid_nonneg_decimal(fee) {
                return Err(CatalogError::Validation(
                    "invalid container tier rate".to_owned(),
                ));
            }
            priced = true;
        }
        if !priced {
            return Err(CatalogError::Validation(
                "a price needs at least one rate".to_owned(),
            ));
        }
        validate_tiers(price)?;
        if let Some(windows) = &price.windows {
            validate_windows(windows)?;
        }
        let mut seen_unrep = HashSet::new();
        for item in &price.unrepresentable {
            if !UNREPRESENTABLE_COMPONENTS.contains(&item.component.as_str())
                || item.detail.is_empty()
                || !seen_unrep.insert(item.component.as_str())
            {
                return Err(CatalogError::Validation(format!(
                    "unrepresentable component {:?} is invalid or repeated",
                    item.component
                )));
            }
        }
        self.validate_provenance(&price.provenance)
    }

    fn validate_provenance(&self, prov: &Provenance) -> Result<(), CatalogError> {
        let valid_url = Url::parse(&prov.source_url)
            .is_ok_and(|u| u.scheme() == "https" && u.host_str().is_some());
        if !valid_url {
            return Err(CatalogError::Validation(
                "provenance needs an HTTPS source URL".to_owned(),
            ));
        }
        if prov.observed_at > self.published_at {
            return Err(CatalogError::Validation(
                "provenance needs an observation time no later than publication".to_owned(),
            ));
        }
        Ok(())
    }
}

fn validate_scalar_rates(price: &Price) -> Result<bool, CatalogError> {
    let mut priced = false;
    let all_rates = [
        price.input_per_million.as_deref(),
        price.cached_input_per_million.as_deref(),
        price.cache_write_input_per_million.as_deref(),
        price.cache_write_5m_input_per_million.as_deref(),
        price.cache_write_1h_input_per_million.as_deref(),
        price.output_per_million.as_deref(),
        price.audio_input_per_million.as_deref(),
        price.cached_audio_input_per_million.as_deref(),
        price.audio_output_per_million.as_deref(),
        price.image_input_per_million.as_deref(),
        price.cached_image_input_per_million.as_deref(),
        price.image_output_per_million.as_deref(),
        price.unit_price.as_deref(),
        price.per_request.as_deref(),
        price.batch_multiplier.as_deref(),
        price.training_per_million.as_deref(),
        price.storage_per_gib_day.as_deref(),
        price.cache_storage_per_million_token_hour.as_deref(),
    ];
    for rate in all_rates.into_iter().flatten() {
        if !valid_nonneg_decimal(rate) {
            return Err(CatalogError::Validation(format!(
                "rate {rate:?} is not a decimal"
            )));
        }
        priced = true;
    }
    let has_cache = price.cached_input_per_million.is_some()
        || price.cache_write_input_per_million.is_some()
        || price.cache_write_5m_input_per_million.is_some()
        || price.cache_write_1h_input_per_million.is_some();
    if has_cache && price.input_per_million.is_none() {
        return Err(CatalogError::Validation(
            "a cache rate needs an input rate".to_owned(),
        ));
    }
    Ok(priced)
}

fn validate_lifecycle(lc: &Lifecycle) -> Result<(), CatalogError> {
    if lc.deprecated_at.is_none() && lc.retires_at.is_none() {
        return Err(CatalogError::Validation(
            "a lifecycle needs a deprecation or retirement date".to_owned(),
        ));
    }
    let dep = lc
        .deprecated_at
        .as_deref()
        .map(|s| NaiveDate::parse_from_str(s, "%Y-%m-%d"))
        .transpose()
        .map_err(|_| CatalogError::Validation("invalid deprecated_at date".to_owned()))?;
    let ret = lc
        .retires_at
        .as_deref()
        .map(|s| NaiveDate::parse_from_str(s, "%Y-%m-%d"))
        .transpose()
        .map_err(|_| CatalogError::Validation("invalid retires_at date".to_owned()))?;
    if let (Some(d), Some(r)) = (dep, ret)
        && r < d
    {
        return Err(CatalogError::Validation(
            "a model retires after its deprecation".to_owned(),
        ));
    }
    Ok(())
}

fn validate_tiers(price: &Price) -> Result<(), CatalogError> {
    if price.tiers.len() > pricing::MAX_TIERS {
        return Err(CatalogError::Validation(format!(
            "tiers take at most {} thresholds",
            pricing::MAX_TIERS
        )));
    }
    let entry_mask = [
        price.input_per_million.is_some(),
        price.cached_input_per_million.is_some(),
        price.cache_write_input_per_million.is_some(),
        price.cache_write_5m_input_per_million.is_some(),
        price.cache_write_1h_input_per_million.is_some(),
        price.output_per_million.is_some(),
        price.audio_input_per_million.is_some(),
        price.cached_audio_input_per_million.is_some(),
        price.audio_output_per_million.is_some(),
        price.image_input_per_million.is_some(),
        price.cached_image_input_per_million.is_some(),
        price.image_output_per_million.is_some(),
    ];
    let mut prev = 0i64;
    for (idx, tier) in price.tiers.iter().enumerate() {
        if tier.above_input_tokens <= 0 || (idx > 0 && tier.above_input_tokens <= prev) {
            return Err(CatalogError::Validation(
                "tier thresholds must be positive and strictly increasing".to_owned(),
            ));
        }
        prev = tier.above_input_tokens;
        let rates = [
            tier.input_per_million.as_deref(),
            tier.cached_input_per_million.as_deref(),
            tier.cache_write_input_per_million.as_deref(),
            tier.cache_write_5m_input_per_million.as_deref(),
            tier.cache_write_1h_input_per_million.as_deref(),
            tier.output_per_million.as_deref(),
            tier.audio_input_per_million.as_deref(),
            tier.cached_audio_input_per_million.as_deref(),
            tier.audio_output_per_million.as_deref(),
            tier.image_input_per_million.as_deref(),
            tier.cached_image_input_per_million.as_deref(),
            tier.image_output_per_million.as_deref(),
        ];
        for (present, rate) in entry_mask.into_iter().zip(rates) {
            if present != rate.is_some() {
                return Err(CatalogError::Validation(
                    "a tier names the same per-million rates as its entry".to_owned(),
                ));
            }
            if let Some(r) = rate
                && !valid_nonneg_decimal(r)
            {
                return Err(CatalogError::Validation(format!(
                    "tier rate {r:?} is not a decimal"
                )));
            }
        }
    }
    Ok(())
}

fn validate_windows(windows: &Windows) -> Result<(), CatalogError> {
    if windows.time_zone.is_empty()
        || windows.periods.is_empty()
        || windows.periods.len() > pricing::MAX_WINDOW_PERIODS
    {
        return Err(CatalogError::Validation(
            "windows require a time zone and bounded periods".to_owned(),
        ));
    }
    let mut seen_periods: Vec<(&[u8], u16, u16)> = Vec::with_capacity(windows.periods.len());
    for period in &windows.periods {
        if period.days.is_empty() {
            return Err(CatalogError::Validation(
                "a window period needs days".to_owned(),
            ));
        }
        let mut day_set = HashSet::new();
        for &day in &period.days {
            if !(1..=7).contains(&day) || !day_set.insert(day) {
                return Err(CatalogError::Validation(
                    "window days must be unique ISO weekdays 1-7".to_owned(),
                ));
            }
        }
        let Some(start) = pricing::window_minutes(&period.start, false) else {
            return Err(CatalogError::Validation(
                "invalid window start time".to_owned(),
            ));
        };
        let Some(end) = pricing::window_minutes(&period.end, true) else {
            return Err(CatalogError::Validation(
                "invalid window end time".to_owned(),
            ));
        };
        if end <= start || !valid_nonneg_decimal(&period.multiplier) {
            return Err(CatalogError::Validation(
                "invalid window range or multiplier".to_owned(),
            ));
        }
        for &(earlier_days, e_start, e_end) in &seen_periods {
            let shared = period.days.iter().any(|d| earlier_days.contains(d));
            if shared && start < e_end && e_start < end {
                return Err(CatalogError::Validation(
                    "window period overlaps an earlier one".to_owned(),
                ));
            }
        }
        seen_periods.push((&period.days, start, end));
    }
    Ok(())
}

fn valid_nonneg_decimal(raw: &str) -> bool {
    !raw.is_empty()
        && !raw.starts_with('-')
        && !raw.starts_with('+')
        && raw.trim() == raw
        && raw.parse::<Decimal>().is_ok_and(|d| !d.is_sign_negative())
}

fn valid_vendor_id(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=64).contains(&bytes.len())
        && (bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit())
        && bytes
            .iter()
            .all(|&b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'_' | b'-'))
}

fn valid_model_id(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=256).contains(&bytes.len())
        && (bytes[0].is_ascii_alphanumeric() || bytes[0] == b'@')
        && bytes.iter().all(|&b| {
            b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'/' | b'@' | b'+' | b'-')
        })
}

fn valid_canonical_model(value: &str) -> bool {
    let Some((org, model)) = value.split_once('/') else {
        return false;
    };
    let ob = org.as_bytes();
    let mb = model.as_bytes();
    (1..=64).contains(&ob.len())
        && (ob[0].is_ascii_lowercase() || ob[0].is_ascii_digit())
        && ob.iter().all(|&b| {
            b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'.' | b'_' | b'-')
        })
        && (1..=128).contains(&mb.len())
        && mb[0].is_ascii_alphanumeric()
        && mb
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-'))
}
