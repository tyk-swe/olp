use std::collections::{BTreeMap, HashSet};
use std::time::Duration;

use crate::error::RoutingError;
use crate::metadata::{DecodedMetadata, ModelMetadata, decode_metadata_value};
use chrono::{DateTime, Utc};
use olp_connectors::{
    AuthMode, ConnectorConfig, ConnectorKind, DefaultSet, ModelBinding, PluginBinding,
};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use uuid::Uuid;

pub use crate::route::{Route, Target};
use crate::shared_quota::{SharedTokenQuota, shared_token_quota_group_id};
use crate::supply::Supply;

pub const MIN_PROBE_INTERVAL_SECONDS: i64 = 60;
pub const MAX_PROBE_INTERVAL_SECONDS: i64 = 86_400;

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Generation {
    pub id: String,
    #[serde(default)]
    pub ordinal: i64,
    #[serde(default)]
    pub activated_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct Capability {
    pub model: String,
    pub operation: String,
    pub surface: String,
    pub mode: String,
    #[serde(default, skip_serializing_if = "is_false")]
    pub tool_calls: bool,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Limits {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_concurrency: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub requests_per_minute: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tokens_per_minute: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_tokens_per_minute: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_tokens_per_minute: Option<i64>,
    #[serde(flatten)]
    pub supply: Supply,
}

impl Limits {
    pub fn configured(&self) -> Option<&Self> {
        if self.requests_per_minute.is_none()
            && !self.token_limited()
            && self.max_concurrency.is_none()
            && self.supply.costs().is_none()
        {
            return None;
        }
        Some(self)
    }

    pub const fn token_limited(&self) -> bool {
        self.tokens_per_minute.is_some()
            || self.input_tokens_per_minute.is_some()
            || self.output_tokens_per_minute.is_some()
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Slot {
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub priority: i32,
    #[serde(default)]
    pub weight: i64,
    #[serde(default)]
    pub credential_id: Option<String>,
    #[serde(default)]
    pub credential_version: Option<i32>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_models: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_routes: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub allowed_api_keys: Vec<String>,
    #[serde(flatten)]
    pub limits: Limits,
    #[serde(skip)]
    pub(crate) id_uuid: Option<Uuid>,
}

impl Slot {
    pub fn allows(&self, model: &str, route: &str, key_id: &str) -> bool {
        self.allows_model_route(model, route)
            && (self.allowed_api_keys.is_empty()
                || (!key_id.is_empty() && self.allowed_api_keys.iter().any(|k| k == key_id)))
    }

    pub fn allows_model_route(&self, model: &str, route: &str) -> bool {
        self.enabled
            && (self.allowed_models.is_empty() || self.allowed_models.iter().any(|m| m == model))
            && (self.allowed_routes.is_empty() || self.allowed_routes.iter().any(|r| r == route))
    }

    pub const fn token_limited(&self) -> bool {
        self.limits.token_limited()
    }

    pub fn resolve_uuid(&self) -> Result<Uuid, uuid::Error> {
        self.id_uuid.map_or_else(|| Uuid::parse_str(&self.id), Ok)
    }
}

pub fn valid_commitment_period(period: &str) -> bool {
    matches!(period, "hour" | "day" | "month")
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Commitment {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub effective_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ends_at: Option<DateTime<Utc>>,
    pub amount: String,
    pub period: String,
}

impl Commitment {
    pub fn active_at(&self, at: DateTime<Utc>) -> bool {
        self.effective_at.is_none_or(|eff| at >= eff) && self.ends_at.is_none_or(|end| at < end)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HealthProbe {
    pub interval_seconds: i64,
}

impl HealthProbe {
    pub fn validate(&self, field: &str) -> Result<(), RoutingError> {
        if self.interval_seconds < MIN_PROBE_INTERVAL_SECONDS
            || self.interval_seconds > MAX_PROBE_INTERVAL_SECONDS
        {
            return Err(RoutingError::validation(
                format!("{field}.interval_seconds"),
                "Probe at most once a minute and at least once a day.",
            ));
        }
        Ok(())
    }

    pub fn interval(&self) -> Duration {
        Duration::from_secs(u64::try_from(self.interval_seconds.max(0)).unwrap_or(0))
    }
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Eligibility {
    #[default]
    #[serde(rename = "")]
    Eligible,
    Revoked,
    Lapsed,
    StaleAuthority,
    #[serde(rename = "external_secret_unavailable")]
    ExternalUnavailable,
}

impl Eligibility {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Eligible => "",
            Self::Revoked => "revoked",
            Self::Lapsed => "lapsed",
            Self::StaleAuthority => "stale_authority",
            Self::ExternalUnavailable => "external_secret_unavailable",
        }
    }

    pub const fn is_eligible(self) -> bool {
        matches!(self, Self::Eligible)
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct NetworkConfig {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub trust_roots_pem: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub credential_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub connect_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tls_handshake_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response_header_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub idle_conn_timeout_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_idle_conns: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_idle_conns_per_host: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_conns_per_host: Option<usize>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProviderIdentity {
    #[serde(default)]
    pub kind: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub auth_mode: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub profile_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub profile_revision: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub endpoint: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cloud_region: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub cloud_project: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub deployment: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub api_version: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProviderOptions {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub credential_source: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub network: Option<NetworkConfig>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub plugin_options: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub semantic_headers: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub query_settings: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub operation_defaults: BTreeMap<String, DefaultSet>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub bindings: BTreeMap<String, ModelBinding>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub vendor_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub document_uri_prefixes: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub credential_headers: Vec<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub models: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ConfigurationOptions {
    #[serde(flatten)]
    pub options: ProviderOptions,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<Limits>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub commitment: Option<Commitment>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub health_probe: Option<HealthProbe>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub shared_token_quotas: Vec<SharedTokenQuota>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Configuration {
    #[serde(flatten)]
    pub identity: ProviderIdentity,
    #[serde(default)]
    pub options: ConfigurationOptions,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub(crate) struct CapabilityKey {
    pub model: String,
    pub operation: String,
    pub surface: String,
    pub mode: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Provider {
    #[serde(flatten)]
    pub identity: ProviderIdentity,
    #[serde(flatten)]
    pub options: ProviderOptions,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub plugin: Option<PluginBinding>,
    pub id: String,
    pub name: String,
    #[serde(default)]
    pub enabled: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub default_slot_id: String,
    #[serde(default)]
    pub active_credential: Option<String>,
    #[serde(default)]
    pub capabilities: Vec<Capability>,
    pub revision_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub limits: Option<Limits>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub commitment: Option<Commitment>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pending_commitment: Option<Commitment>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub health_probe: Option<HealthProbe>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub shared_token_quotas: Vec<SharedTokenQuota>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub slots: Vec<Slot>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub observed_principal: String,
    #[serde(skip)]
    pub(crate) metadata: Option<BTreeMap<String, DecodedMetadata>>,
    #[serde(skip)]
    pub(crate) capability_set: Option<HashSet<CapabilityKey>>,
}

impl Provider {
    pub fn metadata(&self, model: &str) -> (ModelMetadata, bool) {
        if let Some(compiled) = &self.metadata {
            return compiled.get(model).map_or_else(
                || (ModelMetadata::default(), false),
                |m| (m.value.clone(), m.valid),
            );
        }
        let decoded = decode_metadata_value(self.options.models.get(model));
        (decoded.value, decoded.valid)
    }

    pub fn supports(&self, model: &str, operation: &str, surface: &str, mode: &str) -> bool {
        if let Some(set) = &self.capability_set {
            return set.contains(&CapabilityKey {
                model: model.to_owned(),
                operation: operation.to_owned(),
                surface: surface.to_owned(),
                mode: mode.to_owned(),
            });
        }
        self.capabilities.iter().any(|c| {
            c.model == model && c.operation == operation && c.surface == surface && c.mode == mode
        })
    }

    pub fn supports_tool_calls(&self, model: &str, surface: &str, mode: &str) -> bool {
        self.capabilities.iter().any(|c| {
            c.model == model
                && c.operation == "generation"
                && c.surface == surface
                && c.mode == mode
                && c.tool_calls
        })
    }

    pub fn commitment_at(&self, at: DateTime<Utc>) -> Option<&Commitment> {
        [self.pending_commitment.as_ref(), self.commitment.as_ref()]
            .into_iter()
            .flatten()
            .find(|commitment| commitment.active_at(at))
    }

    pub fn shared_token_quota_for(&self, model: &str) -> Option<(SharedTokenQuota, String)> {
        let project_id = self.project_id.as_deref()?;
        if model.is_empty() {
            return None;
        }
        self.shared_token_quotas
            .iter()
            .find(|q| q.model == model)
            .map(|q| (q.clone(), shared_token_quota_group_id(project_id, &q.group)))
    }

    pub fn supply(&self) -> Supply {
        self.limits
            .as_ref()
            .map(|l| l.supply.clone())
            .unwrap_or_default()
    }

    pub fn connector(&self) -> Result<ConnectorConfig, RoutingError> {
        let kind: ConnectorKind = self
            .identity
            .kind
            .parse()
            .map_err(|e| RoutingError::invalid(format!("provider {}: {e}", self.id)))?;
        let auth_raw = if self.identity.auth_mode.is_empty() {
            "api_key"
        } else {
            self.identity.auth_mode.as_str()
        };
        let auth_mode: AuthMode = auth_raw
            .parse()
            .map_err(|e| RoutingError::invalid(format!("provider {}: {e}", self.id)))?;
        let network = match &self.options.network {
            Some(net) => Some(
                serde_json::from_value(
                    serde_json::to_value(net).map_err(|e| RoutingError::invalid(e.to_string()))?,
                )
                .map_err(|e| RoutingError::invalid(e.to_string()))?,
            ),
            None => None,
        };
        Ok(ConnectorConfig {
            credential_source: self.options.credential_source.clone(),
            network,
            plugin: self.plugin.clone(),
            plugin_options: self.options.plugin_options.clone(),
            profile_id: self.identity.profile_id.clone(),
            profile_revision: self.identity.profile_revision.clone(),
            semantic_headers: self.options.semantic_headers.clone(),
            query_settings: self.options.query_settings.clone(),
            operation_defaults: self.options.operation_defaults.clone(),
            bindings: self.options.bindings.clone(),
            kind,
            auth_mode,
            endpoint: self.identity.endpoint.clone(),
            cloud_region: self.identity.cloud_region.clone(),
            cloud_project: self.identity.cloud_project.clone(),
            deployment: self.identity.deployment.clone(),
            api_version: self.identity.api_version.clone(),
            vendor_id: self.options.vendor_id.clone(),
            document_uri_prefixes: self.options.document_uri_prefixes.clone(),
            signing_service: String::new(),
            credential_headers: self.options.credential_headers.clone(),
            models: self.options.models.clone(),
            observed_principal: self.observed_principal.clone(),
        })
    }
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if signature"
)]
const fn is_false(v: &bool) -> bool {
    !*v
}

pub(crate) fn valid_uuid(value: &str) -> bool {
    value.len() == 36 && Uuid::parse_str(value).is_ok()
}
