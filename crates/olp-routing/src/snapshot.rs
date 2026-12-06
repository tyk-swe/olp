use std::collections::{BTreeMap, HashSet};
use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_connectors::{DuplexTemplate, InteractionTemplate, MediaTemplate, UnaryTemplate};
use olp_domain::agent::Revision as AgentRevision;
use olp_domain::code::Route as CodeRoute;
use olp_guardrails::{Engine as GuardrailEngine, Registry as GuardrailRegistry};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use uuid::Uuid;

use crate::code_mode::{CodeRevision, CodeTransport, compile_code_mode};
use crate::contracts::{
    compile_duplex, compile_durable, compile_media, compile_operations, compile_realtime,
    compile_route_execution,
};
use crate::contracts_durable::DurableTemplate;
use crate::contracts_realtime::RealtimeTemplate;
use crate::error::RoutingError;
use crate::mcp::{McpServer, McpToolsetResolution, compile_mcp};
use crate::metadata::decode_metadata_value;
use crate::plan::SelectionSource;
use crate::policy::{EffectivePolicy, Policy, Preferences, resolve_policy};
use crate::snapshot_validate::{compile_guardrails, validate_snapshot};
use crate::types::{CapabilityKey, Commitment, Configuration, Generation, Provider, Route};
use crate::view::View;
use std::fmt;

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct Snapshot {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub agent_publications: Vec<AgentRevision>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub mcp_servers: Vec<McpServer>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub commitments: BTreeMap<String, Vec<Commitment>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub guardrails: Option<GuardrailRegistry>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub code_routes: BTreeMap<String, CodeRoute>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub code_paid_connections: BTreeMap<String, Provider>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub code_connections: BTreeMap<String, Configuration>,
    #[serde(default)]
    pub generation: Generation,
    #[serde(default)]
    pub providers: BTreeMap<String, Provider>,
    #[serde(default)]
    pub routes: BTreeMap<String, Route>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub installation_policy: Option<Policy>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub key_policies: BTreeMap<String, Policy>,
    #[serde(skip)]
    pub(crate) compiled: Option<Arc<CompiledState>>,
}

#[derive(Clone, Default)]
pub(crate) struct CompiledState {
    pub(crate) mcp_tools: BTreeMap<String, McpToolsetResolution>,
    pub(crate) guardrail_engines: BTreeMap<String, Arc<GuardrailEngine>>,
    pub(crate) tool_guardrail_engines: BTreeMap<String, Arc<GuardrailEngine>>,
    pub(crate) has_body_limits: bool,
    pub(crate) code_revisions: BTreeMap<String, CodeRevision>,
    pub(crate) interactions: BTreeMap<String, BTreeMap<String, Arc<InteractionTemplate>>>,
    pub(crate) operations: BTreeMap<String, BTreeMap<String, Arc<UnaryTemplate>>>,
    pub(crate) media: BTreeMap<String, BTreeMap<String, Arc<MediaTemplate>>>,
    pub(crate) durable: BTreeMap<String, BTreeMap<String, DurableTemplate>>,
    pub(crate) realtime: BTreeMap<String, BTreeMap<String, RealtimeTemplate>>,
    pub(crate) webrtc: BTreeMap<String, BTreeMap<String, RealtimeTemplate>>,
    pub(crate) duplex: BTreeMap<String, BTreeMap<String, Arc<DuplexTemplate>>>,
}

impl fmt::Debug for CompiledState {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("CompiledState")
            .field("has_body_limits", &self.has_body_limits)
            .field("guardrail_engines", &self.guardrail_engines.len())
            .field("tool_guardrail_engines", &self.tool_guardrail_engines.len())
            .field("mcp_tools", &self.mcp_tools.len())
            .finish_non_exhaustive()
    }
}

