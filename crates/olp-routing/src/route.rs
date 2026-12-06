use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::behavior::{Behavior, Shadow};
use crate::error::RoutingError;
use crate::fidelity::RouteFidelity;
use crate::policy::Policy;

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Target {
    pub id: String,
    pub provider_id: String,
    pub provider_model: String,
    #[serde(default)]
    pub priority: i32,
    #[serde(default)]
    pub weight: i64,
    #[serde(default)]
    pub timeout: i64,
    pub routing_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tags: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub shadow: Option<Shadow>,
    #[serde(skip)]
    pub(crate) routing_uuid: Option<Uuid>,
}

impl Target {
    pub fn resolve_uuid(&self) -> Result<Uuid, uuid::Error> {
        self.routing_uuid
            .map_or_else(|| Uuid::parse_str(&self.routing_id), Ok)
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Route {
    pub id: String,
    pub slug: String,
    #[serde(default)]
    pub operations: Vec<String>,
    #[serde(default)]
    pub overall_timeout: i64,
    #[serde(default)]
    pub max_attempts: i32,
    #[serde(default)]
    pub targets: Vec<Target>,
    pub routing_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub revision_id: String,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub revision: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub published_at: Option<DateTime<Utc>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub policy: Option<Policy>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    #[serde(default)]
    pub fidelity: RouteFidelity,
    #[serde(flatten)]
    pub behavior: Behavior,
    #[serde(skip)]
    pub(crate) routing_uuid: Option<Uuid>,
}

impl Route {
    pub const fn is_passthrough(&self) -> bool {
        self.behavior.passthrough.is_some()
    }

    pub fn shadowed(&self) -> bool {
        self.targets.iter().any(|t| t.shadow.is_some())
    }

    pub fn resolve_uuid(&self) -> Result<Uuid, uuid::Error> {
        self.routing_uuid
            .map_or_else(|| Uuid::parse_str(&self.routing_id), Ok)
    }

    pub fn validate_caching(&self) -> Result<(), RoutingError> {
        if let Some(cache) = &self.behavior.cache {
            cache
                .validate()
                .map_err(|e| RoutingError::invalid(e.to_string()))?;
        }
        if let Some(prompt_cache) = &self.behavior.prompt_cache {
            prompt_cache
                .validate()
                .map_err(|e| RoutingError::invalid(e.to_string()))?;
        }
        if self.fidelity.is_strict()
            && (self.behavior.prompt_cache.is_some()
                || self
                    .behavior
                    .cache
                    .as_ref()
                    .is_some_and(|c| c.mode == "semantic"))
        {
            return Err(RoutingError::invalid(
                "semantic caching and prompt-cache insertion require a transformed route",
            ));
        }
        Ok(())
    }
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if signature"
)]
const fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}
