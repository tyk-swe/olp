use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::error::RoutingError;

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ModelMetadata {
    #[serde(default)]
    pub canonical_model: Option<String>,
    #[serde(default)]
    pub input_modalities: Vec<String>,
    #[serde(default)]
    pub output_modalities: Vec<String>,
    #[serde(default)]
    pub context_length: Option<i64>,
    #[serde(default)]
    pub max_output_tokens: Option<i64>,
    #[serde(default)]
    pub supported_parameters: Option<Vec<String>>,
    #[serde(default)]
    pub quantization: Option<String>,
    #[serde(default)]
    pub region: Option<String>,
    #[serde(default)]
    pub data_collection: Option<bool>,
    #[serde(default)]
    pub zero_data_retention: Option<bool>,
    #[serde(default)]
    pub deployment: Option<String>,
    #[serde(default)]
    pub source: Option<String>,
    #[serde(default)]
    pub observed_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Default)]
pub(crate) struct DecodedMetadata {
    pub value: ModelMetadata,
    pub valid: bool,
}

impl ModelMetadata {
    pub fn validate(&self) -> Result<(), RoutingError> {
        if self.context_length.is_some_and(|v| v < 1)
            || self.max_output_tokens.is_some_and(|v| v < 1)
        {
            return Err(RoutingError::invalid("model token limits must be positive"));
        }
        if self
            .supported_parameters
            .as_ref()
            .is_some_and(|params| params.len() > 128)
        {
            return Err(RoutingError::invalid(
                "use at most 128 supported parameters",
            ));
        }
        if let Some(deployment) = &self.deployment
            && (deployment.is_empty()
                || deployment.len() > 200
                || deployment.contains(['\r', '\n', '\0']))
        {
            return Err(RoutingError::invalid("invalid model deployment"));
        }
        if (self.data_collection.is_some() || self.zero_data_retention.is_some())
            && (self.source.as_deref().is_none_or(|s| s.trim().is_empty())
                || self.observed_at.is_none())
        {
            return Err(RoutingError::invalid(
                "privacy declarations require a source and observation time",
            ));
        }
        Ok(())
    }
}

pub(crate) fn decode_metadata_value(raw: Option<&Value>) -> DecodedMetadata {
    let Some(raw) = raw else {
        return DecodedMetadata::default();
    };
    if raw.is_null() {
        return DecodedMetadata::default();
    }
    match serde_json::from_value::<ModelMetadata>(raw.clone()) {
        Ok(value) => DecodedMetadata { value, valid: true },
        Err(_) => DecodedMetadata::default(),
    }
}