#[derive(Serialize)]
struct DigestContent<'a> {
    #[serde(skip_serializing_if = "Vec::is_empty")]
    agent_publications: &'a Vec<AgentRevision>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    mcp_servers: &'a Vec<McpServer>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    commitments: &'a BTreeMap<String, Vec<Commitment>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    guardrails: &'a Option<GuardrailRegistry>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    code_routes: &'a BTreeMap<String, CodeRoute>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    code_paid_connections: &'a BTreeMap<String, Provider>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    code_connections: &'a BTreeMap<String, Configuration>,
    providers: &'a BTreeMap<String, Provider>,
    routes: &'a BTreeMap<String, Route>,
    #[serde(skip_serializing_if = "Option::is_none")]
    installation_policy: &'a Option<Policy>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    key_policies: &'a BTreeMap<String, Policy>,
}

impl Snapshot {
    pub fn digest(&self) -> Result<String, RoutingError> {
        let content = DigestContent {
            agent_publications: &self.agent_publications,
            mcp_servers: &self.mcp_servers,
            commitments: &self.commitments,
            guardrails: &self.guardrails,
            code_routes: &self.code_routes,
            code_paid_connections: &self.code_paid_connections,
            code_connections: &self.code_connections,
            providers: &self.providers,
            routes: &self.routes,
            installation_policy: &self.installation_policy,
            key_policies: &self.key_policies,
        };
        let encoded =
            serde_json::to_vec(&content).map_err(|e| RoutingError::invalid(e.to_string()))?;
        Ok(hex::encode(Sha256::digest(&encoded)))
    }

    pub fn validate(&self) -> Result<(), RoutingError> {
        validate_snapshot(self)
    }

    pub fn compile(&mut self) -> Result<(), RoutingError> {
        validate_snapshot(self)?;
        let mut next = self.clone();
        compile_providers(&mut next.providers);
        compile_providers(&mut next.code_paid_connections);
        compile_routes_uuids(&mut next.routes);
        let (guardrail_engines, tool_guardrail_engines) = compile_guardrails(&next)?;
        let code_revisions = compile_code_mode(&next.code_routes, &next.code_connections);
        let mcp_tools = compile_mcp(&next.mcp_servers, &next.agent_publications);
        let has_body_limits = next
            .routes
            .values()
            .any(|r| r.behavior.max_body_bytes.is_some());

        let mut interactions = BTreeMap::new();
        let mut operations = BTreeMap::new();
        let mut media = BTreeMap::new();
        let mut durable = BTreeMap::new();
        let mut realtime = BTreeMap::new();
        let mut webrtc = BTreeMap::new();
        let mut duplex = BTreeMap::new();

        for (slug, route) in &next.routes {
            interactions.insert(
                slug.clone(),
                compile_route_execution(route, &next.routes, &next.providers).map_err(|e| {
                    RoutingError::invalid(format!("route {slug:?} interaction: {e}"))
                })?,
            );
            operations.insert(slug.clone(), compile_operations(route, &next.providers)?);
            media.insert(
                slug.clone(),
                compile_media(route, &next.providers)
                    .map_err(|e| RoutingError::invalid(format!("route {slug:?} media: {e}")))?,
            );
            durable.insert(
                slug.clone(),
                compile_durable(route, &next.providers)
                    .map_err(|e| RoutingError::invalid(format!("route {slug:?} durable: {e}")))?,
            );
            realtime.insert(
                slug.clone(),
                compile_realtime(route, &next.providers, false)
                    .map_err(|e| RoutingError::invalid(format!("route {slug:?} realtime: {e}")))?,
            );
            webrtc.insert(
                slug.clone(),
                compile_realtime(route, &next.providers, true)
                    .map_err(|e| RoutingError::invalid(format!("route {slug:?} webrtc: {e}")))?,
            );
            duplex.insert(
                slug.clone(),
                compile_duplex(route, &next.providers)
                    .map_err(|e| RoutingError::invalid(format!("route {slug:?} duplex: {e}")))?,
            );
        }

        next.compiled = Some(Arc::new(CompiledState {
            mcp_tools,
            guardrail_engines,
            tool_guardrail_engines,
            has_body_limits,
            code_revisions,
            interactions,
            operations,
            media,
            durable,
            realtime,
            webrtc,
            duplex,
        }));
        *self = next;
        Ok(())
    }

