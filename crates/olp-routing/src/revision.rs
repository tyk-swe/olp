use chrono::{DateTime, Utc};
use olp_connectors::PluginBinding;
use serde::{Deserialize, Serialize};

use crate::behavior::{Shadow, decode_behavior};
use crate::error::RoutingError;
use crate::fidelity::decode_fidelity;
use crate::policy::Policy;
use crate::types::{Capability, Configuration, Provider, Route, Slot, Target};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RevisionListing {
    pub endpoint: String,
    #[serde(default)]
    pub api_version: String,
    pub credential_id: String,
    pub credential_version: i32,
    pub listed_at: DateTime<Utc>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RevisionCapability {
    pub operation: String,
    pub surface: String,
    pub mode: String,
    pub source: String,
    #[serde(default)]
    pub tool_calls: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub certified_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RevisionModel {
    pub id: String,
    pub upstream_model: String,
    #[serde(default)]
    pub display_name: String,
    #[serde(default)]
    pub capabilities: Vec<RevisionCapability>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub listing: Option<RevisionListing>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RevisionSlot {
    #[serde(flatten)]
    pub slot: Slot,
    #[serde(default)]
    pub default: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub observed_principal: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PublishedTarget {
    pub id: String,
    pub provider_model_id: String,
    pub provider_id: String,
    #[serde(default)]
    pub provider_name: String,
    pub provider_model: String,
    #[serde(default)]
    pub priority: i32,
    #[serde(default)]
    pub weight: i64,
    #[serde(default)]
    pub timeout_ms: i64,
    #[serde(default)]
    pub position: i32,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tags: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub shadow: Option<Shadow>,
}

#[derive(Debug, Clone)]
pub struct ProviderRevision {
    pub id: String,
    pub revision_id: String,
    pub name: String,
    pub state: String,
    pub project_id: Option<String>,
    pub configuration: Vec<u8>,
    pub models: Vec<u8>,
    pub slots: Vec<u8>,
    pub installed_plugin: Option<Vec<u8>>,
}

pub fn observed_principal(slots: &[RevisionSlot]) -> String {
    slots
        .iter()
        .find(|slot| !slot.observed_principal.is_empty())
        .map(|slot| slot.observed_principal.clone())
        .unwrap_or_default()
}

pub fn decode_provider_revision(revision: &ProviderRevision) -> Result<Provider, RoutingError> {
    let cfg: Configuration = serde_json::from_slice(&revision.configuration)
        .map_err(|e| RoutingError::invalid(format!("provider {} revision: {e}", revision.id)))?;
    let models: Vec<RevisionModel> = serde_json::from_slice(&revision.models)
        .map_err(|e| RoutingError::invalid(format!("provider {} revision: {e}", revision.id)))?;
    let slots: Vec<RevisionSlot> = serde_json::from_slice(&revision.slots)
        .map_err(|e| RoutingError::invalid(format!("provider {} revision: {e}", revision.id)))?;

    let plugin = if cfg.identity.kind == "plugin" {
        revision
            .installed_plugin
            .as_deref()
            .filter(|raw| !raw.is_empty())
            .map(|raw| {
                decode_plugin_binding(
                    &cfg.identity.profile_revision,
                    raw,
                    &cfg.identity.profile_id,
                )
            })
            .transpose()?
    } else {
        None
    };

    let mut capabilities = Vec::new();
    for model in models {
        for cap in model.capabilities {
            if cap.source == "certified" {
                capabilities.push(Capability {
                    model: model.upstream_model.clone(),
                    operation: cap.operation,
                    surface: cap.surface,
                    mode: cap.mode,
                    tool_calls: cap.tool_calls,
                });
            }
        }
    }

    let principal = observed_principal(&slots);
    let mut active_credential = None;
    let mut default_slot_id = String::new();
    let mut out_slots = Vec::with_capacity(slots.len());
    for rev_slot in slots {
        if rev_slot.default {
            active_credential.clone_from(&rev_slot.slot.credential_id);
            default_slot_id.clone_from(&rev_slot.slot.id);
        }
        out_slots.push(rev_slot.slot);
    }

    Ok(Provider {
        identity: cfg.identity,
        options: cfg.options.options,
        plugin,
        id: revision.id.clone(),
        name: revision.name.clone(),
        enabled: revision.state == "active",
        default_slot_id,
        active_credential,
        capabilities,
        revision_id: revision.revision_id.clone(),
        project_id: revision.project_id.clone(),
        limits: cfg.options.limits,
        commitment: cfg.options.commitment,
        pending_commitment: None,
        health_probe: cfg.options.health_probe,
        shared_token_quotas: cfg.options.shared_token_quotas,
        slots: out_slots,
        observed_principal: principal,
        metadata: None,
        capability_set: None,
    })
}

fn decode_plugin_binding(
    digest: &str,
    manifest_raw: &[u8],
    profile_id: &str,
) -> Result<PluginBinding, RoutingError> {
    if let Ok(binding) = serde_json::from_slice::<PluginBinding>(manifest_raw) {
        return Ok(binding);
    }
    let manifest: serde_json::Value = serde_json::from_slice(manifest_raw)
        .map_err(|e| RoutingError::invalid(format!("plugin manifest: {e}")))?;
    let profiles = manifest
        .get("profiles")
        .and_then(serde_json::Value::as_array)
        .ok_or_else(|| RoutingError::invalid("plugin manifest missing profiles"))?;
    let matched = profiles
        .iter()
        .find(|p| p.get("id").and_then(serde_json::Value::as_str) == Some(profile_id))
        .ok_or_else(|| {
            RoutingError::invalid(format!("plugin manifest has no profile {profile_id:?}"))
        })?;
    let profile: olp_connectors::Profile = serde_json::from_value(matched.clone())
        .map_err(|e| RoutingError::invalid(format!("plugin profile {profile_id:?}: {e}")))?;
    let address = matched
        .get("address")
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .to_owned();
    let signing = matched
        .get("signing")
        .and_then(serde_json::Value::as_bool)
        .unwrap_or(false);
    Ok(PluginBinding {
        digest: digest.to_owned(),
        profile,
        address,
        signing,
        headers: std::collections::BTreeMap::new(),
        query: std::collections::BTreeMap::new(),
    })
}

#[derive(Debug, Clone)]
pub struct RouteRevision {
    pub id: String,
    pub slug: String,
    pub revision_id: String,
    pub revision: i32,
    pub overall_timeout: i64,
    pub max_attempts: i32,
    pub published_at: DateTime<Utc>,
    pub project_id: Option<String>,
    pub operations: Vec<u8>,
    pub targets: Vec<u8>,
    pub policy: Option<Vec<u8>>,
    pub fidelity: Vec<u8>,
    pub behavior: Vec<u8>,
}

pub fn decode_route_revision(revision: &RouteRevision) -> Result<Route, RoutingError> {
    let operations: Vec<String> = serde_json::from_slice(&revision.operations)
        .map_err(|e| RoutingError::invalid(format!("route {} revision: {e}", revision.slug)))?;
    let published_targets: Vec<PublishedTarget> = serde_json::from_slice(&revision.targets)
        .map_err(|e| RoutingError::invalid(format!("route {} revision: {e}", revision.slug)))?;
    let policy = match &revision.policy {
        Some(raw) if !raw.is_empty() && raw.trim_ascii() != b"null" => {
            let parsed: Policy = serde_json::from_slice(raw).map_err(|e| {
                RoutingError::invalid(format!("route {} policy: {e}", revision.slug))
            })?;
            Some(parsed)
        }
        _ => None,
    };
    let fidelity = decode_fidelity(&revision.fidelity)
        .map_err(|e| RoutingError::invalid(format!("route {} fidelity: {e}", revision.slug)))?;
    let behavior = decode_behavior(&revision.behavior)
        .map_err(|e| RoutingError::invalid(format!("route {}: {e}", revision.slug)))?;

    let targets = published_targets
        .into_iter()
        .map(|t| Target {
            id: t.id,
            provider_id: t.provider_id,
            provider_model: t.provider_model,
            priority: t.priority,
            weight: t.weight,
            timeout: t.timeout_ms,
            routing_id: t.provider_model_id,
            tags: t.tags,
            shadow: t.shadow,
            routing_uuid: None,
        })
        .collect();

    Ok(Route {
        id: revision.id.clone(),
        slug: revision.slug.clone(),
        operations,
        overall_timeout: revision.overall_timeout,
        max_attempts: revision.max_attempts,
        targets,
        routing_id: revision.id.clone(),
        revision_id: revision.revision_id.clone(),
        revision: revision.revision,
        published_at: Some(revision.published_at),
        policy,
        project_id: revision.project_id.clone(),
        fidelity,
        behavior,
        routing_uuid: None,
    })
}
