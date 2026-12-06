use std::collections::{BTreeMap, HashSet};
use std::sync::Arc;

use olp_domain::agent::validate_revisions;
use olp_domain::ids;
use olp_guardrails::{Boundary, Engine as GuardrailEngine, project_of};
use uuid::Uuid;

use crate::behavior::check_route_graph;
use crate::code_mode::validate_code_mode;
use crate::error::RoutingError;
use crate::mcp::validate_mcp_servers;
use crate::shared_quota::validate_shared_token_quotas;
use crate::snapshot::Snapshot;
use crate::types::{Provider, Route, valid_uuid};

pub(crate) fn validate_snapshot(snapshot: &Snapshot) -> Result<(), RoutingError> {
    validate_revisions(&snapshot.agent_publications).map_err(RoutingError::invalid)?;
    validate_mcp_servers(&snapshot.mcp_servers)?;
    if let Some(guardrails) = &snapshot.guardrails {
        guardrails.validate()?;
    }
    validate_shared_token_quotas(&snapshot.providers)?;
    validate_code_mode(&snapshot.code_routes, &snapshot.routes)?;
    if Uuid::parse_str(&snapshot.generation.id).is_err() || snapshot.generation.ordinal < 0 {
        return Err(RoutingError::invalid("generation identity is malformed"));
    }
    validate_providers(&snapshot.providers)?;
    validate_routes(&snapshot.routes, &snapshot.providers)?;
    check_route_graph(&snapshot.routes)
}

fn validate_providers(providers: &BTreeMap<String, Provider>) -> Result<(), RoutingError> {
    for (id, provider) in providers {
        if id != &provider.id
            || !valid_uuid(&provider.id)
            || provider.revision_id.is_empty()
            || provider.name.is_empty()
            || provider.identity.kind.is_empty()
        {
            return Err(RoutingError::invalid(format!(
                "provider {id:?} is malformed"
            )));
        }
        let conn = provider.connector()?;
        validate_credential_source(
            &provider.options.credential_source,
            &provider.identity.kind,
            conn.auth_mode,
        )?;
        conn.validate_profile()
            .map_err(|e| RoutingError::invalid(format!("provider {id:?} profile: {e}")))?;
        if let Some(net) = &provider.options.network
            && !net.credential_id.is_empty()
            && !valid_uuid(&net.credential_id)
        {
            return Err(RoutingError::invalid(format!(
                "provider {id:?} network credential reference is malformed"
            )));
        }
        if provider
            .active_credential
            .as_deref()
            .is_some_and(|c| !valid_uuid(c))
        {
            return Err(RoutingError::invalid(format!(
                "provider {id:?} credential reference is malformed"
            )));
        }
        let mut seen = HashSet::new();
        for slot in &provider.slots {
            if !valid_uuid(&slot.id) || !seen.insert(slot.id.as_str()) || slot.weight < 1 {
                return Err(RoutingError::invalid(format!(
                    "provider {id:?} slot is malformed"
                )));
            }
            if slot
                .credential_id
                .as_deref()
                .is_some_and(|c| !valid_uuid(c))
            {
                return Err(RoutingError::invalid(format!(
                    "provider {id:?} slot credential reference is malformed"
                )));
            }
        }
    }
    Ok(())
}

fn validate_routes(
    routes: &BTreeMap<String, Route>,
    providers: &BTreeMap<String, Provider>,
) -> Result<(), RoutingError> {
    for (slug, route) in routes {
        if slug != &route.slug
            || !ids::valid_route_slug(slug)
            || !valid_uuid(&route.id)
            || !valid_uuid(&route.routing_id)
        {
            return Err(RoutingError::invalid(format!(
                "route {slug:?} is malformed"
            )));
        }
        if route.overall_timeout < 1
            || route.max_attempts < 1
            || route.operations.is_empty()
            || route.targets.is_empty()
        {
            return Err(RoutingError::invalid(format!(
                "route {slug:?} has no serving budget or targets"
            )));
        }
        route
            .fidelity
            .validate()
            .map_err(|e| RoutingError::invalid(format!("route {slug:?} fidelity: {e}")))?;
        route.validate_passthrough()?;
        let mut seen = HashSet::new();
        for target in &route.targets {
            if !valid_uuid(&target.id)
                || !valid_uuid(&target.routing_id)
                || !seen.insert(target.id.as_str())
                || target.weight < 1
                || target.timeout < 1
                || target.provider_model.is_empty()
            {
                return Err(RoutingError::invalid(format!(
                    "route {slug:?} target is malformed"
                )));
            }
            if !providers.contains_key(&target.provider_id) {
                return Err(RoutingError::invalid(format!(
                    "route {slug:?} references unknown provider {}",
                    target.provider_id
                )));
            }
        }
        validate_caller_cost_policy(routes, providers, route)?;
    }
    Ok(())
}