    pub fn compiled_view(&self) -> Result<View, RoutingError> {
        let mut owned = self.clone();
        owned.compile()?;
        Ok(View {
            snapshot: Arc::new(owned),
        })
    }

    pub fn read_only(&self) -> View {
        View {
            snapshot: Arc::new(self.clone()),
        }
    }

    pub fn validate_route_contracts(&self, route: &Route) -> Result<(), RoutingError> {
        route.validate_passthrough()?;
        if route.is_passthrough() {
            if self.guardrails.is_some() {
                let mut temp = self.clone();
                temp.routes = BTreeMap::from([(route.slug.clone(), route.clone())]);
                let (engines, _) = compile_guardrails(&temp)?;
                if engines.contains_key(&format!("{}\0", route.slug)) {
                    return Err(RoutingError::refusal(
                        "passthrough_conflict",
                        "A pass-through route cannot carry guardrails.",
                    ));
                }
            }
            return Ok(());
        }
        if self.guardrails.is_some() {
            let mut temp = self.clone();
            temp.routes = BTreeMap::from([(route.slug.clone(), route.clone())]);
            compile_guardrails(&temp)?;
        }
        compile_route_execution(route, &self.routes, &self.providers)?;
        compile_operations(route, &self.providers)?;
        compile_media(route, &self.providers)?;
        compile_durable(route, &self.providers)?;
        compile_realtime(route, &self.providers, false)?;
        compile_realtime(route, &self.providers, true)?;
        compile_duplex(route, &self.providers)?;
        Ok(())
    }

    pub fn has_body_limits(&self) -> bool {
        self.compiled.as_ref().is_some_and(|c| c.has_body_limits)
    }

    pub fn commitment_at(&self, provider_id: &str, at: DateTime<Utc>) -> Option<&Commitment> {
        if !self.commitments.is_empty() {
            return self
                .commitments
                .get(provider_id)
                .and_then(|list| list.iter().find(|c| c.active_at(at)));
        }
        self.providers
            .get(provider_id)
            .and_then(|p| p.commitment_at(at))
    }

    pub fn guardrail_engine(&self, slug: &str, key: &str) -> Option<Arc<GuardrailEngine>> {
        let compiled = self.compiled.as_ref()?;
        compiled
            .guardrail_engines
            .get(&format!("{slug}\0{key}"))
            .or_else(|| compiled.guardrail_engines.get(&format!("{slug}\0")))
            .cloned()
    }

    pub fn tool_guardrail_engine(
        &self,
        toolset_id: &str,
        key: &str,
    ) -> Option<Arc<GuardrailEngine>> {
        let compiled = self.compiled.as_ref()?;
        compiled
            .tool_guardrail_engines
            .get(&format!("{toolset_id}\0{key}"))
            .or_else(|| {
                compiled
                    .tool_guardrail_engines
                    .get(&format!("{toolset_id}\0"))
            })
            .cloned()
    }

    pub fn mcp_toolset(&self, revision_id: &str) -> Option<McpToolsetResolution> {
        self.compiled
            .as_ref()
            .and_then(|c| c.mcp_tools.get(revision_id).cloned())
    }

    pub fn code_connection(&self, route: &CodeRoute, provider_id: &str) -> Option<&Configuration> {
        self.code_connections
            .get(&format!("{}:{provider_id}", route.revision_id))
    }

    pub fn has_code_adapters(&self, route: &CodeRoute) -> bool {
        self.compiled
            .as_ref()
            .and_then(|c| c.code_revisions.get(&route.revision_id))
            .is_some_and(|rev| !rev.adapters.is_empty())
    }

