use std::collections::BTreeMap;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_connectors::{DuplexTemplate, InteractionTemplate, MediaTemplate, UnaryTemplate};
use olp_domain::agent::Revision as AgentRevision;
use olp_domain::code::Route as CodeRoute;
use olp_guardrails::{Boundary, Engine as GuardrailEngine, Entry, PolicyRevision};

use crate::code_mode::CodeTransport;
use crate::contracts_durable::DurableTemplate;
use crate::contracts_realtime::RealtimeTemplate;
use crate::error::RoutingError;
use crate::mcp::McpToolsetResolution;
use crate::plan::SelectionSource;
use crate::policy::{EffectivePolicy, Policy, Preferences};
use crate::snapshot::Snapshot;
use crate::types::{Commitment, Configuration, Generation, Provider, Route, Slot, Target};

#[derive(Debug, Clone, Default)]
pub struct View {
    pub(crate) snapshot: Arc<Snapshot>,
}

impl View {
    pub fn snapshot(&self) -> &Snapshot {
        &self.snapshot
    }

    pub fn clone_snapshot(&self) -> Snapshot {
        (*self.snapshot).clone()
    }

    pub fn generation(&self) -> &Generation {
        &self.snapshot.generation
    }

    pub fn provider_count(&self) -> usize {
        self.snapshot.providers.len()
    }

    pub fn route_count(&self) -> usize {
        self.snapshot.routes.len()
    }

    pub fn route_slugs(&self) -> Vec<String> {
        self.snapshot.routes.keys().cloned().collect()
    }

    pub fn has_body_limits(&self) -> bool {
        self.snapshot.has_body_limits()
    }

    pub fn find_route(&self, slug: &str) -> Option<&Route> {
        self.snapshot.routes.get(slug)
    }

    pub fn find_provider(&self, id: &str) -> Option<&Provider> {
        self.snapshot.providers.get(id)
    }

    pub fn routes(&self) -> &BTreeMap<String, Route> {
        &self.snapshot.routes
    }

    pub fn providers(&self) -> &BTreeMap<String, Provider> {
        &self.snapshot.providers
    }

    pub fn requires_parameters(&self, key_id: &str) -> bool {
        self.snapshot
            .installation_policy
            .as_ref()
            .is_some_and(Policy::requires_parameters)
            || self
                .snapshot
                .key_policies
                .get(key_id)
                .is_some_and(Policy::requires_parameters)
    }

    pub fn installation_policy(&self) -> Option<&Policy> {
        self.snapshot.installation_policy.as_ref()
    }

    pub fn key_policy(&self, id: &str) -> Option<&Policy> {
        self.snapshot.key_policies.get(id)
    }

    pub fn agent_publications(&self) -> &[AgentRevision] {
        &self.snapshot.agent_publications
    }

    pub fn find_code_route(&self, slug: &str) -> Option<&CodeRoute> {
        self.snapshot.code_routes.get(slug)
    }

    pub fn code_routes(&self) -> &BTreeMap<String, CodeRoute> {
        &self.snapshot.code_routes
    }

    pub fn code_connection(&self, route: &CodeRoute, provider_id: &str) -> Option<&Configuration> {
        self.snapshot.code_connection(route, provider_id)
    }

    pub fn code_paid_connection(&self, route: &CodeRoute, provider_id: &str) -> Option<&Provider> {
        self.snapshot
            .code_paid_connections
            .get(&format!("{}:{provider_id}", route.revision_id))
    }

    pub fn commitment_at(&self, provider_id: &str, at: DateTime<Utc>) -> Option<&Commitment> {
        self.snapshot.commitment_at(provider_id, at)
    }

    pub fn guardrail_engine(&self, slug: &str, key: &str) -> Option<Arc<GuardrailEngine>> {
        self.snapshot.guardrail_engine(slug, key)
    }

    pub fn tool_guardrail_engine(
        &self,
        toolset_id: &str,
        key: &str,
    ) -> Option<Arc<GuardrailEngine>> {
        self.snapshot.tool_guardrail_engine(toolset_id, key)
    }

    pub fn mcp_toolset(&self, revision_id: &str) -> Option<McpToolsetResolution> {
        self.snapshot.mcp_toolset(revision_id)
    }

    pub fn has_code_adapters(&self, route: &CodeRoute) -> bool {
        self.snapshot.has_code_adapters(route)
    }

