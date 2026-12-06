mod validate;

use std::collections::BTreeMap;
use std::sync::OnceLock;

use chrono::{DateTime, Utc};
use olp_platform::signing::{self, Keyring};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use thiserror::Error;

pub const API_VERSION: &str = "openllmproxy.dev/catalog/v2";
pub const MAX_BYTES: usize = 8 << 20;

const EMBEDDED_DOCUMENT: &[u8] = include_bytes!("catalog.json");
const EMBEDDED_SIGNATURE: &[u8] = include_bytes!("catalog.json.sig");

#[derive(Debug, Error)]
pub enum CatalogError {
    #[error("catalog signature error: {0}")]
    Signature(String),
    #[error("catalog decode error: {0}")]
    Decode(String),
    #[error("catalog validation error: {0}")]
    Validation(String),
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Catalog {
    pub api_version: String,
    pub published_at: DateTime<Utc>,
    pub currency: String,
    #[serde(default)]
    pub estimation: Vec<Estimation>,
    pub vendors: Vec<Vendor>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Provenance {
    pub source_url: String,
    pub observed_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Estimation {
    pub family: String,
    pub factor: String,
    pub provenance: Provenance,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Vendor {
    pub id: String,
    pub name: String,
    pub models: Vec<Model>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Model {
    pub id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub aliases: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub canonical_model: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub context_length: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_output_tokens: Option<i64>,
    pub input_modalities: Vec<String>,
    pub output_modalities: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supported_parameters: Option<Vec<String>>,
    pub capabilities: Capabilities,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lifecycle: Option<Lifecycle>,
    pub prices: Vec<Price>,
    pub provenance: Provenance,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Capabilities {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tools: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub structured_outputs: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub reasoning: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prompt_caching: Option<bool>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Lifecycle {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub deprecated_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub retires_at: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub replacement: String,
    pub provenance: Provenance,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Price {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub training_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub storage_per_gib_day: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_storage_per_million_token_hour: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub container_per_session: BTreeMap<String, String>,
    pub operation: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cached_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_5m_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_1h_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub audio_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cached_audio_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub audio_output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub image_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cached_image_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub image_output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unit_price: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub per_request: Option<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub tool_calls: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tiers: Vec<Tier>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub windows: Option<Windows>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub batch_multiplier: Option<String>,
    pub unrepresentable: Vec<Unrepresentable>,
    pub provenance: Provenance,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Tier {
    pub above_input_tokens: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cached_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_5m_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache_write_1h_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub audio_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cached_audio_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub audio_output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub image_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cached_image_input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub image_output_per_million: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Windows {
    pub time_zone: String,
    pub periods: Vec<WindowPeriod>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WindowPeriod {
    pub days: Vec<u8>,
    pub start: String,
    pub end: String,
    pub multiplier: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Unrepresentable {
    pub component: String,
    pub detail: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SignedCatalog {
    pub catalog: Catalog,
    pub sha256: String,
    pub key_id: String,
}

impl Catalog {
    pub fn lookup_model(&self, vendor_id: &str, model_id: &str) -> Option<&Model> {
        let vendor = self.vendors.iter().find(|v| v.id == vendor_id)?;
        vendor
            .models
            .iter()
            .find(|m| m.id == model_id || m.aliases.iter().any(|a| a == model_id))
    }
}

pub fn decode(document: &[u8]) -> Result<Catalog, CatalogError> {
    signing::decode_document(document, "the catalog", API_VERSION, MAX_BYTES)
        .map_err(|err| CatalogError::Decode(err.to_string()))
}

pub fn load(
    document: &[u8],
    signature: &[u8],
    keys: &Keyring,
) -> Result<SignedCatalog, CatalogError> {
    let key_id = keys
        .verify(document, signature)
        .map_err(|err| CatalogError::Signature(err.to_string()))?;
    let catalog = decode(document)?;
    catalog.validate()?;
    let sha256 = hex::encode(Sha256::digest(document));
    Ok(SignedCatalog {
        catalog,
        sha256,
        key_id,
    })
}

pub fn embedded() -> Result<&'static SignedCatalog, CatalogError> {
    static EMBEDDED: OnceLock<Result<SignedCatalog, String>> = OnceLock::new();
    let result = EMBEDDED.get_or_init(|| {
        let keys = signing::trusted().map_err(|err| err.to_string())?;
        load(EMBEDDED_DOCUMENT, EMBEDDED_SIGNATURE, keys).map_err(|err| err.to_string())
    });
    match result {
        Ok(signed) => Ok(signed),
        Err(message) => Err(CatalogError::Signature(message.clone())),
    }
}
