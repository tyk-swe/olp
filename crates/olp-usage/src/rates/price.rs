use std::collections::BTreeMap;

use serde::{Deserialize, Deserializer, Serialize};
use serde_json::Value;

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Price {
    pub training_per_million: Option<String>,
    pub storage_per_gib_day: Option<String>,
    pub cache_storage_per_million_token_hour: Option<String>,
    #[serde(default)]
    pub container_per_session: BTreeMap<String, String>,
    pub vendor_id: Option<String>,
    pub provider_kind: String,
    pub provider_id: Option<String>,
    pub model: String,
    pub operation: String,
    pub input_per_million: Option<String>,
    pub cached_input_per_million: Option<String>,
    pub cache_write_input_per_million: Option<String>,
    pub cache_write_5m_input_per_million: Option<String>,
    pub cache_write_1h_input_per_million: Option<String>,
    pub output_per_million: Option<String>,
    pub audio_input_per_million: Option<String>,
    pub cached_audio_input_per_million: Option<String>,
    pub audio_output_per_million: Option<String>,
    pub image_input_per_million: Option<String>,
    pub cached_image_input_per_million: Option<String>,
    pub image_output_per_million: Option<String>,
    pub unit_price: Option<String>,
    pub per_request: Option<String>,
    pub batch_multiplier: Option<String>,
    #[serde(default)]
    pub tool_calls: BTreeMap<String, String>,
    #[serde(default)]
    pub tiers: Vec<PriceTier>,
    pub windows: Option<PriceWindows>,
    pub currency: String,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PriceTier {
    pub above_input_tokens: i64,
    pub input_per_million: Option<String>,
    pub cached_input_per_million: Option<String>,
    pub cache_write_input_per_million: Option<String>,
    pub cache_write_5m_input_per_million: Option<String>,
    pub cache_write_1h_input_per_million: Option<String>,
    pub output_per_million: Option<String>,
    pub audio_input_per_million: Option<String>,
    pub cached_audio_input_per_million: Option<String>,
    pub audio_output_per_million: Option<String>,
    pub image_input_per_million: Option<String>,
    pub cached_image_input_per_million: Option<String>,
    pub image_output_per_million: Option<String>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PriceWindows {
    pub time_zone: String,
    #[serde(default)]
    pub periods: Vec<PriceWindowPeriod>,
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PriceWindowPeriod {
    #[serde(default)]
    pub days: Vec<i32>,
    pub start: String,
    pub end: String,
    pub multiplier: String,
}

pub fn decode_container_rates(price: &mut Price, raw: Option<&str>) -> Result<(), String> {
    let Some(text) = raw else {
        return Ok(());
    };
    let map: BTreeMap<String, JsonDecimal> = serde_json::from_str(text)
        .map_err(|err| format!("stored container rates invalid: {err}"))?;
    price.container_per_session = map.into_iter().map(|(k, v)| (k, v.0)).collect();
    Ok(())
}

pub fn unmarshal_price_components(
    price: &mut Price,
    tool_calls: Option<&str>,
    tiers: Option<&str>,
    windows: Option<&str>,
    label: &str,
) -> Result<(), String> {
    if let Some(raw) = tool_calls {
        let parsed: BTreeMap<String, JsonDecimal> = serde_json::from_str(raw)
            .map_err(|_| format!("stored {label} tool fees are invalid"))?;
        price.tool_calls = parsed.into_iter().map(|(k, v)| (k, v.0)).collect();
    }
    if let Some(raw) = tiers {
        let parsed: Vec<TierRowJson> =
            serde_json::from_str(raw).map_err(|_| format!("stored {label} tiers are invalid"))?;
        price.tiers = parsed.into_iter().map(TierRowJson::into_tier).collect();
    }
    if let Some(raw) = windows {
        let parsed: WindowsRowJson =
            serde_json::from_str(raw).map_err(|_| format!("stored {label} windows are invalid"))?;
        price.windows = Some(parsed.into_windows());
    }
    Ok(())
}

#[derive(Debug, Clone)]
struct JsonDecimal(String);

impl<'de> Deserialize<'de> for JsonDecimal {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let value = Value::deserialize(deserializer)?;
        match value {
            Value::String(s) => Ok(Self(s)),
            Value::Number(n) => Ok(Self(n.to_string())),
            _ => Err(serde::de::Error::custom(
                "expected decimal string or number",
            )),
        }
    }
}

#[derive(Deserialize)]
struct TierRowJson {
    above_input_tokens: i64,
    #[serde(default)]
    input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cached_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cache_write_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cache_write_5m_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cache_write_1h_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    output_per_million: Option<JsonDecimal>,
    #[serde(default)]
    audio_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cached_audio_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    audio_output_per_million: Option<JsonDecimal>,
    #[serde(default)]
    image_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cached_image_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    image_output_per_million: Option<JsonDecimal>,
}

impl TierRowJson {
    fn into_tier(self) -> PriceTier {
        PriceTier {
            above_input_tokens: self.above_input_tokens,
            input_per_million: self.input_per_million.map(|d| d.0),
            cached_input_per_million: self.cached_input_per_million.map(|d| d.0),
            cache_write_input_per_million: self.cache_write_input_per_million.map(|d| d.0),
            cache_write_5m_input_per_million: self.cache_write_5m_input_per_million.map(|d| d.0),
            cache_write_1h_input_per_million: self.cache_write_1h_input_per_million.map(|d| d.0),
            output_per_million: self.output_per_million.map(|d| d.0),
            audio_input_per_million: self.audio_input_per_million.map(|d| d.0),
            cached_audio_input_per_million: self.cached_audio_input_per_million.map(|d| d.0),
            audio_output_per_million: self.audio_output_per_million.map(|d| d.0),
            image_input_per_million: self.image_input_per_million.map(|d| d.0),
            cached_image_input_per_million: self.cached_image_input_per_million.map(|d| d.0),
            image_output_per_million: self.image_output_per_million.map(|d| d.0),
        }
    }
}

#[derive(Deserialize)]
struct WindowPeriodRowJson {
    #[serde(default)]
    days: Vec<i32>,
    start: String,
    end: String,
    multiplier: JsonDecimal,
}

#[derive(Deserialize)]
struct WindowsRowJson {
    time_zone: String,
    #[serde(default)]
    periods: Vec<WindowPeriodRowJson>,
}

impl WindowsRowJson {
    fn into_windows(self) -> PriceWindows {
        PriceWindows {
            time_zone: self.time_zone,
            periods: self
                .periods
                .into_iter()
                .map(|p| PriceWindowPeriod {
                    days: p.days,
                    start: p.start,
                    end: p.end,
                    multiplier: p.multiplier.0,
                })
                .collect(),
        }
    }
}

#[derive(Deserialize)]
struct PriceRowJson {
    #[serde(default)]
    provider_kind: String,
    #[serde(default)]
    vendor_id: Option<String>,
    #[serde(default)]
    provider_id: Option<String>,
    #[serde(default)]
    model: String,
    #[serde(default)]
    operation: String,
    #[serde(default)]
    currency: String,
    #[serde(default)]
    input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cached_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cache_write_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cache_write_5m_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cache_write_1h_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    output_per_million: Option<JsonDecimal>,
    #[serde(default)]
    audio_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cached_audio_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    audio_output_per_million: Option<JsonDecimal>,
    #[serde(default)]
    image_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    cached_image_input_per_million: Option<JsonDecimal>,
    #[serde(default)]
    image_output_per_million: Option<JsonDecimal>,
    #[serde(default)]
    unit_price: Option<JsonDecimal>,
    #[serde(default)]
    per_request: Option<JsonDecimal>,
    #[serde(default)]
    batch_multiplier: Option<JsonDecimal>,
    #[serde(default)]
    training_per_million: Option<JsonDecimal>,
    #[serde(default)]
    storage_per_gib_day: Option<JsonDecimal>,
    #[serde(default)]
    cache_storage_per_million_token_hour: Option<JsonDecimal>,
    #[serde(default)]
    tool_calls: Option<BTreeMap<String, JsonDecimal>>,
    #[serde(default)]
    container_per_session: Option<BTreeMap<String, JsonDecimal>>,
    #[serde(default)]
    tiers: Option<Vec<TierRowJson>>,
    #[serde(default)]
    windows: Option<WindowsRowJson>,
}

pub fn decode_price_row_json(raw: &[u8]) -> Result<Price, String> {
    let row: PriceRowJson =
        serde_json::from_slice(raw).map_err(|err| format!("decode price row: {err}"))?;
    Ok(Price {
        provider_kind: row.provider_kind,
        vendor_id: row.vendor_id,
        provider_id: row.provider_id,
        model: row.model,
        operation: row.operation,
        currency: row.currency.trim().to_owned(),
        input_per_million: row.input_per_million.map(|d| d.0),
        cached_input_per_million: row.cached_input_per_million.map(|d| d.0),
        cache_write_input_per_million: row.cache_write_input_per_million.map(|d| d.0),
        cache_write_5m_input_per_million: row.cache_write_5m_input_per_million.map(|d| d.0),
        cache_write_1h_input_per_million: row.cache_write_1h_input_per_million.map(|d| d.0),
        output_per_million: row.output_per_million.map(|d| d.0),
        audio_input_per_million: row.audio_input_per_million.map(|d| d.0),
        cached_audio_input_per_million: row.cached_audio_input_per_million.map(|d| d.0),
        audio_output_per_million: row.audio_output_per_million.map(|d| d.0),
        image_input_per_million: row.image_input_per_million.map(|d| d.0),
        cached_image_input_per_million: row.cached_image_input_per_million.map(|d| d.0),
        image_output_per_million: row.image_output_per_million.map(|d| d.0),
        unit_price: row.unit_price.map(|d| d.0),
        per_request: row.per_request.map(|d| d.0),
        batch_multiplier: row.batch_multiplier.map(|d| d.0),
        training_per_million: row.training_per_million.map(|d| d.0),
        storage_per_gib_day: row.storage_per_gib_day.map(|d| d.0),
        cache_storage_per_million_token_hour: row.cache_storage_per_million_token_hour.map(|d| d.0),
        tool_calls: row
            .tool_calls
            .unwrap_or_default()
            .into_iter()
            .map(|(k, v)| (k, v.0))
            .collect(),
        container_per_session: row
            .container_per_session
            .unwrap_or_default()
            .into_iter()
            .map(|(k, v)| (k, v.0))
            .collect(),
        tiers: row
            .tiers
            .unwrap_or_default()
            .into_iter()
            .map(TierRowJson::into_tier)
            .collect(),
        windows: row.windows.map(WindowsRowJson::into_windows),
    })
}