fn validate_caller_cost_policy(
    routes: &BTreeMap<String, Route>,
    providers: &BTreeMap<String, Provider>,
    route: &Route,
) -> Result<(), RoutingError> {
    for target in &route.targets {
        let caller = providers
            .get(&target.provider_id)
            .is_some_and(|p| p.options.credential_source == "caller");
        if target.shadow.is_some() {
            if caller {
                return Err(RoutingError::invalid(format!(
                    "route {:?} shadow target requires operator credentials",
                    route.slug
                )));
            }
            continue;
        }
        if route.behavior.caller_cost_exempt && !caller {
            return Err(RoutingError::invalid(format!(
                "route {:?} exempts a target that uses operator credentials",
                route.slug
            )));
        }
    }
    for fallback in &route.behavior.fallbacks {
        if let Some(next) = routes.get(&fallback.route)
            && next.behavior.caller_cost_exempt != route.behavior.caller_cost_exempt
        {
            return Err(RoutingError::invalid(format!(
                "route {:?} changes caller cost policy through {:?}",
                route.slug, fallback.route
            )));
        }
    }
    for selector in &route.behavior.selectors {
        if !selector.route.is_empty()
            && let Some(next) = routes.get(&selector.route)
            && next.behavior.caller_cost_exempt != route.behavior.caller_cost_exempt
        {
            return Err(RoutingError::invalid(format!(
                "route {:?} changes caller cost policy through {:?}",
                route.slug, selector.route
            )));
        }
        if let Some(classifier) = &selector.when.classifier
            && serves_with_caller_credentials(
                routes,
                providers,
                &classifier.route,
                &mut HashSet::new(),
            )
        {
            return Err(RoutingError::invalid(format!(
                "route {:?} classifies with {:?}, which requires caller credentials",
                route.slug, classifier.route
            )));
        }
    }
    Ok(())
}

fn serves_with_caller_credentials(
    routes: &BTreeMap<String, Route>,
    providers: &BTreeMap<String, Provider>,
    slug: &str,
    seen: &mut HashSet<String>,
) -> bool {
    if !seen.insert(slug.to_owned()) {
        return false;
    }
    let Some(route) = routes.get(slug) else {
        return false;
    };
    for target in &route.targets {
        if target.shadow.is_none()
            && providers
                .get(&target.provider_id)
                .is_some_and(|p| p.options.credential_source == "caller")
        {
            return true;
        }
    }
    for edge in route.behavior.edges() {
        if edge.serving && serves_with_caller_credentials(routes, providers, edge.to, seen) {
            return true;
        }
    }
    false
}

pub(crate) type GuardrailEngineMap = BTreeMap<String, Arc<GuardrailEngine>>;

pub(crate) fn compile_guardrails(
    snapshot: &Snapshot,
) -> Result<(GuardrailEngineMap, GuardrailEngineMap), RoutingError> {
    let Some(registry) = &snapshot.guardrails else {
        return Ok((BTreeMap::new(), BTreeMap::new()));
    };
    let mut route_engines = BTreeMap::new();
    for (slug, route) in &snapshot.routes {
        let boundary = Boundary {
            project_id: project_of(route.project_id.as_deref()).to_owned(),
            route_id: route.id.clone(),
            ..Boundary::default()
        };
        let engines = registry.engines(&boundary)?;
        for (key, engine) in engines {
            engine
                .validate_route(route.fidelity.is_strict(), route.overall_timeout)
                .map_err(|e| RoutingError::invalid(format!("route {slug:?} guardrails: {e}")))?;
            if route.is_passthrough() {
                return Err(RoutingError::refusal(
                    "passthrough_conflict",
                    "A pass-through route cannot carry guardrails.",
                ));
            }
            route_engines.insert(format!("{slug}\0{key}"), engine);
        }
    }
    let mut toolsets = BTreeMap::new();
    for rev in &snapshot.agent_publications {
        if rev.kind == "toolset" {
            toolsets.insert(rev.publication_id.clone(), rev.project_id.clone());
        }
    }
    let mut tool_engines = BTreeMap::new();
    for (toolset, project) in toolsets {
        let boundary = Boundary {
            project_id: project,
            toolset_id: toolset.clone(),
            ..Boundary::default()
        };
        let engines = registry
            .engines(&boundary)
            .map_err(|e| RoutingError::invalid(format!("toolset {toolset:?} guardrails: {e}")))?;
        for (key, engine) in engines {
            tool_engines.insert(format!("{toolset}\0{key}"), engine);
        }
    }
    Ok((route_engines, tool_engines))
}

fn validate_credential_source(
    source: &str,
    kind: &str,
    auth_mode: olp_connectors::AuthMode,
) -> Result<(), RoutingError> {
    match source {
        "" | "operator" => Ok(()),
        "caller" => {
            if !auth_mode.secret_required() || kind == "plugin" {
                return Err(RoutingError::invalid(
                    "caller credential source requires a secret-bearing non-plugin connector",
                ));
            }
            Ok(())
        }
        _ => Err(RoutingError::invalid(format!(
            "unknown credential source {source:?}"
        ))),
    }
}