    pub fn code_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        transport: CodeTransport,
    ) -> Vec<String> {
        self.snapshot.code_providers(route, path, transport)
    }

    pub fn has_code_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        transport: CodeTransport,
    ) -> bool {
        self.snapshot.has_code_providers(route, path, transport)
    }

    pub fn code_model_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        model: &str,
        transport: CodeTransport,
    ) -> Vec<String> {
        self.snapshot
            .code_model_providers(route, path, model, transport)
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "mirrors Go View.PinnedCurrent signature"
    )]
    pub fn pinned_current(
        &self,
        route: &Route,
        provider: &Provider,
        target: &Target,
        slot: &Slot,
        key_id: &str,
        surface: &str,
        mode: &str,
    ) -> Option<(Self, Slot)> {
        self.snapshot
            .pinned_current(route, provider, target, slot, key_id, surface, mode)
            .map(|(snap, sel)| {
                (
                    Self {
                        snapshot: Arc::new(snap),
                    },
                    sel,
                )
            })
    }

    pub fn historical(&self, provider: Provider, route: Route) -> Result<Self, RoutingError> {
        let mut snap = Snapshot {
            generation: self.snapshot.generation.clone(),
            providers: BTreeMap::from([(provider.id.clone(), provider)]),
            routes: BTreeMap::from([(route.slug.clone(), route)]),
            installation_policy: self.snapshot.installation_policy.clone(),
            key_policies: self.snapshot.key_policies.clone(),
            guardrails: self.snapshot.guardrails.clone(),
            ..Snapshot::default()
        };
        snap.compile()?;
        Ok(Self {
            snapshot: Arc::new(snap),
        })
    }

    pub fn with_route(&self, route: Route) -> Self {
        let mut snap = (*self.snapshot).clone();
        snap.routes = BTreeMap::from([(route.slug.clone(), route)]);
        Self {
            snapshot: Arc::new(snap),
        }
    }

    pub fn guardrail_window(&self) -> usize {
        self.snapshot.guardrails.as_ref().map_or(
            olp_guardrails::DEFAULT_WINDOW_BYTES,
            olp_guardrails::Registry::window,
        )
    }

    pub fn guardrail_entries(&self, boundary: &Boundary) -> Result<Vec<Entry>, RoutingError> {
        match &self.snapshot.guardrails {
            Some(reg) => Ok(reg.entries(boundary)?),
            None => Ok(Vec::new()),
        }
    }

    pub fn compile_guardrail_policy(
        &self,
        id: &str,
    ) -> Result<(PolicyRevision, Option<GuardrailEngine>), RoutingError> {
        let reg = self
            .snapshot
            .guardrails
            .as_ref()
            .ok_or_else(|| RoutingError::invalid("guardrails registry is absent"))?;
        Ok(reg.compile_policy(id)?)
    }

    pub fn interaction_template(&self, slug: &str, target: &str) -> Option<&InteractionTemplate> {
        self.snapshot.interaction_template(slug, target)
    }

    pub fn operation_template(
        &self,
        slug: &str,
        target: &str,
        operation: &str,
    ) -> Option<&UnaryTemplate> {
        self.snapshot.operation_template(slug, target, operation)
    }

    pub fn media_template(
        &self,
        slug: &str,
        target: &str,
        operation: &str,
    ) -> Option<&MediaTemplate> {
        self.snapshot.media_template(slug, target, operation)
    }

    pub fn durable_template(&self, slug: &str, target: &str) -> Option<&DurableTemplate> {
        self.snapshot.durable_template(slug, target)
    }

    pub fn realtime_template(&self, slug: &str, target: &str) -> Option<&RealtimeTemplate> {
        self.snapshot.realtime_template(slug, target)
    }

    pub fn webrtc_template(&self, slug: &str, target: &str) -> Option<&RealtimeTemplate> {
        self.snapshot.webrtc_template(slug, target)
    }

    pub fn duplex_template(&self, slug: &str, target: &str) -> Option<&DuplexTemplate> {
        self.snapshot.duplex_template(slug, target)
    }

    pub fn digest(&self) -> Result<String, RoutingError> {
        self.snapshot.digest()
    }
}

impl SelectionSource for View {
    fn lookup_route(&self, slug: &str) -> Option<&Route> {
        self.snapshot.lookup_route(slug)
    }

    fn lookup_provider(&self, id: &str) -> Option<&Provider> {
        self.snapshot.lookup_provider(id)
    }

    fn resolve_policy(
        &self,
        route: &Route,
        key_id: &str,
        requested: Option<&Preferences>,
    ) -> Result<EffectivePolicy, RoutingError> {
        self.snapshot.resolve_policy(route, key_id, requested)
    }
}
