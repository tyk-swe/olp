use std::collections::BTreeMap;
use std::sync::Arc;

use serde::Deserialize;
use serde_json::Value;

use crate::error::RoutingError;
use crate::snapshot::{CompiledState, Snapshot};
use crate::types::{Provider, Route, Slot, Target};

#[derive(Debug, Clone)]
pub struct ReleasePin {
    pub provider: Provider,
    pub route: Route,
    pub slot: Slot,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ReleasePinIdentity {
    pub provider_id: String,
    pub provider_revision_id: String,
    pub route_slug: String,
    pub model: String,
    pub slot_id: String,
    pub credential_id: Option<String>,
}

pub fn pinned_slot(
    provider: &Provider,
    slot_id: &str,
    credential_id: Option<&str>,
) -> Option<Slot> {
    if slot_id.is_empty() {
        return None;
    }
    provider
        .slots
        .iter()
        .find(|slot| slot.id == slot_id && slot.credential_id.as_deref() == credential_id)
        .cloned()
}

#[derive(Deserialize)]
struct RawStoredSnapshot {
    #[serde(default)]
    providers: BTreeMap<String, Value>,
    #[serde(default)]
    routes: BTreeMap<String, Value>,
}

pub fn decode_release_pin(
    source: &[u8],
    identity: &ReleasePinIdentity,
) -> Result<ReleasePin, RoutingError> {
    let unavailable = || RoutingError::invalid("historical serving pin is unavailable");
    if identity.provider_id.is_empty()
        || identity.provider_revision_id.is_empty()
        || identity.route_slug.is_empty()
        || identity.model.is_empty()
        || identity.slot_id.is_empty()
    {
        return Err(unavailable());
    }
    let stored: RawStoredSnapshot = serde_json::from_slice(source).map_err(|_| unavailable())?;
    let raw_provider = stored
        .providers
        .get(&identity.provider_id)
        .ok_or_else(unavailable)?;
    let provider: Provider =
        serde_json::from_value(raw_provider.clone()).map_err(|_| unavailable())?;
    if provider.id != identity.provider_id || provider.revision_id != identity.provider_revision_id
    {
        return Err(unavailable());
    }
    let raw_route = stored
        .routes
        .get(&identity.route_slug)
        .ok_or_else(unavailable)?;
    let route: Route = serde_json::from_value(raw_route.clone()).map_err(|_| unavailable())?;
    if route.slug != identity.route_slug || route.revision_id.is_empty() {
        return Err(unavailable());
    }
    let matched = route
        .targets
        .iter()
        .any(|t| t.provider_id == identity.provider_id && t.provider_model == identity.model);
    if !matched {
        return Err(unavailable());
    }
    let slot = pinned_slot(
        &provider,
        &identity.slot_id,
        identity.credential_id.as_deref(),
    )
    .ok_or_else(unavailable)?;
    Ok(ReleasePin {
        provider,
        route,
        slot,
    })
}

impl Snapshot {
    #[allow(
        clippy::too_many_arguments,
        reason = "mirrors Go Snapshot.pinnedCurrent signature"
    )]
    pub(crate) fn pinned_current(
        &self,
        route: &Route,
        provider: &Provider,
        target: &Target,
        slot: &Slot,
        key_id: &str,
        surface: &str,
        mode: &str,
    ) -> Option<(Self, Slot)> {
        let current_route = self.routes.get(&route.slug)?;
        if current_route.id != route.id || current_route.revision_id != route.revision_id {
            return None;
        }
        let current_provider = self.providers.get(&provider.id)?;
        if current_provider.revision_id != provider.revision_id
            || current_provider.identity.kind != provider.identity.kind
            || !current_provider.enabled
            || !current_provider.supports(&target.provider_model, "generation", surface, mode)
        {
            return None;
        }
        let matched_target = current_route.targets.iter().any(|cand| {
            cand.id == target.id
                && cand == target
                && cand.provider_id == provider.id
                && cand.provider_model == target.provider_model
        });
        if !matched_target {
            return None;
        }
        let selected_slot = current_provider
            .slots
            .iter()
            .find(|cand| {
                cand.id == slot.id
                    && *cand == slot
                    && cand.allows(&target.provider_model, &route.slug, key_id)
            })?
            .clone();
        if current_route.fidelity.is_strict()
            && self
                .interaction_template(&current_route.slug, &target.id)
                .is_none()
        {
            return None;
        }
        let mut pinned_route = current_route.clone();
        pinned_route.targets = vec![target.clone()];
        let mut pinned_provider = current_provider.clone();
        pinned_provider.slots = vec![selected_slot.clone()];

        let mut compiled = CompiledState::default();
        if let Some(existing) = &self.compiled {
            compiled
                .guardrail_engines
                .clone_from(&existing.guardrail_engines);
            if let Some(tpl) = existing
                .interactions
                .get(&route.slug)
                .and_then(|m| m.get(&target.id))
            {
                compiled.interactions.insert(
                    route.slug.clone(),
                    BTreeMap::from([(target.id.clone(), tpl.clone())]),
                );
            }
        }
        let pinned = Self {
            generation: self.generation.clone(),
            providers: BTreeMap::from([(provider.id.clone(), pinned_provider)]),
            routes: BTreeMap::from([(route.slug.clone(), pinned_route)]),
            installation_policy: self.installation_policy.clone(),
            key_policies: self.key_policies.clone(),
            guardrails: self.guardrails.clone(),
            compiled: Some(Arc::new(compiled)),
            ..Self::default()
        };
        Some((pinned, selected_slot))
    }
}