    pub fn code_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        transport: CodeTransport,
    ) -> Vec<String> {
        self.compiled
            .as_ref()
            .and_then(|c| c.code_revisions.get(&route.revision_id))
            .map(|rev| rev.providers_for(path, transport))
            .unwrap_or_default()
    }

    pub fn has_code_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        transport: CodeTransport,
    ) -> bool {
        self.compiled
            .as_ref()
            .and_then(|c| c.code_revisions.get(&route.revision_id))
            .is_some_and(|rev| rev.has_providers_for(path, transport))
    }

    pub fn code_model_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        model: &str,
        transport: CodeTransport,
    ) -> Vec<String> {
        self.compiled
            .as_ref()
            .and_then(|c| c.code_revisions.get(&route.revision_id))
            .map(|rev| rev.model_providers(route, path, model, transport))
            .unwrap_or_default()
    }

    pub fn interaction_template(&self, slug: &str, target: &str) -> Option<&InteractionTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.interactions.get(slug))
            .and_then(|m| m.get(target))
            .map(Arc::as_ref)
    }

    pub fn operation_template(
        &self,
        slug: &str,
        target: &str,
        operation: &str,
    ) -> Option<&UnaryTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.operations.get(slug))
            .and_then(|m| m.get(&format!("{operation}/{target}")))
            .map(Arc::as_ref)
    }

    pub fn media_template(
        &self,
        slug: &str,
        target: &str,
        operation: &str,
    ) -> Option<&MediaTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.media.get(slug))
            .and_then(|m| m.get(&format!("{operation}/{target}")))
            .map(Arc::as_ref)
    }

    pub fn durable_template(&self, slug: &str, target: &str) -> Option<&DurableTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.durable.get(slug))
            .and_then(|m| m.get(target))
    }

    pub fn realtime_template(&self, slug: &str, target: &str) -> Option<&RealtimeTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.realtime.get(slug))
            .and_then(|m| m.get(target))
    }

    pub fn webrtc_template(&self, slug: &str, target: &str) -> Option<&RealtimeTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.webrtc.get(slug))
            .and_then(|m| m.get(target))
    }

    pub fn duplex_template(&self, slug: &str, target: &str) -> Option<&DuplexTemplate> {
        self.compiled
            .as_ref()
            .and_then(|c| c.duplex.get(slug))
            .and_then(|m| m.get(target))
            .map(Arc::as_ref)
    }
}

impl SelectionSource for Snapshot {
    fn lookup_route(&self, slug: &str) -> Option<&Route> {
        self.routes.get(slug)
    }

    fn lookup_provider(&self, id: &str) -> Option<&Provider> {
        self.providers.get(id)
    }

    fn resolve_policy(
        &self,
        route: &Route,
        key_id: &str,
        requested: Option<&Preferences>,
    ) -> Result<EffectivePolicy, RoutingError> {
        resolve_policy(
            self.installation_policy.as_ref(),
            route.policy.as_ref(),
            self.key_policies.get(key_id),
            requested,
        )
    }
}

fn compile_providers(providers: &mut BTreeMap<String, Provider>) {
    for provider in providers.values_mut() {
        let metadata: BTreeMap<String, _> = provider
            .options
            .models
            .iter()
            .map(|(k, v)| (k.clone(), decode_metadata_value(Some(v))))
            .collect();
        provider.metadata = Some(metadata);
        let cap_set: HashSet<CapabilityKey> = provider
            .capabilities
            .iter()
            .map(|c| CapabilityKey {
                model: c.model.clone(),
                operation: c.operation.clone(),
                surface: c.surface.clone(),
                mode: c.mode.clone(),
            })
            .collect();
        provider.capability_set = Some(cap_set);
        for slot in &mut provider.slots {
            slot.id_uuid = Uuid::parse_str(&slot.id).ok();
        }
    }
}

fn compile_routes_uuids(routes: &mut BTreeMap<String, Route>) {
    for route in routes.values_mut() {
        route.routing_uuid = Uuid::parse_str(&route.routing_id).ok();
        for target in &mut route.targets {
            target.routing_uuid = Uuid::parse_str(&target.routing_id).ok();
        }
    }
}
